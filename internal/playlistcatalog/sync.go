package playlistcatalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nichuanfang/gymdl/config"
)

// catalogMu orders remote snapshots and writes across Store handles in this process.
var catalogMu sync.Mutex

// Sync reads current Navidrome names and descriptions into the shared catalog.
func Sync(ctx context.Context, organizer *config.PlaylistOrganizerConfig, dbPath string, seeds []config.PlaylistInfo) (Result, error) {
	store, err := Open(dbPath)
	if err != nil {
		return Result{}, err
	}
	defer store.Close()
	return store.RefreshWithSeeds(ctx, organizer, seeds)
}

func SyncWithDescriptions(ctx context.Context, organizer *config.PlaylistOrganizerConfig, dbPath string) (Result, error) {
	return Sync(ctx, organizer, dbPath, nil)
}

// Refresh serializes fetching and applying, so a stale snapshot cannot undo a write.
func (s *Store) Refresh(ctx context.Context, organizer *config.PlaylistOrganizerConfig) (Result, error) {
	return s.RefreshWithSeeds(ctx, organizer, nil)
}

// RefreshWithSeeds keeps legacy YAML descriptions available during the first
// catalog bootstrap, then migrates them with the same one-time conflict rule.
func (s *Store) RefreshWithSeeds(ctx context.Context, organizer *config.PlaylistOrganizerConfig, seeds []config.PlaylistInfo) (Result, error) {
	catalogMu.Lock()
	defer catalogMu.Unlock()
	remotes, err := Fetch(ctx, organizer)
	if err != nil {
		return Result{}, err
	}
	var done int
	stateErr := s.db.QueryRowContext(ctx, `SELECT description_migration_done FROM playlist_catalog_state WHERE id=1`).Scan(&done)
	if errors.Is(stateErr, sql.ErrNoRows) {
		done = 0
	} else if stateErr != nil {
		return Result{}, stateErr
	}
	if done == 0 && len(seeds) > 0 {
		if _, err = s.apply(ctx, remotes, seeds, time.Now(), false); err != nil {
			return Result{}, err
		}
	}
	remotes, err = s.migrateLocalDescriptions(ctx, organizer, remotes)
	if err != nil {
		return Result{}, err
	}
	return s.apply(ctx, remotes, nil, time.Now(), true)
}

// Fetch lists playlists from Navidrome. It does not write the database.
func Fetch(ctx context.Context, organizer *config.PlaylistOrganizerConfig) ([]Remote, error) {
	if organizer == nil || strings.TrimSpace(organizer.NavidromeURL) == "" || strings.TrimSpace(organizer.NavidromeUsername) == "" || organizer.NavidromePassword == "" {
		return nil, fmt.Errorf("尚未配置 Navidrome")
	}
	base := strings.TrimRight(strings.TrimSpace(organizer.NavidromeURL), "/")
	token, err := login(ctx, base, organizer.NavidromeUsername, organizer.NavidromePassword)
	if err != nil {
		return nil, err
	}
	return list(ctx, base, token)
}

func login(ctx context.Context, base, username, password string) (string, error) {
	endpoint, err := url.JoinPath(base, "auth", "login")
	if err != nil {
		return "", fmt.Errorf("Navidrome 地址无效")
	}
	body, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		return "", err
	}
	response, err := doJSON(ctx, http.MethodPost, endpoint, body, "")
	if err != nil {
		return "", fmt.Errorf("Navidrome 登录失败: %w", err)
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(response, &payload); err != nil || strings.TrimSpace(payload.Token) == "" {
		return "", fmt.Errorf("Navidrome 登录没有返回令牌")
	}
	return payload.Token, nil
}

func list(ctx context.Context, base, token string) ([]Remote, error) {
	endpoint, err := url.JoinPath(base, "api", "playlist")
	if err != nil {
		return nil, fmt.Errorf("Navidrome 地址无效")
	}
	response, err := doJSON(ctx, http.MethodGet, endpoint, nil, token)
	if err != nil {
		return nil, fmt.Errorf("读取 Navidrome 歌单失败: %w", err)
	}
	playlists, err := decodePlaylists(response)
	if err != nil {
		return nil, err
	}
	out := make([]Remote, 0, len(playlists))
	for _, playlist := range playlists {
		out = append(out, Remote{ID: playlist.ID, Name: playlist.Name, Comment: playlist.Comment})
	}
	return out, nil
}

type remotePlaylist struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Comment string `json:"comment"`
}

func decodePlaylists(raw []byte) ([]remotePlaylist, error) {
	var playlists []remotePlaylist
	if err := json.Unmarshal(raw, &playlists); err != nil || playlists == nil {
		var wrapped map[string]json.RawMessage
		if err := json.Unmarshal(raw, &wrapped); err != nil {
			return nil, fmt.Errorf("Navidrome 歌单列表无法解析")
		}
		var list json.RawMessage
		if data, ok := wrapped["data"]; ok {
			list = data
		} else {
			list = wrapped["items"]
		}
		if err := json.Unmarshal(list, &playlists); err != nil || playlists == nil {
			return nil, fmt.Errorf("Navidrome 没有返回有效的歌单列表，已保留原有歌单")
		}
	}
	seen := make(map[string]struct{}, len(playlists))
	for _, playlist := range playlists {
		if !safePlaylistID(playlist.ID) || strings.TrimSpace(playlist.Name) == "" {
			return nil, fmt.Errorf("Navidrome 返回了无效歌单记录，已保留原有歌单")
		}
		if _, ok := seen[playlist.ID]; ok {
			return nil, fmt.Errorf("Navidrome 返回了重复歌单编号，已保留原有歌单")
		}
		seen[playlist.ID] = struct{}{}
	}
	return playlists, nil
}

func doJSON(ctx context.Context, method, endpoint string, body []byte, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "gymdl/playlist-catalog")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-Nd-Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("Navidrome 网络请求失败")
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return payload, nil
}
