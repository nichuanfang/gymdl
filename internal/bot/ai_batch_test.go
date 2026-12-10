package bot

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/bot/dispatch"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/musicdedupe"
	"github.com/nichuanfang/gymdl/processor/music"
	tb "gopkg.in/telebot.v4"
)

func TestCandidateSongCardShowsOneTrack(t *testing.T) {
	batch := "2026-11-18T05:02:33.123456789Z"
	items := []aichat.Candidate{
		{Token: "a", BatchID: batch, Name: "第一首", Title: "第一首", Artist: "甲", Album: "甲的专辑", Platform: "netease", URL: "https://music.163.com/song?id=1", Note: "适合傍晚听"},
		{Token: "b", BatchID: batch, Name: "A & B", Title: "A & B", Artist: "X <Y>", Platform: "youtube", URL: "https://music.youtube.com/watch?v=1&list=1"},
		{Token: "c", BatchID: batch, Name: "第三首", Title: "第三首", Artist: "丙", Platform: "qq", URL: "https://y.qq.com/n/ryqq/songDetail/3", Owned: true},
	}
	text, markup := candidateSongCard(items, 0, true)
	if strings.Contains(text, "A &amp; B") || strings.Contains(text, "第三首") || !strings.Contains(text, "1/3") {
		t.Fatalf("first song was not alone: %s", text)
	}
	if strings.Contains(text, "推荐") || !strings.Contains(text, " · 1/3\n") || !strings.Contains(text, "<b>"+fmt.Sprintf(`<a href="%s">第一首</a>`, discoveryListenURL(items[0].URL))+"</b>") || !strings.Contains(text, "甲 · 甲的专辑") || !strings.Contains(text, "<i>适合傍晚听</i>") || !strings.Contains(text, "网易云") || strings.Contains(text, "左右翻看，点下载才入库") {
		t.Fatalf("card layout: %s", text)
	}
	if strings.Contains(text, "歌曲:") || strings.Contains(text, "说明:") || strings.Contains(text, "艺人:") {
		t.Fatalf("form labels returned: %s", text)
	}
	labels := buttonTexts(markup)
	for _, unwanted := range []string{"试听", "下载前 3 首", "全部下载", "1. 第一首", "上一首"} {
		if labels[unwanted] {
			t.Fatalf("old button still present: %s", unwanted)
		}
	}
	if !labels["下载"] || !labels["下一首 →"] || !labels["下载待入库的 2 首"] || !labels["换一批"] || labels["更多"] {
		t.Fatalf("missing song actions: %#v", labels)
	}
	if got := buttonRowTexts(markup); len(got) != 3 || got[0][0] != "下载" || got[1][0] != "下一首 →" || !slices.Contains(got[2], "下载待入库的 2 首") || !slices.Contains(got[2], "换一批") || len(buttonTexts(markup)) > 6 {
		t.Fatalf("button rows = %#v", got)
	}
	if markup.InlineKeyboard[0][0].Data != "download|a" || markup.InlineKeyboard[2][1].Data != "more|"+batch {
		t.Fatalf("callbacks = %s / %s", markup.InlineKeyboard[0][0].Data, markup.InlineKeyboard[2][0].Data)
	}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if len("\fai_candidate|"+button.Data) > 64 {
				t.Fatalf("callback too long: %s", button.Data)
			}
		}
	}
	second, secondMarkup := candidateSongCard(items, 1, true)
	if !strings.Contains(second, `<b><a href="https://music.youtube.com/watch?v=1&amp;list=1">A &amp; B</a></b>`) || !strings.Contains(second, "X &lt;Y&gt;") || strings.Contains(second, "第一首") || strings.Contains(second, "专辑:") {
		t.Fatalf("second song lost its link: %s", second)
	}
	if got := buttonRowTexts(secondMarkup); len(got) != 3 || got[0][0] != "下载" || got[1][0] != "← 上一首" || got[1][1] != "下一首 →" || !slices.Contains(got[2], "下载待入库的 2 首") || !slices.Contains(got[2], "换一批") || len(buttonTexts(secondMarkup)) > 6 {
		t.Fatalf("middle pager = %#v", got)
	}
	owned, ownedMarkup := candidateSongCard(items, 2, true)
	if !strings.Contains(owned, "已入库") || buttonTexts(ownedMarkup)["下载"] || !buttonTexts(ownedMarkup)["← 上一首"] {
		t.Fatalf("owned song kept a download button: %s %#v", owned, buttonTexts(ownedMarkup))
	}
	if got := buttonRowTexts(ownedMarkup); len(got) != 2 || got[0][0] != "← 上一首" || !slices.Contains(got[1], "下载待入库的 2 首") || !slices.Contains(got[1], "换一批") || len(buttonTexts(ownedMarkup)) > 6 {
		t.Fatalf("owned song rows = %#v", got)
	}
	moreText, moreMarkup := candidateSongCardWithMore(items, 0, true, true)
	if moreText == "" || len(buttonTexts(moreMarkup)) > 6 || !buttonTexts(moreMarkup)["下载待入库的 2 首"] || !buttonTexts(moreMarkup)["换一批"] || buttonTexts(moreMarkup)["返回歌曲"] {
		t.Fatalf("candidate more controls = %v", buttonRowTexts(moreMarkup))
	}
	stored := candidateModelOrder([]aichat.Candidate{items[2], items[1], items[0]})
	if stored[0].Token != "a" || stored[2].Token != "c" {
		t.Fatalf("model order = %#v", stored)
	}
}

func TestCandidateSongCardPutsRefreshBesideTheOnlyDownload(t *testing.T) {
	item := aichat.Candidate{Token: "only", BatchID: "batch", Name: "Only Time", Title: "Only Time", Artist: "Enya", Platform: "qq", URL: "https://y.qq.com/n/ryqq/songDetail/1", IsVIP: true}
	text, markup := candidateSongCard([]aichat.Candidate{item}, 0, true)
	if strings.Contains(text, "1/1") || strings.Contains(text, "歌曲:") || !strings.Contains(text, "VIP") || strings.Contains(text, "点下载才入库") || strings.Contains(text, "专辑:") || strings.Contains(text, "说明:") {
		t.Fatalf("single card = %s", text)
	}
	if got := buttonRowTexts(markup); len(got) != 1 || len(got[0]) != 2 || got[0][0] != "下载" || got[0][1] != "换一批" {
		t.Fatalf("single row = %#v", got)
	}
	owned := item
	owned.Owned = true
	_, ownedMarkup := candidateSongCard([]aichat.Candidate{owned}, 0, true)
	if got := buttonRowTexts(ownedMarkup); len(got) != 1 || len(got[0]) != 1 || got[0][0] != "换一批" {
		t.Fatalf("owned single row = %#v", got)
	}
}

func TestLatestCandidatesForBatchRejectsStaleButtons(t *testing.T) {
	items := []aichat.Candidate{
		{Token: "new-2", BatchID: "new"},
		{Token: "new-1", BatchID: "new"},
		{Token: "old-1", BatchID: "old"},
	}
	got, ok := latestCandidatesForBatch(items, "new")
	if !ok || len(got) != 2 || got[0].Token != "new-2" || got[1].Token != "new-1" {
		t.Fatalf("latest batch = %#v, ok=%v", got, ok)
	}
	if got, ok := latestCandidatesForBatch(items, "old"); ok || len(got) != 0 {
		t.Fatalf("stale batch was accepted: %#v", got)
	}
	if got, ok := latestCandidatesForBatch(items, "other-user-batch"); ok || len(got) != 0 {
		t.Fatalf("unknown batch was accepted: %#v", got)
	}
}

func TestCandidateMarkedOwnedOnlyAfterLibraryConfirmation(t *testing.T) {
	aiStore, err := aichat.OpenStore(filepath.Join(t.TempDir(), "ai.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer aiStore.Close()
	dedupeStore, err := musicdedupe.Open(filepath.Join(t.TempDir(), "dedupe.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer dedupeStore.Close()
	if err := aiStore.SaveCandidates(20, 10, []aichat.Candidate{{Token: "candidate-1", Name: "Test Song"}}); err != nil {
		t.Fatal(err)
	}

	app := &BotApp{aiStore: aiStore, musicDedupe: dedupeStore}
	ctx := &aiPlaylistInteractionTestContext{sender: &tb.User{ID: 20}, chat: &tb.Chat{ID: 10}}
	callbackCalled := false
	session := &dispatch.Session{
		Context:        ctx,
		User:           ctx.sender,
		Link:           "https://music.example/song",
		CandidateToken: "candidate-1",
		OnMusicDownloaded: func(songs []*music.SongInfo) {
			callbackCalled = len(songs) > 0
		},
	}
	app.attachDownloadRecorder(session, "test", musicdedupe.Track{Platform: "test"})

	session.OnMusicDownloaded(nil)
	candidate, err := aiStore.Candidate("candidate-1", 20, 10)
	if err != nil || candidate == nil || candidate.Owned {
		t.Fatalf("failed import must not mark candidate owned: candidate=%#v err=%v", candidate, err)
	}
	if callbackCalled {
		t.Fatal("original callback should not run for a failed empty import")
	}

	session.OnMusicDownloaded([]*music.SongInfo{{SongName: "Test Song", SongArtists: "Test Artist"}})
	candidate, err = aiStore.Candidate("candidate-1", 20, 10)
	if err != nil || candidate == nil || candidate.Owned {
		t.Fatal("download completion without library confirmation marked the candidate owned")
	}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Files: []web.FileEntry{{Name: "Test Song.flac"}}}
	session.OnMusicDownloaded([]*music.SongInfo{{SongName: "Test Song", SongArtists: "Test Artist"}})
	candidate, err = aiStore.Candidate("candidate-1", 20, 10)
	if err != nil || candidate == nil || !candidate.Owned {
		t.Fatalf("successful import should mark candidate owned: candidate=%#v err=%v", candidate, err)
	}
	if !callbackCalled {
		t.Fatal("original import callback was not preserved")
	}
}

func TestCandidateOwnershipUsesLibraryInsteadOfDownloadRegistry(t *testing.T) {
	store, err := musicdedupe.Open(filepath.Join(t.TempDir(), "dedupe.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const oldURL = "https://music.example/deleted"
	if err := store.RecordSuccessfulDownload(t.Context(), musicdedupe.Track{Title: "Deleted", Artist: "Artist", SourceURL: oldURL}); err != nil {
		t.Fatal(err)
	}
	app := &BotApp{musicDedupe: store}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Files: []web.FileEntry{{Name: "Imported.flac", Artist: "Artist"}}}
	if owned, err := app.ownedChecker(t.Context(), "Imported", "Artist", ""); err != nil || !owned {
		t.Fatalf("manually imported file was not owned: %v", err)
	}
	if owned, err := app.ownedChecker(t.Context(), "Deleted", "Artist", oldURL); err != nil || owned {
		t.Fatalf("download registry was mistaken for a library match: %v", err)
	}
	items := []aichat.Candidate{{Name: "Deleted", Artist: "Artist", Owned: true}, {Name: "Imported", Artist: "Artist"}}
	app.refreshAICandidateOwnership(1, 1, items)
	if items[0].Owned || !items[1].Owned {
		t.Fatal("cached badges did not follow the refreshed library")
	}
}

func TestCandidatePreviewUsesAlbumCover(t *testing.T) {
	cover := "https://y.gtimg.cn/music/photo_new/T002R500x500M000002ef2VB0Qfb30_2.jpg"
	item := aichat.Candidate{
		Platform: "qq", SongID: "001kG0Ys4JRmMa", CoverURL: cover,
		Title: "不用去猜", Artist: "Jony J / 李斯丹妮", Album: "时光音乐会第四季 第8期", Duration: 215,
		URL: "https://y.qq.com/n/ryqq/songDetail/001kG0Ys4JRmMa",
	}
	preview := candidatePreviewURL(item, "https://webapp.example.com")
	if !strings.Contains(preview, "/api/discovery/music-preview") || !strings.Contains(preview, "mid=001kG0Ys4JRmMa") || !strings.Contains(preview, "compact=1") || strings.Contains(preview, "y.qq.com") {
		t.Fatalf("preview = %s", preview)
	}
	item.SongID = ""
	if got := candidatePreviewURL(item, "https://webapp.example.com"); got != "" {
		t.Fatalf("missing song id must not preview the platform page: %s", got)
	}
}
