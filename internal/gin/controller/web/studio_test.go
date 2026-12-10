package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
)

func TestDiscoveryNoticeSkipsTheOwnedCountWhenSongsRemain(t *testing.T) {
	notice := discoveryNotice("netease", 1, DiscoveryBatch{Tracks: []DiscoveryTrack{{Title: "晴天"}}, SkippedOwned: 4, Unconfirmed: 2})
	if !strings.Contains(notice, "这次先听这首") || !strings.Contains(notice, "4 首曲库已有") || !strings.Contains(notice, "2 首版本无法确认") {
		t.Fatalf("notice = %q", notice)
	}
	empty := discoveryNotice("qq", 1, DiscoveryBatch{SkippedOwned: 2})
	if !strings.Contains(empty, "候选池里") || !strings.Contains(empty, "2 首曲库已有") || strings.Contains(empty, "缺失歌曲") {
		t.Fatalf("empty notice = %q", empty)
	}
	shown := discoveryNotice("netease", 1, DiscoveryBatch{SkippedShown: 3})
	if !strings.Contains(shown, "3 首最近看过") || strings.Contains(shown, "缺失歌曲") {
		t.Fatalf("seen history was misreported as empty library: %q", shown)
	}
}

func TestDiscoveryNoticeExplainsSnapshotFallback(t *testing.T) {
	snapshot := time.Now().Add(-15 * time.Minute).Unix()
	notice := discoveryNotice("netease", 1, DiscoveryBatch{
		Tracks: []DiscoveryTrack{{Title: "晴天"}}, LibraryStale: true, LibrarySnapshotAt: snapshot,
	})
	if !strings.Contains(notice, "曲库连接波动") || !strings.Contains(notice, "15 分钟前") {
		t.Fatalf("snapshot fallback was not visible: %q", notice)
	}
}

func TestPlaylistDescriptionsHideFunctionalPlaylists(t *testing.T) {
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "gymdl.sqlite3")
	store, err := playlistcatalog.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Apply(context.Background(), []playlistcatalog.Remote{
		{ID: "trash", Name: "回收站"},
		{ID: "holder", Name: "歌单"},
		{ID: "ai", Name: "[AI] 夜间"},
		{ID: "zh", Name: "中文"},
	}, nil, time.Unix(1_700_000_000, 0))
	_ = store.Close()
	if err != nil {
		t.Fatal(err)
	}
	SetPlaylistDBPath(path)
	t.Cleanup(func() { SetPlaylistDBPath("") })

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/playlists", nil)
	HandlePlaylistDescriptions(ctx)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "中文") || strings.Contains(recorder.Body.String(), "回收站") || strings.Contains(recorder.Body.String(), "[AI]") {
		t.Fatalf("playlist list = %d %s", recorder.Code, recorder.Body.String())
	}

	body := bytes.NewBufferString(`{"desc":"` + strings.Repeat("字", 201) + `"}`)
	recorder = httptest.NewRecorder()
	ctx, _ = gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: "zh"}}
	ctx.Request = httptest.NewRequest(http.MethodPut, "/playlists/zh/desc", body)
	ctx.Request.Header.Set("Content-Type", "application/json")
	HandleUpdatePlaylistDescription(ctx)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "200") {
		t.Fatalf("long description = %d %s", recorder.Code, recorder.Body.String())
	}

	previous := GetWebConfig()
	SetWebConfig(&config.Config{})
	t.Cleanup(func() { SetWebConfig(previous) })
	recorder = httptest.NewRecorder()
	ctx, _ = gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/playlists/sync", bytes.NewBufferString(`{}`))
	ctx.Request.Header.Set("Content-Type", "application/json")
	HandleSyncPlaylists(ctx)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "尚未配置 Navidrome") {
		t.Fatalf("sync without organizer = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestManualPlaylistSyncImportsNavidromeDescriptions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	remoteComment := "Current Navidrome description"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/login" {
			_, _ = w.Write([]byte(`{"token":"test-token"}`))
			return
		}
		switch r.URL.Path {
		case "/api/playlist":
			_, _ = w.Write([]byte(`[ {"id":"one","name":"One","comment":"` + remoteComment + `"} ]`))
		case "/api/playlist/one":
			if r.Method == http.MethodPut {
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				remoteComment = body["comment"]
				_, _ = w.Write([]byte(`{"id":"one","name":"One","comment":"` + remoteComment + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"one","name":"One","comment":"` + remoteComment + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "catalog.sqlite3")
	store, err := playlistcatalog.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Apply(t.Context(), []playlistcatalog.Remote{{ID: "one", Name: "One", Comment: "Old local description"}}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	previous := GetWebConfig()
	SetWebConfig(&config.Config{PlaylistOrganizer: &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "password"}})
	SetPlaylistDBPath(path)
	t.Cleanup(func() { SetWebConfig(previous); SetPlaylistDBPath("") })
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/playlists/sync", nil)
	HandleSyncPlaylists(ctx)
	if recorder.Code != http.StatusOK {
		t.Fatalf("sync status: %d", recorder.Code)
	}
	if desc, err := store.Description(t.Context(), "one"); err != nil || desc != "Old local description" {
		t.Fatalf("initial migration did not preserve the existing Bot description: %q, %v", desc, err)
	}
}

func TestFavoriteReviewRejectsInvalidFiltersBeforeCallingService(t *testing.T) {
	for _, query := range []string{"state=completed", "platform=unknown", "offset=-1", "offset=abc", "limit=0", "limit=101", "limit=abc"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/discovery/favorites/jobs?"+query, nil)
		HandleFavoriteReview(c)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d, want 400", query, w.Code)
		}
	}
}
