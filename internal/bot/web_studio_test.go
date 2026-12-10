package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
)

func TestWebPreviewSongsKeepsTenTrackPreview(t *testing.T) {
	draft := aiPlaylistDraft{Plan: aiPlaylistPlan{Playlist: make([]aiPlaylistPlanItem, 12)}}
	for index := range draft.Plan.Playlist {
		id := strconv.Itoa(index + 1)
		draft.Plan.Playlist[index] = aiPlaylistPlanItem{ID: id, Reason: "reason"}
		draft.Candidates = append(draft.Candidates, aiPlaylistCandidate{ID: id, Title: "Song " + id})
	}
	preview := webPreviewSongs(draft)
	if len(preview) != 10 {
		t.Fatalf("WebApp preview = %d songs, want 10", len(preview))
	}
	if preview[0].Title != "Song 1" || preview[9].Title != "Song 10" {
		t.Fatalf("WebApp preview range = %q through %q", preview[0].Title, preview[9].Title)
	}
}

func TestWebPreviewRejectsIncompleteRequests(t *testing.T) {
	app := &BotApp{cfg: &config.Config{}}
	studio := webStudio{app: app}
	ctx := context.Background()
	cases := []web.AIPreviewRequest{
		{},
		{Name: "夜间", PlaylistID: "abc"},
		{Name: "夜间", Preset: "instrumental", Request: "安静"},
		{Name: "夜间", Request: ""},
		{Name: "夜间", Seed: "   ", Request: ""},
	}
	for _, req := range cases {
		if _, err := studio.Preview(ctx, req); err == nil {
			t.Fatalf("request %#v should be rejected before any playlist run", req)
		}
	}
	if len(app.aiPlaylistRunning) != 0 {
		t.Fatal("rejected preview must not hold the playlist maintenance lock")
	}
}

func TestWebPreviewAcceptsSeedWithoutTheme(t *testing.T) {
	app := &BotApp{cfg: &config.Config{}}
	studio := webStudio{app: app}
	_, err := studio.Preview(context.Background(), web.AIPreviewRequest{Name: "夜间", Seed: "晴天 - 周杰伦"})
	if err == nil || strings.Contains(err.Error(), "请写明希望生成的音乐主题") {
		t.Fatalf("a seed song should pass the theme check, err=%v", err)
	}
	if len(app.aiPlaylistRunning) != 0 {
		t.Fatal("failed preview must release the playlist maintenance lock")
	}
}

func TestWebConfirmExpiredPreview(t *testing.T) {
	app := &BotApp{cfg: &config.Config{}}
	_, err := (webStudio{app: app}).Confirm(context.Background(), "missing")
	if err == nil || !strings.Contains(err.Error(), "预览已过期") {
		t.Fatalf("expired confirm error = %v", err)
	}
}

func TestWebEnqueueSkipsDismissedTrack(t *testing.T) {
	store, dbPath := openWebStudioDiscovery(t)
	app := &BotApp{cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"42"}}}, discovery: &discovery.Service{Store: store}}
	studio := webStudio{app: app}
	ctx := context.Background()
	track := web.DiscoveryTrack{Platform: "netease", ID: "1", Title: "Wound Up", Artist: "Example", URL: "https://example.com/a", Verified: true}
	results, err := studio.Enqueue(ctx, []web.DiscoveryTrack{track})
	if err != nil || len(results) != 1 || results[0].State != "queued" {
		t.Fatalf("first enqueue results=%+v err=%v", results, err)
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })
	var raw string
	if err = rawDB.QueryRow(`SELECT track_json FROM discovery_jobs WHERE user_id=42`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored discovery.Track
	if err = json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.CardAction != "" {
		t.Fatalf("stored card action = %q", stored.CardAction)
	}
	if _, err = studio.Dismiss(ctx, []web.DiscoveryTrack{track}); err != nil {
		t.Fatal(err)
	}
	results, err = studio.Enqueue(ctx, []web.DiscoveryTrack{track})
	if err != nil || len(results) != 1 || results[0].State != "skipped" {
		t.Fatalf("second enqueue results=%+v err=%v", results, err)
	}
}

func TestWebEnqueueReportsEveryTrackDecision(t *testing.T) {
	store, _ := openWebStudioDiscovery(t)
	app := &BotApp{cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"42"}}}, discovery: &discovery.Service{Store: store}}
	studio := webStudio{app: app}
	ctx := context.Background()
	first := web.DiscoveryTrack{Platform: "netease", ID: "1", Title: "A", Artist: "甲", URL: "https://example.com/a", Verified: true}
	second := web.DiscoveryTrack{Platform: "netease", ID: "2", Title: "B", Artist: "乙", URL: "https://example.com/b", Verified: true}
	if _, err := studio.Dismiss(ctx, []web.DiscoveryTrack{second}); err != nil {
		t.Fatal(err)
	}
	results, err := studio.Enqueue(ctx, []web.DiscoveryTrack{first, second})
	if err != nil || len(results) != 2 {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	if results[0].State != "queued" || results[1].State != "skipped" || results[1].Reason == "" {
		t.Fatalf("per-track decisions = %+v", results)
	}
}

func TestWebRestorePreferenceMakesTheSongAvailableAgain(t *testing.T) {
	store, _ := openWebStudioDiscovery(t)
	app := &BotApp{cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"42"}}}, discovery: &discovery.Service{Store: store}}
	studio := webStudio{app: app}
	ctx := context.Background()
	track := web.DiscoveryTrack{Platform: "netease", ID: "1", Title: "Wound Up", Artist: "Example", URL: "https://example.com/a", Verified: true}
	if _, err := studio.Dismiss(ctx, []web.DiscoveryTrack{track}); err != nil {
		t.Fatal(err)
	}
	if count, err := studio.Restore(ctx, []web.DiscoveryTrack{track}); err != nil || count != 1 {
		t.Fatalf("restore count=%d err=%v", count, err)
	}
	excluded, err := store.Excluded(ctx, 42)
	if err != nil || excluded[discovery.Identity(studioDiscoveryTrack(track))] {
		t.Fatalf("preference was not restored: %+v err=%v", excluded, err)
	}
}

func TestWebRediscoverPreviewDoesNotConsumeTheShownWindow(t *testing.T) {
	store, _ := openWebStudioDiscovery(t)
	played := time.Date(2024, 3, 2, 15, 0, 0, 0, time.Local)
	history := []discovery.Track{
		{Platform: "netease", ID: "h1", Title: "Hist", Artist: "HA", URL: "https://music.163.com/song?id=h1", Verified: true, Plays: 3, LastPlayed: played},
		{Platform: "netease", ID: "h2", Title: "Other", Artist: "HB", URL: "https://music.163.com/song?id=h2", Verified: true, Plays: 2},
		{Platform: "netease", ID: "h3", Title: "Third", Artist: "HC", URL: "https://music.163.com/song?id=h3", Verified: true, Plays: 1},
	}
	app := &BotApp{
		cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"42"}}},
		discovery: &discovery.Service{
			Store:    store,
			Provider: studioResolveProvider{},
			Library:  emptyDiscoveryLibrary{},
			History: func(context.Context) ([]discovery.Track, error) {
				return history, nil
			},
		},
	}
	ctx := context.Background()
	first, err := (webStudio{app: app}).Rediscover(ctx, "netease", 1)
	if err != nil || len(first.Tracks) != 1 {
		t.Fatalf("first batch=%d err=%v", len(first.Tracks), err)
	}
	sawPlayed := false
	for _, track := range first.Tracks {
		if track.Plays == 0 {
			t.Fatalf("plays were dropped: %+v", track)
		}
		if track.ID == "h1" && track.Plays == 3 && track.LastPlayed == "2024-03-02" {
			sawPlayed = true
		}
	}
	if !sawPlayed {
		t.Fatalf("last played was dropped: %+v", first.Tracks)
	}
	second, err := (webStudio{app: app}).Rediscover(ctx, "netease", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Tracks) != 1 {
		t.Fatalf("web preview consumed the shown window: %+v", second.Tracks)
	}
	prefs, err := store.Exclusions(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if len(prefs) != 0 {
		t.Fatalf("web preview wrote exclusions: %+v", prefs)
	}
}

type studioResolveProvider struct{}

func (studioResolveProvider) Fetch(context.Context, string) (discovery.Snapshot, error) {
	return discovery.Snapshot{}, nil
}
func (studioResolveProvider) Resolve(context.Context, discovery.Track, string) (discovery.Track, error) {
	return discovery.Track{}, nil
}
func (studioResolveProvider) ResolveOn(_ context.Context, track discovery.Track, platform string) (discovery.Track, error) {
	track.Platform = platform
	track.Verified = true
	return track, nil
}
func (studioResolveProvider) Enrich(context.Context, discovery.Track) (discovery.Track, bool, error) {
	return discovery.Track{}, false, nil
}

type emptyDiscoveryLibrary struct{}

func (emptyDiscoveryLibrary) Contains(context.Context, discovery.Track) (bool, error) {
	return false, nil
}

func TestWebFavoriteBindDoesNotQueueTheCurrentLibrary(t *testing.T) {
	store, _ := openWebStudioDiscovery(t)
	app := &BotApp{
		cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"42"}}},
		discovery: &discovery.Service{
			Store:   store,
			Enabled: false,
			Provider: favoriteSnapshotProvider{snap: discovery.Snapshot{
				Platform: "netease", Account: "12345678901", Complete: true,
				Tracks: []discovery.Track{{Platform: "netease", ID: "1", Title: "晴天", Artist: "周杰伦"}},
			}},
		},
	}
	studio := webStudio{app: app}
	ctx := context.Background()
	preview, err := studio.PreviewFavorite(ctx, "netease")
	if err != nil || preview.Count != 1 || preview.Token == "" || preview.Account != "123…901" || preview.Enabled {
		t.Fatalf("preview = %#v err=%v", preview, err)
	}
	if len(preview.Samples) != 1 || preview.Samples[0].Title != "晴天" || preview.Samples[0].Artist != "周杰伦" {
		t.Fatalf("samples = %#v", preview.Samples)
	}
	page, err := studio.BindFavorite(ctx, preview.Token)
	if err != nil || !strings.Contains(page.Notice, "未下载") {
		t.Fatalf("bind page = %#v err=%v", page, err)
	}
	if len(page.Platforms) != 3 || !page.Platforms[0].Bound || page.Platforms[0].Account != "123…901" || page.Platforms[0].State != "已绑定 · 自动同步未启用" || page.Platforms[0].LastSync == "" {
		t.Fatalf("platforms = %#v", page.Platforms)
	}
	jobs, err := store.Jobs(ctx, 42, false)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("bind queued jobs = %#v err=%v", jobs, err)
	}
	if _, err = studio.BindFavorite(ctx, preview.Token); err == nil {
		t.Fatal("baseline confirmation was reusable")
	}
	if app.favoritesCommandMu.TryLock() {
		app.favoritesCommandMu.Unlock()
	} else {
		t.Fatal("favorite preview kept the shared lock")
	}
}

type favoriteSnapshotProvider struct {
	snap discovery.Snapshot
}

func (p favoriteSnapshotProvider) Fetch(context.Context, string) (discovery.Snapshot, error) {
	return p.snap, nil
}
func (favoriteSnapshotProvider) Resolve(context.Context, discovery.Track, string) (discovery.Track, error) {
	return discovery.Track{}, nil
}
func (favoriteSnapshotProvider) ResolveOn(context.Context, discovery.Track, string) (discovery.Track, error) {
	return discovery.Track{}, nil
}
func (favoriteSnapshotProvider) Enrich(context.Context, discovery.Track) (discovery.Track, bool, error) {
	return discovery.Track{}, false, nil
}

func TestWebRediscoverEnqueueReportsFirstSubmissionAsQueued(t *testing.T) {
	store, err := discovery.Open(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	track := discovery.Track{Platform: "netease", ID: "1", Title: "一", Artist: "甲", URL: "https://music.163.com/song?id=1", Verified: true}
	app := &BotApp{cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"42"}}}, discovery: &discovery.Service{Store: store}}
	studio := webStudio{app: app}
	results, err := studio.Enqueue(context.Background(), []web.DiscoveryTrack{webDiscoveryTrack(track)})
	if err != nil || len(results) != 1 || results[0].State != "queued" {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	results, err = studio.Enqueue(context.Background(), []web.DiscoveryTrack{webDiscoveryTrack(track)})
	if err != nil || len(results) != 1 || results[0].State != "skipped" {
		t.Fatalf("second submission results=%+v err=%v", results, err)
	}
}

func TestWebFavoritesUsesAggregateIngestExceptions(t *testing.T) {
	store, _ := openWebStudioDiscovery(t)
	app := &BotApp{
		cfg:       &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"42"}}},
		discovery: &discovery.Service{Store: store, Enabled: true},
	}
	ctx := context.Background()
	for i := 0; i < 105; i++ {
		if _, err := store.Enqueue(ctx, 42, 42, discovery.Track{Platform: "netease", ID: strconv.Itoa(i), Title: "Song", Artist: fmt.Sprintf("Artist %d", i), Verified: true}); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := store.Jobs(ctx, 42, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs[:3] {
		if err = store.Finish(ctx, job, discovery.Failed, "失败", "", 0); err != nil {
			t.Fatal(err)
		}
	}
	page, err := (webStudio{app: app}).FavoriteStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for _, item := range page.Queue {
		if item.State == discovery.Failed {
			failed = item.Count
		}
	}
	if failed != 3 || len(page.IngestExceptions) != 3 {
		t.Fatalf("aggregate exceptions=%d page=%+v", failed, page.IngestExceptions)
	}
}

func TestFavoritePreviewSamplesSkipBlankTitles(t *testing.T) {
	samples := favoritePreviewSamples([]discovery.Track{
		{Title: "  ", Artist: "空", ID: "drop"},
		{Title: "晴天", Artist: " 周杰伦 ", ID: "secret", URL: "https://secret.example/song"},
		{Title: "七里香", Artist: "周杰伦"},
		{Title: "夜曲", Artist: "周杰伦"},
		{Title: "稻香", Artist: "周杰伦"},
		{Title: "青花瓷", Artist: "周杰伦"},
		{Title: "告白气球", Artist: "周杰伦"},
		{Title: "搁浅", Artist: "周杰伦"},
	})
	if len(samples) != 6 || samples[0].Title != "晴天" || samples[0].Artist != "周杰伦" || samples[5].Title != "告白气球" {
		t.Fatalf("samples = %#v", samples)
	}
}

func TestWebStudioRequiresOwner(t *testing.T) {
	store, _ := openWebStudioDiscovery(t)
	app := &BotApp{cfg: &config.Config{}, discovery: &discovery.Service{Store: store}}
	if _, err := (webStudio{app: app}).Enqueue(context.Background(), []web.DiscoveryTrack{{Platform: "netease", ID: "1", Title: "A", Artist: "B", Verified: true}}); err == nil || !strings.Contains(err.Error(), "授权用户") {
		t.Fatalf("missing owner error = %v", err)
	}
}

func openWebStudioDiscovery(t *testing.T) (*discovery.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gymdl.sqlite3")
	store, err := discovery.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, path
}

func TestFavoriteReviewExposesPagesBeyondCardPreview(t *testing.T) {
	store, _ := openWebStudioDiscovery(t)
	app := &BotApp{cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"42"}}}, discovery: &discovery.Service{Store: store}}
	ctx := context.Background()
	for i := 0; i < 32; i++ {
		if _, err := store.Enqueue(ctx, 42, 42, discovery.Track{Platform: "netease", ID: strconv.Itoa(i), Title: fmt.Sprintf("Song %02d", i), Artist: "Artist", Verified: true}); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := store.Jobs(ctx, 42, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		if err := store.Finish(ctx, job, discovery.Failed, "测试失败", "", 0); err != nil {
			t.Fatal(err)
		}
	}
	studio := webStudio{app: app}
	page, err := studio.FavoriteReview(ctx, discovery.Failed, "netease", "Song", 24, 12)
	if err != nil || page.Total != 32 || len(page.Items) != 8 {
		t.Fatalf("review total=%d items=%d err=%v", page.Total, len(page.Items), err)
	}
	for _, item := range page.Items {
		if item.State != discovery.Failed || item.Platform != "netease" || item.Error != "测试失败" || item.ID == "" {
			t.Fatalf("incomplete review item: %+v", item)
		}
	}
	app.cfg.Telegram.AllowedUsers = []string{"99"}
	page, err = studio.FavoriteReview(ctx, discovery.Failed, "", "", 0, 12)
	if err != nil || page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("review leaked another owner's queue: %+v %v", page, err)
	}
}
