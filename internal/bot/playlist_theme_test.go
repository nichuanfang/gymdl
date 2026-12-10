package bot

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/musicrag"
	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
	tb "gopkg.in/telebot.v4"
)

func TestManagementTargetsPreserveEditedAndClearedThemes(t *testing.T) {
	_, service, _ := managementFixture(t, []string{"a"})
	catalog, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "catalog.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	service.catalog = catalog
	targets, err := service.managementPlaylists(t.Context())
	if err != nil || len(targets) != 1 || playlistTheme(targets[0]) != "安静的音乐" {
		t.Fatalf("first sync targets=%+v err=%v", targets, err)
	}
	if err := catalog.SetDesc(t.Context(), "playlist", "适合通勤的爵士"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"适合通勤的爵士", ""} {
		if err := catalog.SetDesc(t.Context(), "playlist", want); err != nil {
			t.Fatal(err)
		}
		targets, err = service.managementPlaylists(t.Context())
		if err != nil || playlistTheme(targets[0]) != want || targets[0].Description != "安静的音乐" {
			t.Fatalf("saved theme was overwritten or mutated remote metadata: targets=%+v err=%v", targets, err)
		}
		entries, synced, err := loadTidyPlaylists(t.Context(), catalog)
		if err != nil || !synced || len(entries) != 1 || entries[0].Desc != want {
			t.Fatalf("assignment uses another theme: %+v synced=%t err=%v", entries, synced, err)
		}
		app := &BotApp{playlistCatalog: catalog, cfg: &config.Config{PlaylistOrganizer: service.organizer.config}}
		current, exists, err := app.currentPlaylistReviewTarget(t.Context(), "playlist", true)
		if err != nil || !exists || current.Desc != want {
			t.Fatalf("review uses another theme: %+v exists=%t err=%v", current, exists, err)
		}
	}
}

func TestNaturalPlaylistReviewSharesCommandNavigationAndTheme(t *testing.T) {
	t.Chdir(t.TempDir())
	_, service, _ := managementFixture(t, []string{"a"})
	api, calls := maintTestBot(t)
	app := maintTestApp(t, api)
	catalog, err := playlistcatalog.Open("data/catalog.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	store, err := musicrag.Open("data/gymdl.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	previous := openMusicRAG
	openMusicRAG = func() (*musicrag.Store, error) { return store, nil }
	t.Cleanup(func() { openMusicRAG = previous })
	app.playlistCatalog = catalog
	if err := syncManagementCatalog(t.Context(), catalog, []aiPlaylist{{ID: "playlist", Name: "夜间", Description: "旧备注"}}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetDesc(t.Context(), "playlist", "只收轻柔的爵士"); err != nil {
		t.Fatal(err)
	}
	aiCfg := *service.aiConfig
	aiCfg.Enable = true
	app.cfg.AI, app.cfg.PlaylistOrganizer = &aiCfg, service.organizer.config
	app.cfg.AIPlaylist = &config.AIPlaylistConfig{
		PineconeAPIKey: "test", PineconeHost: service.pineconeHost, PineconeNamespace: "test",
		EmbeddingModel: "test", PlaylistSize: 2, CandidateCount: 5,
	}
	api.Handle(&aiPlaylistCallbackEndpoint, app.HandleAIPlaylistCallback)
	output, err := app.managePlaylistTool(withAITelegram(t.Context(), maintContext(api, 7)), map[string]any{"operation": "check", "name": "夜间"})
	if err != nil || !strings.Contains(output, `"opened":true`) {
		t.Fatalf("natural review result=%s err=%v", output, err)
	}
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.text, "歌单体检 · 夜间") })
	session, ok := app.getAIPlaylistSessionByChat(7)
	if !ok || !session.managing || session.target.ID != "playlist" || session.review.theme != "只收轻柔的爵士" {
		t.Fatalf("natural review lost command context: %+v review=%+v", session, session.review)
	}
	updated, ok := app.updatePlaylistReview(session, nil, false)
	if !ok || !aiPlaylistOperationMenu(updated) || len(updated.playlists) != 1 {
		t.Fatal("natural review cannot return to the selected playlist menu")
	}
}

func TestEndingPlaylistReviewReportsRetainedChanges(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7}}
	review := &playlistReviewSession{stage: playlistReviewResults, removed: 3, added: 1}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "review", userID: 7, chatID: 7, message: message, managing: true,
		review: review, expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("register review")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"r_cancel", "review", "0"}, sender: &tb.User{ID: 7},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	text, _ := ctx.edited.(string)
	if !strings.Contains(text, "已移出 3 首 · 已加入 1 首") || !strings.Contains(text, "修改已保留") {
		t.Fatalf("end incorrectly implies rollback: %q", text)
	}
	if _, ok := app.getAIPlaylistSession("review"); ok {
		t.Fatal("ending the review left it active")
	}
}
