package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
	tb "gopkg.in/telebot.v4"
)

func TestSyncedCatalogIsTheOnlyPlaylistList(t *testing.T) {
	store, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	before, synced, err := loadTidyPlaylists(ctx, store)
	if err != nil || synced || len(before) != 0 {
		t.Fatalf("before sync = %#v synced=%v err=%v", before, synced, err)
	}
	if _, err = store.Apply(ctx, []playlistcatalog.Remote{{ID: "zh", Name: "中文"}}, []config.PlaylistInfo{{Name: "中文", Desc: "中文歌曲"}}, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	after, synced, err := loadTidyPlaylists(ctx, store)
	if err != nil || !synced || len(after) != 1 || after[0].Name != "中文" || after[0].Desc != "中文歌曲" {
		t.Fatalf("after sync = %#v synced=%v err=%v", after, synced, err)
	}
}

func TestPlaylistDescButtonsFitTelegram(t *testing.T) {
	session := pendingPlaylistDesc{
		token:  strings.Repeat("a", 32),
		synced: true,
		playlists: []playlistcatalog.Playlist{
			{ID: "zh", Name: "中文", Desc: ""},
			{ID: "en", Name: "英文", Desc: "英文歌曲"},
		},
	}
	text, markup := formatPlaylistDesc(session, "")
	if !strings.Contains(text, "🎵 <b>歌单描述</b>\n──────────────────\n") || !strings.Contains(text, "未填写描述：1 张") || strings.Contains(text, "点下面的名称") || strings.Contains(text, "未写") {
		t.Fatalf("list copy = %q", text)
	}
	if !buttonTexts(markup)["中文"] || !buttonTexts(markup)["英文"] || !buttonTexts(markup)["↻ 同步歌单"] || buttonTexts(markup)["下一页 ▶"] || !buttonTexts(markup)["完成编辑"] {
		t.Fatalf("labels = %#v", buttonTexts(markup))
	}
	if buttonTexts(markup)["中文 · 未写"] || buttonTexts(markup)["同步歌单"] || buttonTexts(markup)["取消"] {
		t.Fatalf("plain action labels still look like playlists: %#v", buttonTexts(markup))
	}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			raw, err := json.Marshal(button)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Text string `json:"text"`
				Data string `json:"callback_data"`
			}
			if err = json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if len(wire.Data) > 64 || len([]rune(wire.Text)) == 0 || len([]rune(wire.Text)) > 64 {
				t.Fatalf("button does not fit Telegram: %s", raw)
			}
		}
	}
}

func TestPlaylistDescActionsStayOffThePlaylistRows(t *testing.T) {
	playlists := make([]playlistcatalog.Playlist, 17)
	for i := range playlists {
		playlists[i] = playlistcatalog.Playlist{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("歌%02d", i)}
	}
	session := pendingPlaylistDesc{
		token:     strings.Repeat("b", 32),
		synced:    true,
		page:      0,
		playlists: playlists,
	}
	text, markup := formatPlaylistDesc(session, "")
	if !strings.Contains(text, "未填写描述：17 张") || strings.Contains(text, "点下面的名称") || strings.Contains(text, "未写") {
		t.Fatalf("list copy = %q", text)
	}
	texts := buttonTexts(markup)
	for _, label := range []string{"下一页 ▶", "完成编辑", "歌00", "歌07"} {
		if !texts[label] {
			t.Fatalf("missing %s in %#v", label, texts)
		}
	}
	if !texts["↻ 同步歌单"] {
		t.Fatalf("missing sync action in %#v", texts)
	}
	if texts["歌08 · 未写"] {
		t.Fatalf("empty description is still stuck on the name: %#v", texts)
	}
	for _, plain := range []string{"上一页", "下一页", "同步歌单", "取消"} {
		if texts[plain] {
			t.Fatalf("plain action label still looks like a playlist: %s", plain)
		}
	}
	var sawNames, sawPaging, sawActions bool
	for _, row := range markup.InlineKeyboard {
		var kinds []string
		for _, button := range row {
			raw, err := json.Marshal(button)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Text string `json:"text"`
				Data string `json:"callback_data"`
			}
			if err = json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			switch {
			case strings.HasPrefix(wire.Data, "open|"):
				kinds = append(kinds, "open")
				if playlistDescDisplayWidth(wire.Text) > playlistDescButtonWidth {
					t.Fatalf("name is wider than one row: %s", wire.Text)
				}
			case strings.HasPrefix(wire.Data, "page|"):
				kinds = append(kinds, "page")
			case strings.HasPrefix(wire.Data, "sync|"):
				kinds = append(kinds, "sync")
			case strings.HasPrefix(wire.Data, "cancel|"):
				kinds = append(kinds, "cancel")
			}
			if len(wire.Data) > 64 {
				t.Fatalf("callback too long: %s", raw)
			}
		}
		joined := strings.Join(kinds, ",")
		switch joined {
		case "open":
			if len(row) != 1 {
				t.Fatalf("playlist name should occupy the whole row: %s", joined)
			}
			sawNames = true
		case "page":
			sawPaging = true
		case "sync,cancel":
			sawActions = true
		default:
			t.Fatalf("unexpected row: %s", joined)
		}
	}
	if !sawNames || !sawPaging || !sawActions {
		t.Fatal("names, paging, and actions should be separate rows")
	}
}

func TestPlaylistDescShowsEightPlaylistsPerPage(t *testing.T) {
	playlists := make([]playlistcatalog.Playlist, 17)
	for i := range playlists {
		playlists[i] = playlistcatalog.Playlist{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("歌%02d", i)}
	}
	firstText, first := formatPlaylistDesc(pendingPlaylistDesc{
		token: strings.Repeat("e", 32), synced: true, playlists: playlists,
	}, "")
	if !strings.Contains(firstText, "第 1 / 3 页 · 共 17 张") {
		t.Fatalf("first page text = %q", firstText)
	}
	var firstIDs []string
	for _, row := range first.InlineKeyboard {
		for _, button := range row {
			if strings.HasPrefix(button.Data, "open|") {
				firstIDs = append(firstIDs, strings.Split(button.Data, "|")[2])
			}
		}
	}
	if !slices.Equal(firstIDs, []string{"0", "1", "2", "3", "4", "5", "6", "7"}) {
		t.Fatalf("first page playlists = %v", firstIDs)
	}
	secondText, second := formatPlaylistDesc(pendingPlaylistDesc{
		token: strings.Repeat("e", 32), synced: true, page: 1, playlists: playlists,
	}, "")
	if !strings.Contains(secondText, "第 2 / 3 页 · 共 17 张") {
		t.Fatalf("second page text = %q", secondText)
	}
	if got := playlistDescRowTexts(t, second.InlineKeyboard[0]); !slices.Equal(got, []string{"歌08"}) {
		t.Fatalf("second page starts with %v", got)
	}
}

func TestPlaylistDescTelegramPagesAndReturn(t *testing.T) {
	api, calls := maintTestBot(t)
	app := maintTestApp(t, api)
	store, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var remote []playlistcatalog.Remote
	for i := 0; i < 22; i++ {
		remote = append(remote, playlistcatalog.Remote{ID: fmt.Sprintf("id-%02d", i), Name: fmt.Sprintf("歌%02d", i)})
	}
	if _, err := store.Apply(t.Context(), remote, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	app.playlistCatalog = store
	api.Handle(&playlistDescEndpoint, app.HandlePlaylistDescCallback)
	if err := app.PlaylistDescCommand(maintContext(api, 7)); err != nil {
		t.Fatal(err)
	}
	session, ok := app.livePlaylistDesc(7, 7)
	if !ok {
		t.Fatal("missing fresh description session")
	}
	call := maintWait(t, calls, "sendMessage", nil)
	var keyboard tb.ReplyMarkup
	readMarkup := func() {
		t.Helper()
		if err := json.Unmarshal([]byte(call.markup), &keyboard); err != nil {
			t.Fatal(err)
		}
	}
	readMarkup()
	click := func(label string) {
		t.Helper()
		for _, row := range keyboard.InlineKeyboard {
			for _, button := range row {
				if button.Text == label {
					api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
						ID: "description", Sender: &tb.User{ID: 7}, Message: session.message, Data: button.Data,
					}})
					call = maintWait(t, calls, "editMessageText", nil)
					readMarkup()
					return
				}
			}
		}
		t.Fatalf("missing button %q", label)
	}
	assertPage := func(page int) {
		t.Helper()
		if !strings.Contains(call.text, fmt.Sprintf("第 %d / 3 页 · 共 22 张", page+1)) {
			t.Fatalf("description page text = %q", call.text)
		}
		var got, want []string
		for _, row := range keyboard.InlineKeyboard {
			for _, button := range row {
				if strings.HasPrefix(button.Data, "\fpldesc|open|") {
					got = append(got, button.Text)
				}
			}
		}
		for i := page * 8; i < min((page+1)*8, 22); i++ {
			want = append(want, fmt.Sprintf("歌%02d", i))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("description page %d = %v, want %v", page, got, want)
		}
	}
	assertPage(0)
	click("下一页 ▶")
	assertPage(1)
	click("歌08")
	click("↩ 返回列表")
	assertPage(1)
	click("下一页 ▶")
	assertPage(2)
	click("◀ 上一页")
	assertPage(1)
}

func TestPlaylistDescFirstPageSharesTheSinglePagerWithActions(t *testing.T) {
	playlists := make([]playlistcatalog.Playlist, 17)
	for i := range playlists {
		playlists[i] = playlistcatalog.Playlist{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("歌%02d", i), Desc: "已写"}
	}
	playlists[0].Desc = ""
	text, markup := formatPlaylistDesc(pendingPlaylistDesc{
		token:     strings.Repeat("c", 32),
		synced:    true,
		playlists: playlists,
	}, "")
	if !strings.Contains(text, "未填写描述：1 张") || strings.Contains(text, "点下面的名称") || strings.Contains(text, "未写") {
		t.Fatalf("list copy = %q", text)
	}
	var sawToolbar bool
	for _, row := range markup.InlineKeyboard {
		kinds := playlistDescRowKinds(t, row)
		joined := strings.Join(kinds, ",")
		switch joined {
		case "open":
		case "page":
		case "sync,cancel":
			sawToolbar = true
			labels := playlistDescRowTexts(t, row)
			if labels[0] != "↻ 同步歌单" || labels[1] != "完成编辑" {
				t.Fatalf("toolbar = %#v", labels)
			}
			for _, label := range labels {
				if playlistDescDisplayWidth(label) > 12 {
					t.Fatalf("toolbar label will be ellipsized: %s", label)
				}
			}
		default:
			t.Fatalf("unexpected row: %s", joined)
		}
	}
	if !sawToolbar {
		t.Fatal("the only page button should share a row with sync and cancel")
	}
}

func playlistDescRowKinds(t *testing.T, row []tb.InlineButton) []string {
	t.Helper()
	var kinds []string
	for _, button := range row {
		raw, err := json.Marshal(button)
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Data string `json:"callback_data"`
		}
		if err = json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		switch {
		case strings.HasPrefix(wire.Data, "open|"):
			kinds = append(kinds, "open")
		case strings.HasPrefix(wire.Data, "page|"):
			kinds = append(kinds, "page")
		case strings.HasPrefix(wire.Data, "sync|"):
			kinds = append(kinds, "sync")
		case strings.HasPrefix(wire.Data, "cancel|"):
			kinds = append(kinds, "cancel")
		default:
			t.Fatalf("unknown button: %s", raw)
		}
	}
	return kinds
}

func playlistDescRowTexts(t *testing.T, row []tb.InlineButton) []string {
	t.Helper()
	labels := make([]string, 0, len(row))
	for _, button := range row {
		raw, err := json.Marshal(button)
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Text string `json:"text"`
		}
		if err = json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		labels = append(labels, wire.Text)
	}
	return labels
}

func TestPlaylistDescButtonKeepsTheStartOfTheName(t *testing.T) {
	label := playlistDescButtonLabel(playlistcatalog.Playlist{Name: strings.Repeat("歌", 30), Desc: ""})
	if strings.Contains(label, "未写") || !strings.HasPrefix(label, "歌") || !strings.HasSuffix(label, "…") {
		t.Fatalf("label = %q", label)
	}
	if playlistDescDisplayWidth(label) > playlistDescButtonWidth {
		t.Fatalf("width %d label %q", playlistDescDisplayWidth(label), label)
	}
	if got := playlistDescButtonLabel(playlistcatalog.Playlist{Name: "周杰伦 remix"}); got != "周杰伦 remix" {
		t.Fatalf("short name changed: %q", got)
	}
}

type playlistDescTextContext struct {
	tb.Context
	text   string
	sender *tb.User
	chat   *tb.Chat
	sent   []string
}

func (c *playlistDescTextContext) Text() string     { return c.text }
func (c *playlistDescTextContext) Sender() *tb.User { return c.sender }
func (c *playlistDescTextContext) Chat() *tb.Chat   { return c.chat }
func (c *playlistDescTextContext) Bot() tb.API      { return nil }
func (c *playlistDescTextContext) Send(v interface{}, _ ...interface{}) error {
	if text, ok := v.(string); ok {
		c.sent = append(c.sent, text)
	}
	return nil
}

func TestPlaylistDescEditLetsADownloadLinkThrough(t *testing.T) {
	store, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app := &BotApp{playlistCatalog: store}
	app.savePlaylistDesc(pendingPlaylistDesc{
		token:     "desc-token",
		userID:    7,
		chatID:    7,
		editingID: "zh",
		expiresAt: time.Now().Add(time.Minute),
		playlists: []playlistcatalog.Playlist{{ID: "zh", Name: "中文", Desc: "原来的描述"}},
	})
	ctx := &playlistDescTextContext{
		text:   "https://y.qq.com/n/ryqq/songDetail/0039MnYb0qxYhV",
		sender: &tb.User{ID: 7},
		chat:   &tb.Chat{ID: 7, Type: tb.ChatPrivate},
	}
	handled, err := app.handlePlaylistDescText(ctx, true)
	if err != nil || handled {
		t.Fatalf("link handled=%v err=%v, want the download path", handled, err)
	}
	if len(ctx.sent) != 1 || !strings.Contains(ctx.sent[0], "这条链接会继续按下载处理") {
		t.Fatalf("edit-mode exit notice = %#v", ctx.sent)
	}
	if _, waiting := app.playlistDescAwaiting(7, 7); waiting {
		t.Fatal("edit mode still captures the next message")
	}
	if reason := app.maintenanceConflict(7, "ai"); !strings.Contains(reason, "歌单描述") {
		t.Fatalf("open description card should block another command, got %q", reason)
	}
	if reason := app.maintenanceConflict(7, "desc"); reason != "" {
		t.Fatalf("refreshing descriptions should not block itself, got %q", reason)
	}
}

type playlistDescCallbackTestContext struct {
	tb.Context
	mu      sync.Mutex
	args    []string
	sender  *tb.User
	chat    *tb.Chat
	message *tb.Message
	edits   []string
	alerts  []string
}

func (c *playlistDescCallbackTestContext) Args() []string       { return c.args }
func (c *playlistDescCallbackTestContext) Sender() *tb.User     { return c.sender }
func (c *playlistDescCallbackTestContext) Chat() *tb.Chat       { return c.chat }
func (c *playlistDescCallbackTestContext) Message() *tb.Message { return c.message }
func (c *playlistDescCallbackTestContext) Respond(resp ...*tb.CallbackResponse) error {
	if len(resp) > 0 && resp[0] != nil {
		c.alerts = append(c.alerts, resp[0].Text)
	}
	return nil
}
func (c *playlistDescCallbackTestContext) Edit(v interface{}, _ ...interface{}) error {
	c.mu.Lock()
	c.edits = append(c.edits, fmt.Sprint(v))
	c.mu.Unlock()
	return nil
}

func TestPlaylistDescClearNeedsConfirmationAndCanBeUndone(t *testing.T) {
	store, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if _, err = store.Apply(ctx, []playlistcatalog.Remote{{ID: "zh", Name: "中文"}}, []config.PlaylistInfo{{Name: "中文", Desc: "原来的描述"}}, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	app := &BotApp{playlistCatalog: store, cfg: descriptionTestConfig(t, "zh", "中文", "")}
	msg := &tb.Message{ID: 9, Chat: &tb.Chat{ID: 7}}
	session := pendingPlaylistDesc{token: "0123456789abcdef0123456789abcdef", userID: 7, chatID: 7, message: msg, synced: true, editingID: "zh", playlists: []playlistcatalog.Playlist{{ID: "zh", Name: "中文", Desc: "原来的描述"}}, expiresAt: time.Now().Add(time.Minute)}
	app.savePlaylistDesc(session)
	testCtx := &playlistDescCallbackTestContext{args: []string{"clear", session.token}, sender: &tb.User{ID: 7}, chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}, message: msg}
	if err = app.HandlePlaylistDescCallback(testCtx); err != nil {
		t.Fatal(err)
	}
	if desc, err := store.Description(ctx, "zh"); err != nil || desc != "原来的描述" {
		t.Fatalf("first click erased description=%q err=%v", desc, err)
	}
	if len(testCtx.edits) != 1 || !strings.Contains(testCtx.edits[0], "清空歌单描述？") {
		t.Fatalf("confirmation = %#v", testCtx.edits)
	}
	opened, _ := app.getPlaylistDesc(session.token, 7, 7)
	testCtx.args = []string{"c_yes", session.token, opened.clear.token}
	if err = app.HandlePlaylistDescCallback(testCtx); err != nil {
		t.Fatal(err)
	}
	if desc, err := store.Description(ctx, "zh"); err != nil || desc != "" {
		t.Fatalf("confirmed clear desc=%q err=%v", desc, err)
	}
	saved, ok := app.getPlaylistDesc(session.token, 7, 7)
	if !ok || saved.lastClear == nil || saved.lastClear.desc != "原来的描述" {
		t.Fatalf("undo state lost: %#v", saved.lastClear)
	}
	testCtx.args = []string{"c_undo", session.token, saved.lastClear.token}
	if err = app.HandlePlaylistDescCallback(testCtx); err != nil {
		t.Fatal(err)
	}
	if desc, err := store.Description(ctx, "zh"); err != nil || desc != "原来的描述" {
		t.Fatalf("undo desc=%q err=%v", desc, err)
	}
}

func TestPlaylistDescRejectsStaleClearAndUndo(t *testing.T) {
	ctx := t.Context()
	store, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows := []playlistcatalog.Remote{{ID: "a", Name: "A", Comment: "原描述 A"}, {ID: "b", Name: "B", Comment: "原描述 B"}}
	if _, err := store.Apply(ctx, rows, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	playlists, err := store.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	app := &BotApp{playlistCatalog: store, cfg: descriptionTestConfig(t, "b", "B", "原描述 B")}
	chat := &tb.Chat{ID: 7, Type: tb.ChatPrivate}
	msg := &tb.Message{ID: 9, Chat: chat}
	session := pendingPlaylistDesc{token: strings.Repeat("a", 32), userID: 7, chatID: 7, message: msg,
		synced: true, editingID: "a", playlists: playlists, expiresAt: time.Now().Add(time.Minute)}
	app.savePlaylistDesc(session)
	callback := &playlistDescCallbackTestContext{sender: &tb.User{ID: 7}, chat: chat, message: msg}
	click := func(action string, args ...string) {
		t.Helper()
		callback.args = append([]string{action, session.token}, args...)
		if err := app.HandlePlaylistDescCallback(callback); err != nil {
			t.Fatal(err)
		}
	}
	current := func() pendingPlaylistDesc {
		t.Helper()
		saved, ok := app.getPlaylistDesc(session.token, 7, 7)
		if !ok {
			t.Fatal("missing session")
		}
		return saved
	}
	click("clear")
	first := current().clear.token
	click("open", "1")
	click("c_yes", first)
	click("clear")
	second := current().clear.token
	click("c_yes", first)
	if desc, err := store.Description(ctx, "b"); err != nil || desc != "原描述 B" {
		t.Fatalf("stale button changed B: %q, %v", desc, err)
	}
	click("c_yes", second)
	undo := current().lastClear.token
	if err := store.SetDesc(ctx, "b", "新描述"); err != nil {
		t.Fatal(err)
	}
	click("c_undo", undo)
	if desc, err := store.Description(ctx, "b"); err != nil || desc != "新描述" {
		t.Fatalf("stale undo changed B: %q, %v", desc, err)
	}
}

func TestPlaylistDescRejectsCallbacksFromRetiredCard(t *testing.T) {
	app := &BotApp{}
	chat := &tb.Chat{ID: 7, Type: tb.ChatPrivate}
	session := pendingPlaylistDesc{
		token: "retired-card", userID: 7, chatID: 7,
		message: &tb.Message{ID: 10, Chat: chat}, expiresAt: time.Now().Add(time.Minute),
	}
	app.savePlaylistDesc(session)
	callback := &playlistDescCallbackTestContext{
		args: []string{"cancel", session.token}, sender: &tb.User{ID: 7}, chat: chat,
		message: &tb.Message{ID: 9, Chat: chat},
	}
	if err := app.HandlePlaylistDescCallback(callback); err != nil {
		t.Fatal(err)
	}
	if _, ok := app.getPlaylistDesc(session.token, 7, 7); !ok {
		t.Fatal("retired card canceled the current session")
	}
	if len(callback.alerts) != 1 || !strings.Contains(callback.alerts[0], "最新卡片") {
		t.Fatalf("stale callback response = %#v", callback.alerts)
	}
}

func TestPlaylistDescSyncRefreshesNavidromeDescription(t *testing.T) {
	remoteComment := "Navidrome 最新描述"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/login" {
			_, _ = w.Write([]byte(`{"token":"test-token"}`))
			return
		}
		switch r.URL.Path {
		case "/api/playlist":
			_, _ = w.Write([]byte(`[{"id":"zh","name":"中文","comment":"` + remoteComment + `"}]`))
		case "/api/playlist/zh":
			if r.Method == http.MethodPut {
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				remoteComment = body["comment"]
			}
			_, _ = w.Write([]byte(`{"id":"zh","name":"中文","comment":"` + remoteComment + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	store, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "catalog.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Apply(t.Context(), []playlistcatalog.Remote{{ID: "zh", Name: "中文", Comment: "旧描述"}}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	app := &BotApp{cfg: &config.Config{PlaylistOrganizer: &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "password"}}, playlistCatalog: store}
	ctx := &playlistDescSyncContext{message: &tb.Message{ID: 9}}
	session := pendingPlaylistDesc{token: "sync-desc", userID: 7, chatID: 7, message: ctx.message, synced: true, expiresAt: time.Now().Add(time.Minute)}
	app.savePlaylistDesc(session)
	if err := app.syncPlaylistDesc(ctx, session); err != nil {
		t.Fatal(err)
	}
	ctx.waitEdited(t, "同步完成")
	// Wait for the worker's deferred unlock before closing its database.
	app.playlistDescCommandMu.Lock()
	app.playlistDescCommandMu.Unlock()
	if got, err := store.Description(t.Context(), "zh"); err != nil || got != "旧描述" {
		t.Fatalf("description after initial migration: %q, %v", got, err)
	}
}

func TestPlaylistDescSyncLeavesTheUpdateLoop(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	started := make(chan struct{})
	var startOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		select {
		case <-release:
		case <-r.Context().Done():
		}
		http.Error(w, strings.Repeat("内部错误", 40), http.StatusGatewayTimeout)
	}))
	t.Cleanup(func() {
		letGo()
		server.Close()
	})
	store, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	app := &BotApp{
		cfg: &config.Config{PlaylistOrganizer: &config.PlaylistOrganizerConfig{
			NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "secret",
		}},
		playlistCatalog: store,
	}
	ctx := &playlistDescSyncContext{message: &tb.Message{ID: 9}}
	session := pendingPlaylistDesc{
		token: "desc-sync", userID: 7, chatID: 7, message: ctx.message,
		editingID: "zh", expiresAt: time.Now().Add(time.Minute),
	}
	app.savePlaylistDesc(session)
	startedAt := time.Now()
	if err = app.syncPlaylistDesc(ctx, session); err != nil {
		t.Fatal(err)
	}
	if len(ctx.alerts) != 0 {
		t.Fatalf("sync progress should only appear in the card, got callback text %q", ctx.alerts)
	}
	if time.Since(startedAt) > time.Second {
		t.Fatalf("sync handler blocked the update loop for %s", time.Since(startedAt))
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("sync never reached Navidrome")
	}
	if app.playlistDescCommandMu.TryLock() {
		app.playlistDescCommandMu.Unlock()
		t.Fatal("background sync released the shared lock before it finished")
	}
	busy := &playlistDescSyncContext{message: ctx.message}
	if err = app.syncPlaylistDesc(busy, session); err != nil {
		t.Fatal(err)
	}
	if len(busy.alerts) != 1 || !strings.Contains(busy.alerts[0], "正在处理上一条请求") {
		t.Fatalf("busy response = %#v", busy.alerts)
	}
	letGo()
	ctx.waitEdited(t, "同步失败")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if app.playlistDescCommandMu.TryLock() {
			app.playlistDescCommandMu.Unlock()
			deadline = time.Time{}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !deadline.IsZero() {
		t.Fatal("background sync kept the shared lock")
	}
	ctx.mu.Lock()
	edits := append([]string(nil), ctx.edits...)
	markups := append([]int(nil), ctx.markups...)
	ctx.mu.Unlock()
	if len(edits) < 2 || !strings.Contains(edits[0], "正在同步歌单") || markups[0] != 0 {
		t.Fatalf("progress card = %q buttons=%v", edits, markups)
	}
	last := edits[len(edits)-1]
	if !strings.Contains(last, "可稍后重试") || strings.Contains(last, "内部错误内部错误") || len([]rune(last)) > 220 {
		t.Fatalf("failure card leaked the raw error: %s", last)
	}
	if _, waiting := app.playlistDescAwaiting(7, 7); waiting {
		t.Fatal("sync left the description editor capturing the next message")
	}
}

type playlistDescSyncContext struct {
	tb.Context
	mu      sync.Mutex
	message *tb.Message
	edits   []string
	markups []int
	alerts  []string
}

func (c *playlistDescSyncContext) Message() *tb.Message { return c.message }
func (c *playlistDescSyncContext) Callback() *tb.Callback {
	return &tb.Callback{ID: "playlist-desc"}
}
func (c *playlistDescSyncContext) Respond(resp ...*tb.CallbackResponse) error {
	if len(resp) > 0 && resp[0] != nil {
		c.alerts = append(c.alerts, resp[0].Text)
	}
	return nil
}
func (c *playlistDescSyncContext) Edit(v interface{}, opts ...interface{}) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.edits = append(c.edits, fmt.Sprint(v))
	buttons := 0
	for _, opt := range opts {
		markup, ok := opt.(*tb.ReplyMarkup)
		if !ok || markup == nil {
			continue
		}
		for _, row := range markup.InlineKeyboard {
			buttons += len(row)
		}
	}
	c.markups = append(c.markups, buttons)
	return nil
}
func (c *playlistDescSyncContext) waitEdited(t *testing.T, part string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		joined := strings.Join(c.edits, "\n")
		c.mu.Unlock()
		if strings.Contains(joined, part) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t.Fatalf("timed out waiting for %q, edits: %#v", part, c.edits)
}

// descriptionTestConfig emulates only Navidrome metadata, never music writes.
func descriptionTestConfig(t *testing.T, id, name, comment string) *config.Config {
	t.Helper()
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/auth/login" {
			_, _ = w.Write([]byte(`{"token":"test"}`))
			return
		}
		if r.URL.Path != "/api/playlist/"+id {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPut {
			var body struct {
				Comment string `json:"comment"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			comment = body.Comment
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": name, "comment": comment})
	}))
	t.Cleanup(server.Close)
	return &config.Config{PlaylistOrganizer: &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "test"}}
}
