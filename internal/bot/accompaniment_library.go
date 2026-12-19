package bot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/utils"
	"golang.org/x/sync/singleflight"
)

const (
	accompanimentIndexTimeout = 3 * time.Minute
	accompanimentScanTimeout  = 10 * time.Minute
	accompanimentRefreshEvery = 15 * time.Minute
	accompanimentLibraryError = "曲库读取暂时失败，后台会继续重试；稍后重新发送 /accompaniment。"
)

// Published snapshots are immutable. Failed refreshes leave the previous
// snapshot available, including after a restart.
type accompanimentLibrarySnapshot struct {
	Files       []web.FileEntry   `json:"files"`
	Covers      map[string]string `json:"covers"`
	RefreshedAt time.Time         `json:"refreshed_at,omitempty"`
}

func (app *BotApp) accompanimentLibrarySource() string {
	cfg := app.cfg
	var library, navidrome string
	if cfg.Tidy.Mode == 2 && cfg.WebDAV != nil {
		library = cfg.WebDAV.WebDAVUrl + "\x00" + cfg.WebDAV.WebDAVDir + "\x00" + cfg.WebDAV.WebDAVUser
	} else {
		library = cfg.Tidy.DistDir
	}
	if cfg.PlaylistOrganizer != nil {
		navidrome = cfg.PlaylistOrganizer.NavidromeURL + "\x00" + cfg.PlaylistOrganizer.NavidromeUsername
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", cfg.Tidy.Mode, library, navidrome))))
}

func (app *BotApp) restoreAccompanimentLibrary() {
	var raw []byte
	db := app.accompanimentLibraryDB()
	if db == nil {
		return
	}
	err := db.QueryRow(
		"SELECT snapshot FROM accompaniment_library_cache WHERE id=1 AND source=?", app.accompanimentLibrarySource(),
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	var snapshot accompanimentLibrarySnapshot
	if err != nil || json.Unmarshal(raw, &snapshot) != nil || snapshot.Files == nil {
		utils.WarnWithFormat("[Telegram] Could not restore the accompaniment library cache")
		return
	}
	app.accompaniment.mu.Lock()
	app.accompaniment.library = &snapshot
	app.accompaniment.mu.Unlock()
}

func (app *BotApp) accompanimentLibrary() *accompanimentLibrarySnapshot {
	state := &app.accompaniment
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.library
}

func (app *BotApp) waitAccompanimentLibrary(ctx context.Context) (*accompanimentLibrarySnapshot, error) {
	if snapshot := app.accompanimentLibrary(); snapshot != nil {
		return snapshot, nil
	}
	select {
	case result := <-app.refreshAccompanimentLibrary(false):
		if result.Err != nil {
			return nil, result.Err
		}
		return result.Val.(*accompanimentLibrarySnapshot), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (app *BotApp) refreshAccompanimentLibrary(force bool) <-chan singleflight.Result {
	state := &app.accompaniment
	return state.indexFlight.DoChan("library", func() (any, error) {
		previous := app.accompanimentLibrary()
		if previous != nil && !force {
			return previous, nil
		}
		parent := state.libraryCtx
		if parent == nil {
			parent = context.Background()
		}
		ctx, cancel := context.WithTimeout(parent, accompanimentScanTimeout)
		defer cancel()
		return app.loadAccompanimentLibrary(ctx, previous)
	})
}

func (app *BotApp) loadAccompanimentLibrary(ctx context.Context, previous *accompanimentLibrarySnapshot) (*accompanimentLibrarySnapshot, error) {
	started := time.Now()
	scanCtx, cancelScan := context.WithTimeout(ctx, accompanimentScanTimeout-35*time.Second)
	files, incomplete, err := web.ListAllLibraryAudio(scanCtx, app.cfg)
	scanErr := scanCtx.Err()
	cancelScan()
	if err != nil || incomplete {
		if !errors.Is(scanErr, context.Canceled) {
			utils.WarnWithFormat("[Telegram] Accompaniment library refresh failed after %s: incomplete=%t timeout=%t", time.Since(started).Round(time.Millisecond), incomplete, errors.Is(scanErr, context.DeadlineExceeded))
		}
		return nil, errors.New("accompaniment library scan failed")
	}
	files = slices.DeleteFunc(files, func(file web.FileEntry) bool {
		return file.Size <= 0
	})
	if files == nil {
		files = []web.FileEntry{}
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].ModTime.Equal(files[j].ModTime) {
			return files[i].ModTime.After(files[j].ModTime)
		}
		return files[i].Path < files[j].Path
	})
	snapshot := &accompanimentLibrarySnapshot{Files: files, RefreshedAt: time.Now()}
	cfg := app.cfg.PlaylistOrganizer
	if cfg != nil && cfg.NavidromeURL != "" && cfg.NavidromeUsername != "" && cfg.NavidromePassword != "" {
		lookupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		songs, err := discovery.ReadNavidromeAudio(lookupCtx, cfg, nil)
		cancel()
		if err == nil {
			snapshot.Covers = matchAccompanimentCovers(files, songs)
		} else if ctx.Err() == nil {
			utils.WarnWithFormat("[Telegram] Accompaniment thumbnail lookup failed; keeping cached mappings")
			if previous != nil {
				snapshot.Covers = previous.Covers
			}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	state := &app.accompaniment
	state.mu.Lock()
	state.library = snapshot
	state.mu.Unlock()
	if db := app.accompanimentLibraryDB(); db != nil {
		raw, err := json.Marshal(snapshot)
		if err == nil {
			_, err = db.ExecContext(ctx, `INSERT INTO accompaniment_library_cache(id, source, snapshot)
				VALUES(1, ?, ?) ON CONFLICT(id) DO UPDATE SET source=excluded.source, snapshot=excluded.snapshot`,
				app.accompanimentLibrarySource(), raw)
		}
		if err != nil && ctx.Err() == nil {
			utils.WarnWithFormat("[Telegram] Could not save the accompaniment library cache")
		}
	}
	utils.InfoWithFormat("[Telegram] Accompaniment library refreshed: songs=%d covers=%d elapsed=%s", len(files), len(snapshot.Covers), time.Since(started).Round(time.Millisecond))
	return snapshot, nil
}

func matchAccompanimentCovers(files []web.FileEntry, songs []discovery.NavidromeAudio) map[string]string {
	type fileVersion struct {
		size int64
		ext  string
	}
	exact := make(map[string]string, len(songs))
	suffix := make(map[string]string, len(songs))
	byVersion := make(map[fileVersion]discovery.NavidromeAudio, len(songs))
	for _, song := range songs {
		version := fileVersion{song.Size, coverFileExtension(song.Suffix, song.Path)}
		if version.size > 0 && version.ext != "" {
			if _, duplicate := byVersion[version]; duplicate {
				byVersion[version] = discovery.NavidromeAudio{}
			} else {
				byVersion[version] = song
			}
		}
		key := libraryCoverPath(song.Path)
		if key == "" {
			continue
		}
		id := navidromeAccompanimentCoverID(song)
		if id == "" {
			continue
		}
		recordAccompanimentCover(exact, key, id)
		for i := strings.IndexByte(key, '/'); i >= 0; i = strings.IndexByte(key, '/') {
			key = key[i+1:]
			if strings.Contains(key, "/") {
				recordAccompanimentCover(suffix, key, id)
			}
		}
	}
	fileVersions := make(map[fileVersion]int, len(files))
	for _, file := range files {
		fileVersions[fileVersion{file.Size, coverFileExtension(file.Ext, file.Path)}]++
	}
	resolved := make(map[string]string, len(files))
	for _, file := range files {
		key := libraryCoverPath(file.Path)
		id, found := exact[key]
		if !found {
			id, found = suffix[key]
		}
		// WebDAV and Navidrome can expose different names for the same
		// file. Require a unique byte size and format on both sides, plus
		// matching track metadata before using that file's cover.
		if !found {
			version := fileVersion{file.Size, coverFileExtension(file.Ext, file.Path)}
			if song, ok := byVersion[version]; ok && fileVersions[version] == 1 && sameAccompanimentCoverMetadata(file, song) {
				id = navidromeAccompanimentCoverID(song)
			}
		}
		if id != "" {
			resolved[key] = id
		}
	}
	return resolved
}

func navidromeAccompanimentCoverID(song discovery.NavidromeAudio) string {
	if web.ValidLibraryCoverID(song.CoverArt) {
		return song.CoverArt
	}
	if web.ValidLibraryCoverID(song.ID) {
		return song.ID
	}
	return ""
}

func coverFileExtension(ext, filename string) string {
	if ext == "" {
		ext = path.Ext(libraryCoverPath(filename))
	}
	return strings.ToLower(strings.TrimPrefix(ext, "."))
}

func sameAccompanimentCoverMetadata(file web.FileEntry, song discovery.NavidromeAudio) bool {
	title, artist := accompanimentFileIdentity(file)
	album := discovery.Normalize(song.Album)
	return discovery.ArtistCreditsOverlap(artist, song.Artist) &&
		((album != "" && album == discovery.Normalize(file.Album)) ||
			(song.Title != "" && discovery.Normalize(song.Title) == discovery.Normalize(title)))
}

func recordAccompanimentCover(covers map[string]string, key, id string) {
	if existing, found := covers[key]; found && existing != id {
		id = ""
	}
	covers[key] = id
}

func libraryCoverPath(value string) string {
	value = strings.ReplaceAll(strings.TrimSpace(value), "\\", "/")
	return strings.TrimPrefix(path.Clean("/"+value), "/")
}

func (app *BotApp) runAccompanimentLibrary(ctx context.Context) {
	for ctx.Err() == nil {
		started := time.Now()
		delay := accompanimentRefreshEvery
		select {
		case <-ctx.Done():
			return
		case result := <-app.refreshAccompanimentLibrary(true):
			if result.Err == nil {
				app.warmAccompanimentThumbnails(ctx, result.Val.(*accompanimentLibrarySnapshot))
			} else {
				delay = time.Since(started) + time.Minute
			}
		}
		timer := time.NewTimer(max(time.Second, delay-time.Since(started)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (app *BotApp) warmAccompanimentThumbnails(ctx context.Context, snapshot *accompanimentLibrarySnapshot) {
	if len(snapshot.Covers) == 0 || ctx.Err() != nil {
		return
	}
	cfg := app.cfg.PlaylistOrganizer
	const maxPrewarmedCovers = 3500
	seen := make(map[string]bool, min(maxPrewarmedCovers, len(snapshot.Covers)))
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, 4)
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for _, file := range snapshot.Files {
		id := snapshot.Covers[libraryCoverPath(file.Path)]
		if id == "" || seen[id] {
			continue
		}
		if len(seen) == maxPrewarmedCovers {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		seen[id] = true
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-slots }()
			_ = web.WarmLibraryThumbnail(ctx, cfg, id)
		}()
	}
}
