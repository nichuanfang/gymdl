package bot

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	tb "gopkg.in/telebot.v4"
)

func TestAIPlaylistTelegramTargetPages(t *testing.T) {
	api, calls := maintTestBot(t)
	app := maintTestApp(t, api)
	api.Handle(&aiPlaylistCallbackEndpoint, app.HandleAIPlaylistCallback)
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}
	session := pendingAIPlaylistSession{
		token: strings.Repeat("a", 32), userID: 7, chatID: 7, message: message,
		expiresAt: time.Now().Add(time.Minute),
	}
	for i := 0; i < 22; i++ {
		session.playlists = append(session.playlists, aiPlaylist{ID: strconv.Itoa(i), Name: "Playlist " + strconv.Itoa(i)})
	}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("register playlist session")
	}
	if _, err := api.Edit(message, formatAIPlaylistSession(session), aiPlaylistSessionMarkup(session)); err != nil {
		t.Fatal(err)
	}
	var keyboard tb.ReplyMarkup
	readCard := func() maintCall {
		t.Helper()
		call := maintWait(t, calls, "editMessageText", nil)
		if err := json.Unmarshal([]byte(call.markup), &keyboard); err != nil {
			t.Fatal(err)
		}
		return call
	}
	click := func(action string, args ...string) maintCall {
		t.Helper()
		data := "\fai_playlist|" + strings.Join(append([]string{action, session.token}, args...), "|")
		found := false
		for _, row := range keyboard.InlineKeyboard {
			for _, button := range row {
				found = found || button.Data == data
			}
		}
		if !found {
			t.Fatalf("current keyboard has no %s button", data)
		}
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
			ID: "callback", Sender: &tb.User{ID: 7}, Message: message, Data: data,
		}})
		return readCard()
	}
	assertPage := func(call maintCall, page int) {
		t.Helper()
		if !strings.Contains(call.text, "第 "+strconv.Itoa(page+1)+" / 3 页 · 共 22 张歌单") {
			t.Fatalf("page text = %q", call.text)
		}
		var got, want []string
		for _, row := range keyboard.InlineKeyboard {
			for _, button := range row {
				if strings.HasPrefix(button.Data, "\fai_playlist|select|") {
					got = append(got, strings.Split(button.Data, "|")[3])
				}
				if button.Text == "更多歌单" || button.Text == "返回常用歌单" {
					t.Fatal("playlist list still has a browsing layer")
				}
			}
		}
		for i := page * 8; i < min((page+1)*8, 22); i++ {
			want = append(want, strconv.Itoa(i))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("page %d playlists = %v, want %v", page, got, want)
		}
	}
	assertPage(readCard(), 0)
	click("select", "7")
	assertPage(click("change"), 0)
	assertPage(click("target_page", "1"), 1)
	click("select", "8")
	current, _ := app.getAIPlaylistSession(session.token)
	if current.target.ID != "8" {
		t.Fatalf("selected playlist = %q", current.target.ID)
	}
	assertPage(click("change"), 1)
	assertPage(click("target_page", "2"), 2)
	assertPage(click("target_page", "1"), 1)
	for _, data := range []string{"select|" + session.token + "|0", "target_page|" + session.token + "|3"} {
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
			ID: "stale", Sender: &tb.User{ID: 7}, Message: message, Data: "\fai_playlist|" + data,
		}})
		maintWait(t, calls, "answerCallbackQuery", nil)
		current, _ = app.getAIPlaylistSession(session.token)
		if current.target.ID != "" || current.targetPage != 1 {
			t.Fatal("invalid callback changed the current playlist page")
		}
	}
	click("cancel")
	if _, ok := app.getAIPlaylistSession(session.token); ok {
		t.Fatal("cancel retained the playlist session")
	}
	api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
		ID: "expired", Sender: &tb.User{ID: 7}, Message: message,
		Data: "\fai_playlist|target_page|" + session.token + "|0",
	}})
	maintWait(t, calls, "answerCallbackQuery", nil)
}

func TestAIPlaylistOperationRollsBackRejectedKeyboard(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7}}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", userID: 7, chatID: 7, message: message, managing: true,
		target: aiPlaylist{ID: "playlist", Name: "夜间"}, expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("register menu")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"operation", "token", string(playlistAppend)}, sender: &tb.User{ID: 7},
		callback: &tb.Callback{Message: message}, chat: message.Chat, editErr: errors.New("edit rejected"),
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	current, _ := app.getAIPlaylistSession("token")
	if !aiPlaylistOperationMenu(current) || current.awaitingInput {
		t.Fatal("rejected keyboard left an invisible operation active")
	}
	ctx.editErr = nil
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	current, _ = app.getAIPlaylistSession("token")
	if current.operation != playlistAppend || !current.awaitingInput {
		t.Fatal("could not retry the operation")
	}
}

func TestAIPlaylistTelegramOperationMenu(t *testing.T) {
	api, calls := maintTestBot(t)
	app := maintTestApp(t, api)
	api.Handle(&aiPlaylistCallbackEndpoint, app.HandleAIPlaylistCallback)
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}
	token := strings.Repeat("a", 32)
	playlists := make([]aiPlaylist, 9)
	for i := range playlists {
		playlists[i] = aiPlaylist{ID: strconv.Itoa(i), Name: "[AI]歌单 " + strconv.Itoa(i), Description: "安静的音乐", SongCount: 20}
	}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: token, userID: 7, chatID: 7, message: message, playlists: playlists,
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("register menu")
	}
	click := func(action string, args ...string) {
		data := append([]string{action, token}, args...)
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
			ID: "callback", Sender: &tb.User{ID: 7}, Message: message,
			Data: "\fai_playlist|" + strings.Join(data, "|"),
		}})
	}
	if got := aiPlaylistButtonLabels(aiPlaylistSessionMarkup(pendingAIPlaylistSession{token: token, playlists: playlists})); len(got) != 11 || got[0] != "歌单 0 · 20 首" || got[7] != "歌单 7 · 20 首" {
		t.Fatalf("AI playlist target menu = %v", got)
	}
	click("select", "6")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.markup, "歌单补充") })
	menu, _ := app.getAIPlaylistSession(token)
	if !aiPlaylistOperationMenu(menu) || menu.awaitingInput || menu.operation != "" {
		t.Fatalf("selection started an operation: %+v", menu)
	}
	markup := aiPlaylistSessionMarkup(menu)
	if got := aiPlaylistButtonLabels(markup); !slices.Equal(got, []string{"歌单补充", "重新生成", "歌单体检", "调整顺序", "删除歌单", "返回歌单列表"}) {
		t.Fatalf("common operation menu = %v", got)
	}
	assertTelegramButtons(t, markup)
	if _, ok := app.claimAIPlaylistSession(token, "stale request", nil); ok {
		t.Fatal("operation menu allowed generation before selecting an operation")
	}
	click("more")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.markup, "歌单体检") })
	advanced, _ := app.getAIPlaylistSession(token)
	if !advanced.advanced {
		t.Fatal("more operations did not open the advanced menu")
	}
	if got := aiPlaylistButtonLabels(aiPlaylistSessionMarkup(advanced)); !slices.Equal(got, []string{"歌单补充", "重新生成", "歌单体检", "调整顺序", "删除歌单", "返回歌单列表"}) {
		t.Fatalf("advanced operation menu = %v", got)
	}
	click("operation_menu")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.markup, "重新生成") })
	for _, action := range []string{"preset", "seed", "base"} {
		if action == "preset" {
			click(action, "focus")
		} else {
			click(action)
		}
		current, _ := app.getAIPlaylistSession(token)
		if !aiPlaylistOperationMenu(current) || current.processing || current.awaitingSeed {
			t.Fatalf("stale %s button changed the operation menu", action)
		}
	}
	for _, operation := range []playlistOperation{playlistAppend, playlistReorder, playlistReplace} {
		if operation == playlistReorder {
			click("more")
			maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.markup, "调整顺序") })
		}
		click("operation", string(operation))
		maintWait(t, calls, "editMessageText", nil)
		current, _ := app.getAIPlaylistSession(token)
		if current.operation != operation || !current.awaitingInput || current.target.ID != "6" {
			t.Fatalf("operation %s did not retain the target: %+v", operation, current)
		}
		markup := aiPlaylistSessionMarkup(current)
		assertTelegramButtons(t, markup)
		hasThemes := false
		for _, row := range markup.InlineKeyboard {
			for _, button := range row {
				hasThemes = hasThemes || button.Text == "主题模板"
			}
		}
		if hasThemes != (operation == playlistReplace) {
			t.Fatalf("operation %s: theme panel visible=%t", operation, hasThemes)
		}
		if _, ok := app.setAIPlaylistOperation(token, playlistReplace); ok {
			t.Fatal("duplicate operation selection replaced the active operation")
		}
		current.draft = &aiPlaylistDraft{Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "candidate"}}}}
		current.request, current.requestedCount = "old request", 12
		current.excludedIDs = []string{"excluded"}
		app.updateAIPlaylistSession(current)
		if !slices.Contains(aiPlaylistButtonLabels(aiPlaylistSessionMarkup(current)), "返回歌单菜单") {
			t.Fatal("preview cannot return to the selected playlist")
		}
		click("operations")
		maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.markup, "歌单补充") })
		current, _ = app.getAIPlaylistSession(token)
		if !aiPlaylistOperationMenu(current) || current.target.ID != "6" || current.targetPage != 0 ||
			current.request != "" || current.requestedCount != 0 || current.draft != nil || len(current.excludedIDs) != 0 || current.awaitingInput {
			t.Fatalf("returning to the menu leaked operation state: %+v", current)
		}
		click("operation", string(operation))
		maintWait(t, calls, "editMessageText", nil)
		current, _ = app.getAIPlaylistSession(token)
		if current.draft == nil || current.draft.Plan.Playlist[0].ID != "candidate" || current.request != "old request" || current.requestedCount != 12 || current.awaitingInput {
			t.Fatalf("reopening %s lost the saved preview", operation)
		}
		current.draft.Plan.Playlist[0].ID = "changed copy"
		stored, _ := app.getAIPlaylistSession(token)
		if stored.draft.Plan.Playlist[0].ID != "candidate" {
			t.Fatal("saved preview aliases the caller's copy")
		}
		click("operations")
		maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.markup, "歌单补充") })
	}
	click("change")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.text, "第 1 / 2 页") })
	current, _ := app.getAIPlaylistSession(token)
	if current.managing || current.target.ID != "" || current.targetPage != 0 {
		t.Fatalf("returning to the list lost the page: %+v", current)
	}
	click("cancel")
	maintWait(t, calls, "editMessageText", nil)
	if _, ok := app.getAIPlaylistSession(token); ok {
		t.Fatal("cancel retained the session")
	}
}

func TestAIPlaylistThemePresetMenuStaysWithinSixButtons(t *testing.T) {
	for _, page := range []int{0, 1, 2} {
		session := pendingAIPlaylistSession{
			token: "themes", creating: true, newPlaylistName: "夜间散步", themeMenu: true, themePage: page,
		}
		markup := aiPlaylistSessionMarkup(session)
		labels := aiPlaylistButtonLabels(markup)
		if len(labels) > 6 {
			t.Fatalf("theme page %d has %d buttons: %v", page, len(labels), labels)
		}
		if !slices.Contains(labels, "返回") || !slices.Contains(labels, "更多主题") && !slices.Contains(labels, "回到主题 1") {
			t.Fatalf("theme page %d has no navigation: %v", page, labels)
		}
	}
	for _, more := range []bool{false, true} {
		session := pendingAIPlaylistSession{
			token: "reorder", managing: true, awaitingInput: true, operation: playlistReorder,
			target: aiPlaylist{ID: "playlist", Name: "[AI]夜间"}, moreOrder: more,
		}
		if labels := aiPlaylistButtonLabels(aiPlaylistSessionMarkup(session)); len(labels) > 6 || !slices.Contains(labels, "返回歌单菜单") || !slices.Contains(labels, aiPlaylistOrderPresets[0].Label) || !slices.Contains(labels, aiPlaylistOrderPresets[2].Label) {
			t.Fatalf("reorder controls more=%t: %v", more, labels)
		}
	}
}

func TestAIPlaylistSongButtonsOpenMatchingLibrarySongs(t *testing.T) {
	session := pendingAIPlaylistSession{
		token: strings.Repeat("a", 32), managing: true, previewDetails: true, previewPage: 0,
		previewBaseURL: "https://webapp.example.com", target: aiPlaylist{ID: "playlist", Name: "夜间"},
		draft: &aiPlaylistDraft{
			Candidates: []aiPlaylistCandidate{{ID: "song-a", Title: "A", Artist: "Artist"}, {ID: "song-b", Title: "B", Artist: "Artist"}},
			Plan:       aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "song-b"}, {ID: "song-a"}}},
		},
	}
	markup := aiPlaylistSessionMarkup(session)
	assertTelegramButtons(t, markup)
	var ids []string
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if button.URL == "" {
				continue
			}
			link, err := url.Parse(button.URL)
			if err != nil || button.Data != "" || link.Query().Get("platform") != "library" || link.Path != "/api/discovery/music-preview" {
				t.Fatalf("invalid playback button: %+v", button)
			}
			ids = append(ids, link.Query().Get("id"))
		}
	}
	if !slices.Equal(ids, []string{"song-b"}) {
		t.Fatalf("preview links do not match the displayed order: %v", ids)
	}
	session.previewPage = 1
	session.previewDetails = true
	markup = aiPlaylistSessionMarkup(session)
	ids = nil
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if button.URL != "" {
				link, _ := url.Parse(button.URL)
				ids = append(ids, link.Query().Get("id"))
			}
		}
	}
	if !slices.Equal(ids, []string{"song-a"}) {
		t.Fatalf("second preview link does not match the next track: %v", ids)
	}
	session.previewBaseURL = ""
	session.previewPage = 0
	for _, row := range aiPlaylistSessionMarkup(session).InlineKeyboard {
		for _, button := range row {
			if button.URL != "" {
				t.Fatal("missing web address produced an unusable playback button")
			}
		}
	}
}

func TestAIPlaylistTelegramSortAndContinueAfterCompletion(t *testing.T) {
	t.Chdir(t.TempDir())
	f, service, _ := managementFixture(t, []string{"b", "a", "a"})
	api, calls := maintTestBot(t)
	app := maintTestApp(t, api)
	aiCfg := *service.aiConfig
	aiCfg.Enable = true
	app.cfg.AI = &aiCfg
	app.cfg.AIPlaylist = &config.AIPlaylistConfig{
		PineconeAPIKey: "test", PineconeHost: service.pineconeHost, PineconeNamespace: "test",
		EmbeddingModel: "test", PlaylistSize: 2, CandidateCount: 5,
	}
	app.cfg.PlaylistOrganizer = service.organizer.config
	api.Handle(&aiPlaylistCallbackEndpoint, app.HandleAIPlaylistCallback)
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}
	token := strings.Repeat("c", 32)
	target := aiPlaylist{ID: "playlist", Name: "夜间", SongCount: 3}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: token, userID: 7, chatID: 7, message: message, playlists: []aiPlaylist{target},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("register menu")
	}
	click := func(action string, args ...string) {
		data := append([]string{action, token}, args...)
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
			ID: "callback", Sender: &tb.User{ID: 7}, Message: message,
			Data: "\fai_playlist|" + strings.Join(data, "|"),
		}})
	}
	click("select", "0")
	maintWait(t, calls, "editMessageText", nil)
	click("operation", "reorder")
	maintWait(t, calls, "editMessageText", nil)
	current, _ := app.getAIPlaylistSession(token)
	if !slices.Contains(aiPlaylistButtonLabels(aiPlaylistSessionMarkup(current)), "按艺人排序") {
		t.Fatal("sort presets are missing")
	}
	click("order", "artist")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.text, "排序预览") })
	current, _ = app.getAIPlaylistSession(token)
	if current.request != "按艺人排序" || current.draft == nil {
		t.Fatal("sort preset did not build the expected preview")
	}
	click("confirm")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool {
		return strings.Contains(call.markup, "继续管理此歌单")
	})
	current, _ = app.getAIPlaylistSession(token)
	if current.completionText == "" || current.pendingWrite || current.processing || current.target.SongCount != 3 {
		t.Fatalf("completion did not retain a usable card: %+v", current)
	}
	assertTelegramButtons(t, aiPlaylistSessionMarkup(current))
	f.mu.Lock()
	if !slices.Equal(f.tracks, []string{"a", "a", "b"}) {
		t.Fatalf("sort result = %v", f.tracks)
	}
	posts, deletes := f.posts, f.deletes
	f.mu.Unlock()
	click("confirm")
	maintWait(t, calls, "answerCallbackQuery", nil)
	f.mu.Lock()
	if f.posts != posts || f.deletes != deletes {
		t.Fatal("old confirmation wrote the completed playlist again")
	}
	f.mu.Unlock()
	click("operations")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.markup, "重新生成") })
	current, _ = app.getAIPlaylistSession(token)
	if !aiPlaylistOperationMenu(current) || current.target.ID != target.ID || current.completionText != "" || len(current.savedPreviews) != 0 {
		t.Fatal("continue management did not reset completed operation state")
	}
	click("change")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool {
		return strings.Contains(call.markup, "夜间 · 3 首") && !strings.Contains(call.markup, "更多歌单")
	})
}

func TestAIPlaylistTelegramReviewUsesSelectedLivePlaylist(t *testing.T) {
	t.Chdir(t.TempDir())
	f, service, _ := managementFixture(t, []string{"a", "b"})
	api, calls := maintTestBot(t)
	app := maintTestApp(t, api)
	aiCfg := *service.aiConfig
	aiCfg.Enable = true
	app.cfg.AI = &aiCfg
	app.cfg.AIPlaylist = &config.AIPlaylistConfig{
		PineconeAPIKey: "test", PineconeHost: service.pineconeHost, PineconeNamespace: "test",
		EmbeddingModel: "test", PlaylistSize: 2, CandidateCount: 5,
	}
	app.cfg.PlaylistOrganizer = service.organizer.config
	api.Handle(&aiPlaylistCallbackEndpoint, app.HandleAIPlaylistCallback)
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}
	token := strings.Repeat("b", 32)
	target := aiPlaylist{ID: "playlist", Name: "夜间", Description: "安静的音乐", SongCount: 2}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: token, userID: 7, chatID: 7, message: message, playlists: []aiPlaylist{target},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("register menu")
	}
	if _, ok := app.selectAIPlaylistTarget(token, target); !ok {
		t.Fatal("select target")
	}
	click := func(action string, revision ...string) {
		data := append([]string{action, token}, revision...)
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
			ID: "callback", Sender: &tb.User{ID: 7}, Message: message,
			Data: "\fai_playlist|" + strings.Join(data, "|"),
		}})
	}
	click("r_open")
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.text, "歌单体检 · 夜间") })
	current, _ := app.getAIPlaylistSession(token)
	if current.review == nil || !current.review.live || current.review.target.ID != target.ID ||
		current.review.stage != playlistReviewTheme || len(current.review.snapshot.Tracks) != 2 {
		t.Fatalf("review did not load the selected live playlist: %+v", current.review)
	}
	_, markup := formatPlaylistReview(current)
	assertTelegramButtons(t, markup)
	if slices.Contains(aiPlaylistButtonLabels(markup), "‹ 歌单列表") {
		t.Fatal("review still opens a second playlist selector")
	}
	revision := strconv.FormatUint(current.reviewRevision, 36)
	click("r_home", revision)
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.markup, "重新生成") })
	current, _ = app.getAIPlaylistSession(token)
	if !aiPlaylistOperationMenu(current) || current.target.ID != target.ID || current.review != nil {
		t.Fatalf("review return lost the selected playlist: %+v", current)
	}
	click("r_scan", revision)
	current, _ = app.getAIPlaylistSession(token)
	if !aiPlaylistOperationMenu(current) || current.processing {
		t.Fatal("stale review button started another review")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.posts != 0 || f.deletes != 0 || f.creates != 0 || !slices.Equal(f.tracks, []string{"a", "b"}) {
		t.Fatal("review navigation modified the playlist")
	}
}

func TestAIPlaylistThemePresetsWorkWhileCreatingPlaylist(t *testing.T) {
	session := pendingAIPlaylistSession{
		managing: true, creating: true, operation: playlistCreate, newPlaylistName: "雨夜散步",
	}
	if !aiPlaylistAcceptsTheme(session) {
		t.Fatal("theme presets must stay usable after naming a new playlist")
	}
	session.operation = playlistAppend
	if aiPlaylistAcceptsTheme(session) {
		t.Fatal("appending to a playlist must not offer theme presets")
	}
	session.operation = playlistReplace
	if !aiPlaylistAcceptsTheme(session) {
		t.Fatal("smart generation must offer theme presets")
	}
	if !aiPlaylistAcceptsTheme(pendingAIPlaylistSession{operation: playlistSuggest}) {
		t.Fatal("sessions outside the playlist menu keep the theme card")
	}
}

func TestAIPlaylistReorderPreviewShowsYears(t *testing.T) {
	snapshot := playlistManagementSnapshot{
		Meta: navidromeAPIPlaylist{ID: "playlist", Name: "夜间"},
		Tracks: playlistReviewSnapshot{Tracks: []playlistReviewTrack{
			{ID: "a", Title: "甲", Artist: "A", Year: 1999},
			{ID: "b", Title: "乙", Artist: "B", Year: 2005},
		}},
	}
	session := pendingAIPlaylistSession{
		token: "token", userID: 7, chatID: 7, managing: true, operation: playlistReorder,
		message: &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7}},
		target:  aiPlaylist{ID: "playlist", Name: "夜间", SongCount: 2},
		draft: &aiPlaylistDraft{
			Management:      &snapshot,
			Candidates:      []aiPlaylistCandidate{{ID: "a", Title: "甲", Artist: "A"}, {ID: "b", Title: "乙", Artist: "B"}},
			Plan:            aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "a"}, {ID: "b"}}},
			ExistingSongIDs: []string{"a", "b"},
		},
	}
	text := formatAIPlaylistSession(session)
	if !strings.Contains(text, "1. 甲 · A · 1999") || !strings.Contains(text, "2. 乙 · B · 2005") {
		t.Fatalf("reorder preview lost years: %q", text)
	}
	session.previewDetails = true
	details := formatAIPlaylistSession(session)
	if !strings.Contains(details, "A · 1999") || strings.Contains(details, "B · 2005") {
		t.Fatalf("reorder details lost years: %q", details)
	}
	session.previewPage = 1
	details = formatAIPlaylistSession(session)
	if !strings.Contains(details, "B · 2005") {
		t.Fatalf("second reorder detail page lost its year: %q", details)
	}
}

func TestAIPlaylistCompletionOffersOrderUndo(t *testing.T) {
	completed := pendingAIPlaylistSession{token: "token", completionText: "done"}
	if labels := aiPlaylistButtonLabels(aiPlaylistCompletionMarkup(completed)); slices.Contains(labels, "↩ 撤销本次排序") {
		t.Fatalf("undo offered without a recorded order: %v", labels)
	}
	completed.orderUndo = &aiPlaylistOrderUndo{PlaylistID: "playlist", PreviousIDs: []string{"b", "a"}, AppliedIDs: []string{"a", "b"}}
	if labels := aiPlaylistButtonLabels(aiPlaylistCompletionMarkup(completed)); !slices.Contains(labels, "↩ 撤销本次排序") {
		t.Fatalf("undo missing after a reorder: %v", labels)
	}
}

func TestAIPlaylistOrderUndoClaimRequiresCompletedReorder(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7}}
	completed := pendingAIPlaylistSession{
		token: "token", userID: 7, chatID: 7, message: message, managing: true,
		completionText: "done", orderUndo: &aiPlaylistOrderUndo{PlaylistID: "playlist"},
		expiresAt: time.Now().Add(time.Minute),
	}
	if !app.registerAIPlaylistSession(completed) {
		t.Fatal("register completed session")
	}
	claimed, ok := app.claimAIPlaylistRowUndo("token")
	if !ok || !claimed.processing || claimed.orderUndo == nil {
		t.Fatalf("completed reorder cannot be undone: %+v ok=%t", claimed, ok)
	}
	if _, ok := app.claimAIPlaylistRowUndo("token"); ok {
		t.Fatal("undo was claimed twice")
	}
	app.releaseAIPlaylistRowUndo("token", "")
	if current, _ := app.getAIPlaylistSession("token"); current.processing {
		t.Fatal("released undo stayed processing")
	}
}
