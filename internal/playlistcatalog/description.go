package playlistcatalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/config"
)

type editablePlaylist struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Comment string          `json:"comment"`
	Public  bool            `json:"public"`
	Sync    bool            `json:"sync"`
	Rules   json.RawMessage `json:"rules"`
}

// WriteDescription verifies the displayed revision and confirms the remote write
// before updating SQLite. Internal markers are never overwritten by this editor.
func (s *Store) WriteDescription(ctx context.Context, cfg *config.PlaylistOrganizerConfig, id, previous, description string) error {
	next, err := cleanDesc(description)
	if err != nil {
		return err
	}
	if !safePlaylistID(id) {
		return fmt.Errorf("歌单编号无效")
	}
	if cfg == nil || cfg.NavidromeURL == "" || cfg.NavidromeUsername == "" || cfg.NavidromePassword == "" {
		return fmt.Errorf("尚未配置 Navidrome")
	}
	catalogMu.Lock()
	defer catalogMu.Unlock()
	var name, saved, comment string
	if err := s.db.QueryRowContext(ctx, `SELECT name,description,comment FROM playlist_catalog WHERE id=? AND active=1`, id).Scan(&name, &saved, &comment); err != nil {
		return fmt.Errorf("读取歌单失败，请刷新列表")
	}
	if saved != previous || !usablePlaylistName(name) {
		return fmt.Errorf("歌单或描述已变化，请重新查看")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.NavidromeURL), "/")
	token, err := login(ctx, base, cfg.NavidromeUsername, cfg.NavidromePassword)
	if err != nil {
		return err
	}
	endpoint, err := url.JoinPath(base, "api", "playlist", id)
	if err != nil {
		return fmt.Errorf("Navidrome 地址无效")
	}
	read := func() (editablePlaylist, error) {
		var item editablePlaylist
		data, err := doJSON(ctx, http.MethodGet, endpoint, nil, token)
		if err != nil {
			return item, err
		}
		if err := json.Unmarshal(data, &item); err != nil || item.ID != id || item.Name == "" {
			return item, fmt.Errorf("Navidrome 歌单无法确认，请刷新列表")
		}
		return item, nil
	}
	current, err := read()
	if err != nil {
		return err
	}
	if current.Name != name || (strings.TrimSpace(current.Comment) != comment && current.Comment != next) {
		return fmt.Errorf("Navidrome 歌单或描述已变化，请先同步歌单再编辑")
	}
	if current.Sync || (len(current.Rules) > 0 && string(current.Rules) != "null") || strings.HasPrefix(strings.TrimSpace(current.Comment), "gymdl-") {
		return fmt.Errorf("此歌单由外部同步或系统管理，请在来源处修改描述")
	}
	// Retrying after an uncertain response is safe when the requested value exists.
	if current.Comment != next {
		body, _ := json.Marshal(map[string]any{"id": id, "name": current.Name, "comment": next, "public": current.Public})
		if _, err := doJSON(ctx, http.MethodPut, endpoint, body, token); err != nil {
			return fmt.Errorf("Navidrome 保存未确认，请同步后重试: %w", err)
		}
		verified, err := read()
		if err != nil {
			return fmt.Errorf("Navidrome 保存未确认，请同步后重试: %w", err)
		}
		if verified.Name != current.Name || verified.Comment != next {
			return fmt.Errorf("Navidrome 保存结果已变化，请同步后重新查看")
		}
	}
	result, err := s.db.ExecContext(ctx, `UPDATE playlist_catalog SET description=?,comment=?,updated_at=? WHERE id=? AND active=1 AND description=? AND comment=?`, next, next, time.Now().Unix(), id, previous, comment)
	if err != nil {
		return fmt.Errorf("Navidrome 已保存，本地刷新失败，请同步歌单")
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return fmt.Errorf("Navidrome 已保存，本地状态已变化，请同步歌单")
	}
	return nil
}

// migrateLocalDescriptions performs the one-time user-approved bootstrap from
// the existing Bot catalog to Navidrome. Subsequent refreshes are remote-owned.
func (s *Store) migrateLocalDescriptions(ctx context.Context, cfg *config.PlaylistOrganizerConfig, remotes []Remote) ([]Remote, error) {
	var done int
	err := s.db.QueryRowContext(ctx, `SELECT description_migration_done FROM playlist_catalog_state WHERE id=1`).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if done == 1 {
		return remotes, nil
	}
	rows, err := s.Active(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		_, err := s.db.ExecContext(ctx, `INSERT INTO playlist_catalog_state(id,synced_at,description_migration_done) VALUES(1,0,1) ON CONFLICT(id) DO UPDATE SET description_migration_done=1`)
		return remotes, err
	}
	remoteByID := make(map[string]Remote, len(remotes))
	for _, row := range remotes {
		remoteByID[row.ID] = row
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.NavidromeURL), "/")
	token, err := login(ctx, base, cfg.NavidromeUsername, cfg.NavidromePassword)
	if err != nil {
		return nil, err
	}
	for _, local := range rows {
		if strings.TrimSpace(local.Desc) == "" {
			continue
		}
		remote, ok := remoteByID[local.ID]
		if !ok {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(remote.Comment), "gymdl-") {
			continue
		}
		desired := normalizeDesc(local.Desc)
		if desired == strings.TrimSpace(remote.Comment) {
			continue
		}
		endpoint, err := url.JoinPath(base, "api", "playlist", local.ID)
		if err != nil {
			return nil, fmt.Errorf("Navidrome 地址无效")
		}
		payload, err := doJSON(ctx, http.MethodGet, endpoint, nil, token)
		if err != nil {
			return nil, fmt.Errorf("读取歌单以迁移已有描述失败: %w", err)
		}
		var current editablePlaylist
		if err = json.Unmarshal(payload, &current); err != nil || current.ID != local.ID || current.Name != local.Name {
			return nil, fmt.Errorf("歌单在首次迁移期间发生变化，请同步后重试")
		}
		if strings.HasPrefix(strings.TrimSpace(current.Comment), "gymdl-") {
			continue
		}
		if current.Sync || (len(current.Rules) > 0 && string(current.Rules) != "null") {
			continue
		}
		if strings.TrimSpace(current.Comment) != strings.TrimSpace(remote.Comment) {
			if strings.TrimSpace(current.Comment) == desired {
				remoteByID[local.ID] = Remote{ID: remote.ID, Name: remote.Name, Comment: desired}
				continue
			}
			return nil, fmt.Errorf("歌单描述在首次迁移期间发生变化，请同步后重试")
		}
		body, _ := json.Marshal(map[string]any{"id": local.ID, "name": current.Name, "comment": desired, "public": current.Public})
		if _, err = doJSON(ctx, http.MethodPut, endpoint, body, token); err != nil {
			return nil, fmt.Errorf("迁移已有歌单描述失败，请同步后重试: %w", err)
		}
		payload, err = doJSON(ctx, http.MethodGet, endpoint, nil, token)
		if err != nil {
			return nil, fmt.Errorf("迁移后的描述未能确认，请同步后重试: %w", err)
		}
		if err = json.Unmarshal(payload, &current); err != nil || current.ID != local.ID || current.Name != local.Name || strings.TrimSpace(current.Comment) != desired {
			return nil, fmt.Errorf("迁移后的描述与预期不同，请同步后重试")
		}
		remoteByID[local.ID] = Remote{ID: remote.ID, Name: remote.Name, Comment: desired}
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO playlist_catalog_state(id,synced_at,description_migration_done) VALUES(1,0,1) ON CONFLICT(id) DO UPDATE SET description_migration_done=1`)
	if err != nil {
		return nil, err
	}
	for i := range remotes {
		if migrated, ok := remoteByID[remotes[i].ID]; ok {
			remotes[i] = migrated
		}
	}
	return remotes, nil
}
