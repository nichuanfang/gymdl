package bot

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"go.uber.org/zap"
	tb "gopkg.in/telebot.v4"
)

type aiPlaylistInteractionTestContext struct {
	tb.Context
	args     []string
	sender   *tb.User
	callback *tb.Callback
	chat     *tb.Chat
	response int
	edited   interface{}
	editErr  error
}

func (c *aiPlaylistInteractionTestContext) Args() []string { return c.args }

func (c *aiPlaylistInteractionTestContext) Sender() *tb.User { return c.sender }

func (c *aiPlaylistInteractionTestContext) Callback() *tb.Callback { return c.callback }

func (c *aiPlaylistInteractionTestContext) Chat() *tb.Chat { return c.chat }

func (c *aiPlaylistInteractionTestContext) Respond(...*tb.CallbackResponse) error {
	c.response++
	return nil
}

func (c *aiPlaylistInteractionTestContext) Edit(what interface{}, _ ...interface{}) error {
	c.edited = what
	return c.editErr
}

func TestAIPlaylistInitialMenuKeepsCancelAndShortResumeCallbacks(t *testing.T) {
	session := pendingAIPlaylistSession{
		token:           strings.Repeat("a", 32),
		resumePlaylists: []aiPlaylist{{ID: strings.Repeat("b", 32), Name: "[AI] 长歌单名称"}},
		resumePlans:     map[string]aiPlaylistResumePlan{strings.Repeat("b", 32): {}},
	}
	markup := aiPlaylistSessionMarkup(session)
	if len(markup.InlineKeyboard) != 2 {
		t.Fatalf("keyboard rows = %d, want resume and an action row", len(markup.InlineKeyboard))
	}
	if got := markup.InlineKeyboard[len(markup.InlineKeyboard)-1][1].Text; got != "取消" {
		t.Fatalf("final button = %q, want cancel", got)
	}
	if got := markup.InlineKeyboard[1][0].Text; got != "＋ 新建歌单" {
		t.Fatalf("first menu action = %q, want create playlist", got)
	}
	resume := markup.InlineKeyboard[0][0]
	if !strings.HasSuffix(resume.Data, "|0") {
		t.Fatalf("resume callback should carry a short session index, got %q", resume.Data)
	}
	assertTelegramButtons(t, markup)
}

func TestAIPlaylistTargetMenuShowsEightImmediately(t *testing.T) {
	for _, count := range []int{0, 1, 8, 9, 22} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			playlists := make([]aiPlaylist, count)
			for i := range playlists {
				playlists[i] = aiPlaylist{ID: strconv.Itoa(i), Name: "[AI] Playlist " + strconv.Itoa(i)}
			}
			session := pendingAIPlaylistSession{token: "token", playlists: playlists, expiresAt: time.Now().Add(time.Minute)}
			app := &BotApp{}
			if !app.registerAIPlaylistSession(session) {
				t.Fatal("could not register playlist session")
			}
			pages := max(1, (count+7)/8)
			for page := 0; page < pages; page++ {
				if page > 0 {
					var ok bool
					session, ok = app.setAIPlaylistTargetPage("token", page)
					if !ok {
						t.Fatalf("could not open page %d", page)
					}
				}
				markup := aiPlaylistSessionMarkup(session)
				var want []string
				for i := page * 8; i < min((page+1)*8, count); i++ {
					want = append(want, "Playlist "+strconv.Itoa(i)+" · 0 首")
					if len(markup.InlineKeyboard[i-page*8]) != 1 {
						t.Fatal("playlist must occupy its own row")
					}
				}
				if page > 0 {
					want = append(want, "◀ 上一页")
				}
				if page+1 < pages {
					want = append(want, "下一页 ▶")
				}
				want = append(want, "＋ 新建歌单", "取消")
				if got := aiPlaylistButtonLabels(markup); !slices.Equal(got, want) {
					t.Fatalf("page %d buttons = %v, want %v", page, got, want)
				}
				text := formatAIPlaylistSession(session)
				if strings.Contains(text, "更多歌单") {
					t.Fatal("playlist list still has a collapsed browsing layer")
				}
				if pages > 1 && !strings.Contains(text, fmt.Sprintf("第 %d / %d 页 · 共 %d 张歌单", page+1, pages, count)) {
					t.Fatalf("page text = %q", text)
				}
				for i := -1; i <= count; i++ {
					if got, want := aiPlaylistTargetVisible(session, i, "select"), i >= page*8 && i < min((page+1)*8, count); got != want {
						t.Fatalf("page %d playlist %d visibility = %t, want %t", page, i, got, want)
					}
				}
				assertTelegramButtons(t, markup)
			}
			for _, page := range []int{-1, pages} {
				if _, ok := app.setAIPlaylistTargetPage("token", page); ok {
					t.Fatalf("accepted out-of-range page %d", page)
				}
			}
		})
	}
}

func TestAIPlaylistTargetPagesIncludePendingWrites(t *testing.T) {
	session := pendingAIPlaylistSession{token: "token", expiresAt: time.Now().Add(time.Minute)}
	for i := 0; i < 7; i++ {
		session.playlists = append(session.playlists, aiPlaylist{ID: strconv.Itoa(i), Name: "Playlist " + strconv.Itoa(i)})
	}
	session.resumePlaylists = []aiPlaylist{{ID: "resume", Name: "Resume"}}
	session.createIntents = []aiPlaylistCreateIntent{{Name: "Create"}}
	first := aiPlaylistSessionMarkup(session)
	if len(first.InlineKeyboard) != 10 || !aiPlaylistTargetVisible(session, 0, "resume") || aiPlaylistTargetVisible(session, 0, "resume_create") {
		t.Fatal("pending writes do not share the first page's eight slots")
	}
	session.targetPage = 1
	second := aiPlaylistButtonLabels(aiPlaylistSessionMarkup(session))
	if len(second) != 4 || !strings.Contains(second[0], "继续创建") || !aiPlaylistTargetVisible(session, 0, "resume_create") || aiPlaylistTargetVisible(session, 0, "resume") {
		t.Fatalf("pending create is not on the next page: %v", second)
	}
}

func TestAIPlaylistThemeKeyboardFitsTelegramCallbackLimit(t *testing.T) {
	session := pendingAIPlaylistSession{
		token:  strings.Repeat("a", 32),
		target: aiPlaylist{ID: "playlist", Name: "[AI] 夜间", Description: "安静", SongCount: 12},
	}
	markup := aiPlaylistSessionMarkup(session)
	assertTelegramButtons(t, markup)
	found := false
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if strings.HasSuffix(button.Data, "|inst") {
				found = true
			}
		}
	}
	if found {
		t.Fatal("theme presets should be on their secondary page")
	}
}

func assertTelegramButtons(t *testing.T, markup *tb.ReplyMarkup) {
	t.Helper()
	if markup == nil {
		t.Fatal("missing keyboard")
	}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if button.URL != "" {
				continue
			}
			wire := "\f" + button.Unique + "|" + button.Data
			if len(wire) == 0 || len(wire) > 64 {
				t.Errorf("callback_data is %d bytes, Telegram allows 1-64: %q", len(wire), wire)
			}
			if n := len([]rune(button.Text)); n == 0 || n > 64 {
				t.Errorf("button text is %d characters, Telegram allows 1-64: %q", n, button.Text)
			}
		}
	}
}

func TestAIPlaylistUnavailableMenuStillHasCancelButton(t *testing.T) {
	markup := aiPlaylistSessionMarkup(pendingAIPlaylistSession{token: "token"})
	if len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 2 || markup.InlineKeyboard[0][0].Text != "＋ 新建歌单" || markup.InlineKeyboard[0][1].Text != "取消" {
		t.Fatalf("unavailable menu should still allow cancel: %#v", markup.InlineKeyboard)
	}
}

func TestAIPlaylistNewFlowAsksNameBeforeThemeAndKeepsPreviewNonMutating(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", userID: 20, chatID: 10, message: message,
		playlists: []aiPlaylist{{ID: "existing", Name: "[AI] Existing"}},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register AI playlist session")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"new", "token"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatalf("new playlist callback failed: %v", err)
	}
	session, ok := app.getAIPlaylistSession("token")
	if !ok || !session.creating || !session.awaitingName || session.newPlaylistName != "" {
		t.Fatalf("new playlist should request a name first: %#v, exists=%t", session, ok)
	}
	if messageText := formatAIPlaylistSession(session); !strings.Contains(messageText, "发送歌单名称") {
		t.Fatalf("name prompt should request a playlist name: %q", messageText)
	}
	name, err := normalizeAIPlaylistName("  夜间散步  ")
	if err != nil || name != "夜间散步" {
		t.Fatalf("normalize playlist name = %q, err=%v", name, err)
	}
	if name, err := normalizeAIPlaylistName("[ai] Chill"); err != nil || name != "[ai] Chill" {
		t.Fatalf("existing prefix should be preserved: %q, err=%v", name, err)
	}
	for _, invalid := range []string{"", "[AI]", strings.Repeat("名", 101)} {
		if _, err := normalizeAIPlaylistName(invalid); err == nil {
			t.Errorf("invalid name %q was accepted", invalid)
		}
	}
	if _, ok := app.setAIPlaylistNewName("token", name); !ok {
		t.Fatal("failed to set new playlist name")
	}
	session, _ = app.getAIPlaylistSession("token")
	if !session.creating || !session.awaitingInput || session.newPlaylistName != name {
		t.Fatalf("new playlist should now request a theme: %#v", session)
	}
	if markup := aiPlaylistSessionMarkup(session); len(markup.InlineKeyboard) < 2 {
		t.Fatalf("new playlist theme should offer presets: %#v", markup.InlineKeyboard)
	}
	preview := session
	preview.draft = &aiPlaylistDraft{Description: "quiet evening", Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "song1"}}}}
	messageText := formatAIPlaylistSession(preview)
	if !strings.Contains(messageText, "确认后创建歌单") || strings.Contains(messageText, "替换当前") {
		t.Fatalf("new playlist preview should describe create-on-confirm accurately: %q", messageText)
	}
	if labels := aiPlaylistButtonLabels(aiPlaylistSessionMarkup(preview)); !slices.Contains(labels, "创建歌单") || !slices.Contains(labels, "查看推荐理由") {
		t.Fatalf("new playlist preview controls = %v", labels)
	}
}

func TestAIPlaylistSeedButtonKeepsTheNextLineAsASong(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 7, Chat: &tb.Chat{ID: 10}}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", userID: 20, chatID: 10, message: message,
		target:    aiPlaylist{ID: "playlist-1", Name: "[AI] 夜间"},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register session")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"seed", "token"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	session, ok := app.getAIPlaylistSession("token")
	if !ok || !session.awaitingSeed || !session.awaitingInput {
		t.Fatalf("seed prompt = %#v", session)
	}
	waitForAIPlaylistIdle(t, app, "token")
	session, ok = app.getAIPlaylistSession("token")
	if !ok || !session.awaitingSeed || !session.awaitingInput || !strings.Contains(session.notice, "曲库") {
		t.Fatalf("seed prompt after search = %#v", session)
	}
	if got := composeAIPlaylistFollowup(session, "晴天"); got != "像这首歌 晴天" {
		t.Fatalf("plain title = %q", got)
	}
	if got := composeAIPlaylistFollowup(session, "像这首歌 晴天 - 周杰伦"); got != "像这首歌 晴天 - 周杰伦" {
		t.Fatalf("prefixed title = %q", got)
	}
	session.request = "适合通勤"
	if got := composeAIPlaylistFollowup(session, "晴天 - 周杰伦"); got != "像这首歌 晴天 - 周杰伦\n适合通勤" {
		t.Fatalf("kept theme = %q", got)
	}
	ctx.args = []string{"themes", "token"}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	returned, ok := app.getAIPlaylistSession("token")
	if !ok || returned.awaitingSeed || returned.notice != "" || !returned.awaitingInput {
		t.Fatalf("returning to themes = %#v", returned)
	}
	returned.awaitingSeed = true
	returned.notice = aiPlaylistSeedNotice()
	app.updateAIPlaylistSession(returned)
	session = returned
	session.draft = &aiPlaylistDraft{Description: "seed", Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "song-near"}}}}
	session.awaitingSeed = true
	app.updateAIPlaylistSession(session)
	updated, ok := app.setAIPlaylistAwaitingInput("token", true, "请补充")
	if !ok || updated.awaitingSeed {
		t.Fatalf("refine should leave seed mode: %#v", updated)
	}
	markup := aiPlaylistSessionMarkup(pendingAIPlaylistSession{token: strings.Repeat("a", 32), target: aiPlaylist{ID: "playlist", Name: "[AI] 夜间"}})
	assertTelegramButtons(t, markup)
	foundSeed := false
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if button.Text == "像这首歌" && strings.Contains(button.Data, "seed|") {
				foundSeed = true
			}
			if button.Text == "像这首歌" && len(row) != 2 {
				t.Fatalf("seed button should share its row, got %#v", row)
			}
		}
	}
	if !foundSeed {
		t.Fatal("seed button missing")
	}
	waiting := pendingAIPlaylistSession{
		token: strings.Repeat("b", 32), awaitingSeed: true, awaitingInput: true,
		notice: aiPlaylistSeedNotice(),
		target: aiPlaylist{ID: "playlist", Name: "[AI]中国风", Description: "国风歌单", SongCount: 74},
	}
	seedMarkup := aiPlaylistSessionMarkup(waiting)
	assertTelegramButtons(t, seedMarkup)
	var seedLabels []string
	for _, row := range seedMarkup.InlineKeyboard {
		for _, button := range row {
			seedLabels = append(seedLabels, button.Text)
			if button.Text == "通勤节奏" || button.Text == "像这首歌" || button.Text == "删除歌单" || button.Text == "按歌单描述生成" {
				t.Fatalf("seed mode should hide themes and delete, got %q", button.Text)
			}
		}
	}
	if strings.Join(seedLabels, ",") != "刷新候选,返回主题,更换歌单,取消" {
		t.Fatalf("seed controls = %#v", seedLabels)
	}
	card := formatAIPlaylistSession(waiting)
	if strings.Contains(card, "点下面的主题") || !strings.Contains(card, "点选一首歌曲") {
		t.Fatalf("seed card = %q", card)
	}
	if !strings.Contains(card, "将替换当前 74 首") {
		t.Fatalf("seed card should keep the replace warning: %q", card)
	}
}

func TestAIPlaylistSeedButtonLoadsLibraryChoicesDirectly(t *testing.T) {
	app := &BotApp{}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Files: []web.FileEntry{
		{Name: "周杰伦 - 晴天.flac", Artist: "周杰伦", Album: "叶惠美", Path: "sunny.flac", Size: 1000, Ext: ".flac"},
		{Name: "周杰伦 - 七里香.flac", Artist: "周杰伦", Album: "七里香", Path: "jasmine.flac", Size: 1000, Ext: ".flac"},
	}}
	message := &tb.Message{ID: 8, Chat: &tb.Chat{ID: 10}}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", userID: 20, chatID: 10, message: message, creating: true,
		operation: playlistCreate, newPlaylistName: "夜间驾驶", expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register session")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"seed", "token"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	waitForAIPlaylistIdle(t, app, "token")
	session, ok := app.getAIPlaylistSession("token")
	if !ok || len(session.seedChoices) != 2 || !session.awaitingSeed || session.processing {
		t.Fatalf("seed choices after button = %#v", session)
	}
	labels := aiPlaylistButtonLabels(aiPlaylistSessionMarkup(session))
	if labels[0] != "晴天 · 周杰伦 · 叶惠美" || labels[1] != "七里香 · 周杰伦 · 七里香" {
		t.Fatalf("seed menu = %#v", labels)
	}
	if !strings.Contains(formatAIPlaylistSession(session), "选择歌曲版本") {
		t.Fatalf("seed card = %q", formatAIPlaylistSession(session))
	}
}

func TestAIPlaylistPresetCallbacksFitTelegramLimit(t *testing.T) {
	markup := aiPlaylistSessionMarkup(pendingAIPlaylistSession{
		token:  strings.Repeat("a", 32),
		target: aiPlaylist{ID: "playlist", Name: "[AI] 夜间", Description: "舒缓音乐"},
	})
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if len(button.Data) > 64 {
				t.Errorf("callback data exceeds Telegram limit: %d bytes (%q)", len(button.Data), button.Data)
			}
		}
	}
}

func TestAIPlaylistCallbackSelectsOnlyItsOriginalSession(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	session := pendingAIPlaylistSession{
		token:     "token",
		userID:    20,
		chatID:    10,
		message:   message,
		playlists: []aiPlaylist{{ID: "playlist-1", Name: "[AI] 夜间"}},
		expiresAt: time.Now().Add(time.Minute),
	}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("failed to register AI playlist session")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args:     []string{"select", "token", "0"},
		sender:   &tb.User{ID: 20},
		callback: &tb.Callback{Message: message},
		chat:     message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatalf("select callback failed: %v", err)
	}
	updated, ok := app.getAIPlaylistSession("token")
	if !ok || updated.target.ID != "playlist-1" || updated.awaitingInput || !aiPlaylistOperationMenu(updated) {
		t.Fatalf("selected session = %#v, exists=%t", updated, ok)
	}
	if ctx.response != 1 || ctx.edited == nil {
		t.Fatalf("callback response/edit missing: response=%d edited=%v", ctx.response, ctx.edited)
	}
}

func TestAIPlaylistRejectsUnauthorizedAndMismatchedCallbacks(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token:     "token",
		userID:    20,
		chatID:    10,
		message:   message,
		playlists: []aiPlaylist{{ID: "playlist-1", Name: "[AI] 夜间"}},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register AI playlist session")
	}
	for name, test := range map[string]struct {
		senderID int64
		message  *tb.Message
	}{
		"another user":    {senderID: 99, message: message},
		"another message": {senderID: 20, message: &tb.Message{ID: 43, Chat: message.Chat}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := &aiPlaylistInteractionTestContext{
				args:     []string{"select", "token", "0"},
				sender:   &tb.User{ID: test.senderID},
				callback: &tb.Callback{Message: test.message},
				chat:     message.Chat,
			}
			if err := app.HandleAIPlaylistCallback(ctx); err != nil {
				t.Fatalf("callback handling failed: %v", err)
			}
			if ctx.response != 1 || ctx.edited != nil {
				t.Fatalf("rejected callback changed message: response=%d edited=%v", ctx.response, ctx.edited)
			}
			if _, ok := app.getAIPlaylistSession("token"); !ok {
				t.Fatal("rejected callback consumed the session")
			}
		})
	}
}

func TestSelectingPlaylistRollsBackWhenTelegramRejectsTheKeyboard(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token:     "token",
		userID:    20,
		chatID:    10,
		message:   message,
		playlists: []aiPlaylist{{ID: "playlist-1", Name: "[AI] 夜间"}},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args:     []string{"select", "token", "0"},
		sender:   &tb.User{ID: 20},
		callback: &tb.Callback{Message: message},
		chat:     message.Chat,
		editErr:  errors.New("telegram: BUTTON_DATA_INVALID (400)"),
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	session, ok := app.getAIPlaylistSession("token")
	if !ok || session.target.ID != "" {
		t.Fatalf("rejected keyboard left the session selected: %#v", session.target)
	}
}

func TestAIPlaylistMessageUsesPlainTextHouseStyle(t *testing.T) {
	session := pendingAIPlaylistSession{
		target: aiPlaylist{ID: "playlist", Name: "[AI] <夜间>", Description: "雨天 & 安静"},
		draft: &aiPlaylistDraft{
			Description: "雨天 & 安静",
			Plan: aiPlaylistPlan{
				Intro:    "适合夜间聆听",
				Playlist: []aiPlaylistPlanItem{{ID: "song", Reason: "贴合安静氛围"}},
			},
			Candidates: []aiPlaylistCandidate{{ID: "song", Title: "<Song>", Artist: "A & B"}},
		},
	}
	message := formatAIPlaylistSession(session)
	for _, expected := range []string{"歌单预览", "[AI] <夜间>", "1. <Song> · A & B", "确认后"} {
		if !strings.Contains(message, expected) {
			t.Errorf("message %q does not contain %q", message, expected)
		}
	}
	if strings.Contains(message, "贴合安静氛围") || strings.Contains(message, "检索主题") || strings.Contains(message, "适合夜间聆听") {
		t.Fatalf("collapsed preview should hide explanations: %q", message)
	}
	if strings.Contains(message, "&lt;") || strings.Contains(message, "&amp;") {
		t.Fatalf("plain-text message should not HTML-escape values: %q", message)
	}

	details := session
	details.previewDetails = true
	detailMessage := formatAIPlaylistSession(details)
	for _, expected := range []string{"曲目详情", "主题：雨天 & 安静", "适合夜间聆听", "贴合安静氛围"} {
		if !strings.Contains(detailMessage, expected) {
			t.Errorf("detail message %q does not contain %q", detailMessage, expected)
		}
	}
}

func TestAIPlaylistPreviewShowsTenTracksAndFullListInPages(t *testing.T) {
	draft := &aiPlaylistDraft{Description: "夜间检索主题", Plan: aiPlaylistPlan{Intro: "AI 编排简介"}}
	candidates := make([]aiPlaylistCandidate, 12)
	for index := range candidates {
		id := fmt.Sprintf("song-%02d", index+1)
		candidates[index] = aiPlaylistCandidate{ID: id, Title: "歌曲 " + strconv.Itoa(index+1), Artist: "歌手", Description: "说明"}
		draft.Plan.Playlist = append(draft.Plan.Playlist, aiPlaylistPlanItem{ID: id, Reason: "贴合主题"})
	}
	draft.Candidates = candidates
	session := pendingAIPlaylistSession{token: strings.Repeat("a", 32), target: aiPlaylist{ID: "playlist", Name: "[AI] 夜间"}, request: "适合放松", draft: draft}

	collapsed := formatAIPlaylistSession(session)
	if !strings.Contains(collapsed, "1. 歌曲 1 · 歌手") || !strings.Contains(collapsed, "10. 歌曲 10 · 歌手") || strings.Contains(collapsed, "歌曲 11") {
		t.Fatalf("collapsed preview should show only the first ten tracks: %q", collapsed)
	}
	if strings.Contains(collapsed, "贴合主题") || !strings.Contains(collapsed, "第 1 / 2 页") || !strings.Contains(collapsed, "12 首") {
		t.Fatalf("collapsed preview should defer reasons and state the full count: %q", collapsed)
	}
	longLine := aiPlaylistCompactTrackLine(199, aiPlaylistCandidate{Title: strings.Repeat("长", 30), Artist: strings.Repeat("歌手", 10)})
	if strings.Contains(longLine, "\n") || len([]rune(longLine)) > aiPlaylistTrackLineRunes {
		t.Fatalf("compact track line should stay on one short line: %q", longLine)
	}
	markup := aiPlaylistSessionMarkup(session)
	if labels := aiPlaylistButtonLabels(markup); len(labels) > 6 || !slices.Contains(labels, "查看推荐理由") || !slices.Contains(labels, "确认替换") {
		t.Fatalf("preview controls = %v", labels)
	}
	assertTelegramButtons(t, markup)
	session.previewMore = true
	markup = aiPlaylistSessionMarkup(session)
	if labels := aiPlaylistButtonLabels(markup); len(labels) > 6 || !slices.Contains(labels, "查看推荐理由") || !slices.Contains(labels, "调整要求") || !slices.Contains(labels, "换一批") || !slices.Contains(labels, "取消") {
		t.Fatalf("preview more controls = %v", labels)
	}

	for _, page := range []int{0, 1, 11} {
		details := session
		details.previewDetails = true
		details.previewPage = page
		message := formatAIPlaylistSession(details)
		if !strings.Contains(message, fmt.Sprintf("第 %d / 12 页", page+1)) || !strings.Contains(message, "主题：夜间检索主题") || !strings.Contains(message, "AI 编排简介") {
			t.Fatalf("detail page %d is missing its heading or source notes: %q", page, message)
		}
		for index := range candidates {
			line := fmt.Sprintf("\n\n%d. 歌曲 %d", index+1, index+1)
			contains := strings.Contains(message, line)
			want := index == page
			if contains != want {
				t.Errorf("page %d contains song %d = %t, want %t", page, index+1, contains, want)
			}
		}
		if !strings.Contains(message, "贴合主题") {
			t.Errorf("detail page %d omits track reasons", page)
		}
		pageMarkup := aiPlaylistSessionMarkup(details)
		assertTelegramButtons(t, pageMarkup)
		labels := aiPlaylistButtonLabels(pageMarkup)
		if (page > 0) != slices.Contains(labels, "◀ 上一页") || (page < 11) != slices.Contains(labels, "下一页 ▶") || !slices.Contains(labels, "精简列表") || len(labels) > 6 {
			t.Errorf("page %d navigation = %v", page, labels)
		}
		if len(message) > 4096 {
			t.Errorf("detail page %d is %d bytes, exceeding Telegram's text limit", page, len(message))
		}
	}
}

func TestAIPlaylistPreviewDetailCallbacksKeepTheSessionView(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	draft := &aiPlaylistDraft{Plan: aiPlaylistPlan{Playlist: make([]aiPlaylistPlanItem, 12)}}
	for index := range draft.Plan.Playlist {
		id := fmt.Sprintf("song-%02d", index+1)
		draft.Plan.Playlist[index] = aiPlaylistPlanItem{ID: id, Reason: "理由"}
		draft.Candidates = append(draft.Candidates, aiPlaylistCandidate{ID: id, Title: "歌曲 " + strconv.Itoa(index+1)})
	}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", userID: 20, chatID: 10, message: message, target: aiPlaylist{ID: "playlist"}, draft: draft,
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register AI playlist session")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"details", "token"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	if session, ok := app.getAIPlaylistSession("token"); !ok || !session.previewDetails || session.previewPage != 0 {
		t.Fatalf("opening details did not update the view: %#v", session)
	}
	ctx.args = []string{"detail_page", "token", "1"}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	if session, ok := app.getAIPlaylistSession("token"); !ok || !session.previewDetails || session.previewPage != 1 {
		t.Fatalf("next page did not update the view: %#v", session)
	}
	if _, ok := app.setAIPlaylistPreviewView("token", true, 99); ok {
		t.Fatal("out-of-range detail page was accepted")
	}
	ctx.args = []string{"summary", "token"}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	if session, ok := app.getAIPlaylistSession("token"); !ok || session.previewDetails || session.previewPage != 1 {
		t.Fatalf("returning to summary should keep the current page: %#v", session)
	}
	if _, ok := app.setAIPlaylistPreviewView("token", true, 1); !ok {
		t.Fatal("failed to reopen details before generation")
	}
	if updated, ok := app.claimAIPlaylistSession("token", "new theme", nil); !ok || updated.previewDetails || updated.previewPage != 0 {
		t.Fatalf("new generation should return to collapsed summary: %#v", updated)
	}
}

func TestAIPlaylistPreviewDetailsSupportMaximumPlaylistSize(t *testing.T) {
	draft := &aiPlaylistDraft{Plan: aiPlaylistPlan{Playlist: make([]aiPlaylistPlanItem, 200)}}
	for index := range draft.Plan.Playlist {
		id := fmt.Sprintf("song-%03d", index+1)
		draft.Plan.Playlist[index] = aiPlaylistPlanItem{ID: id, Reason: "理由"}
		draft.Candidates = append(draft.Candidates, aiPlaylistCandidate{ID: id, Title: "歌曲 " + strconv.Itoa(index+1)})
	}
	session := pendingAIPlaylistSession{token: strings.Repeat("a", 32), target: aiPlaylist{ID: "playlist"}, draft: draft, previewDetails: true, previewPage: 199}
	message := formatAIPlaylistSession(session)
	if !strings.Contains(message, "曲目详情 · 第 200 / 200 页") || !strings.Contains(message, "200. 歌曲 200") {
		t.Fatalf("last detail page does not reach the final track: %q", message)
	}
	markup := aiPlaylistSessionMarkup(session)
	labels := aiPlaylistButtonLabels(markup)
	if !slices.Contains(labels, "◀ 上一页") || slices.Contains(labels, "下一页 ▶") {
		t.Fatalf("last page controls = %v", labels)
	}
	assertTelegramButtons(t, markup)
	if len(message) > 4096 {
		t.Fatalf("last detail page is %d bytes, exceeding Telegram's text limit", len(message))
	}
}

func aiPlaylistButtonLabels(markup *tb.ReplyMarkup) []string {
	var labels []string
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			labels = append(labels, button.Text)
		}
	}
	return labels
}

func TestAIPlaylistCanSelectPopulatedTargetAndClearlyConfirmReplacement(t *testing.T) {
	playlist := aiPlaylist{ID: "playlist", Name: "[AI] 夜间", Description: "舒缓的夜间音乐", SongCount: 28}
	menu := pendingAIPlaylistSession{token: "token", playlists: []aiPlaylist{playlist}}
	if message := formatAIPlaylistSession(menu); !strings.Contains(message, "🎵 歌单管理") || !strings.Contains(message, "点下面选择歌单") {
		t.Fatalf("menu should stay a title and the playlist buttons: %q", message)
	}
	markup := aiPlaylistSessionMarkup(menu)
	if got := markup.InlineKeyboard[0][0].Text; got != "夜间 · 28 首" {
		t.Fatalf("populated target label = %q", got)
	}
	selected := pendingAIPlaylistSession{
		target: playlist,
		draft: &aiPlaylistDraft{
			Description:     "夜间舒缓",
			ExistingSongIDs: []string{"old1", "old2"},
			Plan:            aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "new1"}}},
			Candidates:      []aiPlaylistCandidate{{ID: "new1", Title: "New song", Artist: "Artist"}},
		},
	}
	if message := formatAIPlaylistSession(selected); !strings.Contains(message, "当前 2 首") || !strings.Contains(message, "确认后替换当前 2 首") {
		t.Fatalf("preview should state the exact replacement impact: %q", message)
	}
	if labels := aiPlaylistButtonLabels(aiPlaylistSessionMarkup(selected)); !slices.Contains(labels, "确认替换") || !slices.Contains(labels, "查看推荐理由") {
		t.Fatalf("preview controls = %v", labels)
	}
}

func TestAIPlaylistTargetCanChangeBeforeWriteButNotDuringResume(t *testing.T) {
	app := &BotApp{}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token:     "token",
		userID:    20,
		chatID:    10,
		playlists: []aiPlaylist{{ID: "one"}, {ID: "two"}},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register AI playlist session")
	}
	if _, ok := app.selectAIPlaylistTarget("token", aiPlaylist{ID: "one"}); !ok {
		t.Fatal("failed to select first target")
	}
	if _, ok := app.resetAIPlaylistTarget("token"); !ok {
		t.Fatal("expected user to be able to change an unwritten target")
	}
	if _, ok := app.selectAIPlaylistTarget("token", aiPlaylist{ID: "two"}); !ok {
		t.Fatal("failed to select replacement target")
	}
	app.aiPlaylistSessionMu.Lock()
	current := app.aiPlaylistSessions["token"]
	current.pendingWrite = true
	app.aiPlaylistSessions["token"] = current
	app.aiPlaylistSessionMu.Unlock()
	if _, ok := app.resetAIPlaylistTarget("token"); ok {
		t.Fatal("a resumable write must remain bound to its original target")
	}
}

func TestAIPlaylistPendingWriteShowsOnlyContinueAndCancel(t *testing.T) {
	session := pendingAIPlaylistSession{
		token:        "token",
		target:       aiPlaylist{ID: "playlist", Name: "[AI] 夜间"},
		pendingWrite: true,
		draft: &aiPlaylistDraft{
			Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "song", Reason: "旧预览"}}},
		},
	}
	markup := aiPlaylistSessionMarkup(session)
	var labels []string
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			labels = append(labels, button.Text)
		}
	}
	if strings.Join(labels, ",") != "↻ 继续写入,取消,删除歌单" {
		t.Fatalf("pending write controls = %#v", labels)
	}
	if message := formatAIPlaylistSession(session); !strings.Contains(message, "继续写入") || strings.Contains(message, "旧预览") {
		t.Fatalf("pending write should not show a stale preview: %q", message)
	}
}

func TestAIPlaylistPendingReplacementShowsReplaceResumeAction(t *testing.T) {
	session := pendingAIPlaylistSession{
		token:        "token",
		target:       aiPlaylist{ID: "playlist", Name: "[AI] 夜间"},
		pendingWrite: true,
		resumePlans: map[string]aiPlaylistResumePlan{
			"playlist": {Replace: true, OriginalSongIDs: []string{"old1"}},
		},
	}
	markup := aiPlaylistSessionMarkup(session)
	if got := markup.InlineKeyboard[0][0].Text; got != "↻ 继续替换" {
		t.Fatalf("replacement retry button = %q", got)
	}
	if message := formatAIPlaylistSession(session); !strings.Contains(message, "未完成的替换计划") {
		t.Fatalf("resume copy should describe the interrupted replacement: %q", message)
	}
}

func TestAIPlaylistCancellationCannotDropInFlightTask(t *testing.T) {
	app := &BotApp{}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", chatID: 10, processing: true, expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register processing session")
	}
	if app.cancelAIPlaylistSession("token") {
		t.Fatal("in-flight AI playlist task must not be cancelled by dropping its session")
	}
	if _, ok := app.getAIPlaylistSession("token"); !ok {
		t.Fatal("in-flight session was removed")
	}
}

func TestAIPlaylistBlockedPreviewCanAcceptInputAgain(t *testing.T) {
	app := &BotApp{}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", chatID: 10, target: aiPlaylist{ID: "playlist"},
		awaitingInput: true, expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register input session")
	}
	if _, ok := app.claimAIPlaylistSession("token", "夜间氛围", nil); !ok {
		t.Fatal("failed to claim preview session")
	}
	if _, ok := app.setAIPlaylistSessionProcessing("token", false); !ok {
		t.Fatal("failed to release preview session")
	}
	updated, ok := app.getAIPlaylistSession("token")
	if !ok || !updated.awaitingInput || updated.processing {
		t.Fatalf("released session should accept text again: %#v, exists=%t", updated, ok)
	}
}

func TestAIPlaylistDeleteAsksBeforeRemovingThePlaylist(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 9, Chat: &tb.Chat{ID: 10}}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", userID: 20, chatID: 10, message: message,
		target:    aiPlaylist{ID: "playlist-1", Name: "[AI]中国风", Description: "国风歌单", SongCount: 74},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register session")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"delete_yes", "token"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	session, ok := app.getAIPlaylistSession("token")
	if !ok || session.confirmingDelete || session.processing || session.target.ID != "playlist-1" {
		t.Fatalf("confirm must come before deletion: %#v", session)
	}

	ctx.args = []string{"delete", "token"}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	session, ok = app.getAIPlaylistSession("token")
	if !ok || !session.confirmingDelete || session.processing || session.awaitingInput {
		t.Fatalf("delete should wait for confirmation: %#v", session)
	}
	card, _ := ctx.edited.(string)
	if !strings.Contains(card, "会从 Navidrome 删掉这张歌单") || !strings.Contains(card, "歌还在曲库里") || !strings.Contains(card, "[AI]中国风") {
		t.Fatalf("confirm card = %q", card)
	}
	markup := aiPlaylistSessionMarkup(session)
	var labels []string
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			labels = append(labels, button.Text)
		}
	}
	if strings.Join(labels, ",") != "确认删除,返回" {
		t.Fatalf("confirm controls = %#v", labels)
	}
	assertTelegramButtons(t, markup)

	ctx.args = []string{"delete_no", "token"}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	session, ok = app.getAIPlaylistSession("token")
	if !ok || session.confirmingDelete || !session.awaitingInput || session.target.ID != "playlist-1" {
		t.Fatalf("return should restore the playlist card: %#v", session)
	}

	ctx.args = []string{"delete", "token"}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	ctx.args = []string{"delete_yes", "token"}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		session, ok = app.getAIPlaylistSession("token")
		if ok && !session.processing && session.confirmingDelete && strings.Contains(session.notice, "ai.enable") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delete should report the configuration failure and keep the playlist: %#v exists=%t", session, ok)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if session.target.ID != "playlist-1" {
		t.Fatalf("failed delete changed the target: %#v", session)
	}
}

func TestAIPlaylistDeleteRejectsOrdinaryPlaylists(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 11, Chat: &tb.Chat{ID: 10}}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "token", userID: 20, chatID: 10, message: message,
		playlists: []aiPlaylist{{ID: "playlist-1", Name: "中文"}},
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register session")
	}
	if _, ok := app.selectAIPlaylistTarget("token", aiPlaylist{ID: "playlist-1", Name: "中文"}); !ok {
		t.Fatal("failed to select playlist")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"delete", "token"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(ctx); err != nil {
		t.Fatal(err)
	}
	session, ok := app.getAIPlaylistSession("token")
	if !ok || session.confirmingDelete || session.target.Name != "中文" {
		t.Fatalf("ordinary playlist must not enter delete confirmation: %#v", session)
	}
}

func TestForgetDeletedAIPlaylistStateDropsResumeAndMatchingIntent(t *testing.T) {
	store, err := openAIPlaylistResumeStore(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	if err := store.Create(ctx, aiPlaylistResumePlan{
		PlaylistID: "playlist1", Description: "国风", SongIDs: []string{"song1"}, Intro: "夜间",
	}); err != nil {
		t.Fatal(err)
	}
	matching := aiPlaylistCreateIntent{
		OperationID: "operation1", Name: "[AI] 中国风", Description: "国风",
		Marker: "gymdl-ai-playlist-create:operation1", SongIDs: []string{"song1"}, Intro: "夜间",
		PlaylistID: "playlist1",
	}
	other := matching
	other.OperationID = "operation2"
	other.Marker = "gymdl-ai-playlist-create:operation2"
	other.PlaylistID = ""
	if err := store.CreateIntent(ctx, matching); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateIntent(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := forgetDeletedAIPlaylistState(ctx, store, "playlist1"); err != nil {
		t.Fatal(err)
	}
	plan, err := store.Load(ctx, "playlist1")
	if err != nil || plan != nil {
		t.Fatalf("resume plan remains: %#v err=%v", plan, err)
	}
	gone, err := store.LoadIntent(ctx, "operation1")
	if err != nil || gone != nil {
		t.Fatalf("matching intent remains: %#v err=%v", gone, err)
	}
	kept, err := store.LoadIntent(ctx, "operation2")
	if err != nil || kept == nil {
		t.Fatalf("unrelated intent = %#v err=%v", kept, err)
	}
}

type aiPlaylistTextTestContext struct {
	aiPlaylistInteractionTestContext
	text string
}

func (c *aiPlaylistTextTestContext) Text() string { return c.text }

func TestAIPlaylistSeedTextOffersLibraryChoicesWithoutGenerating(t *testing.T) {
	logger = zap.NewNop()
	app := &BotApp{}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Files: []web.FileEntry{
		{Name: "周杰伦 - 晴天.flac", Artist: "周杰伦", Album: "叶惠美", Path: "sunny.flac", Size: 1000, Ext: ".flac"},
		{Name: "周杰伦 - 七里香.flac", Artist: "周杰伦", Album: "七里香", Path: "jasmine.flac", Size: 1000, Ext: ".flac"},
	}}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	token := strings.Repeat("c", 32)
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: token, userID: 20, chatID: 10, message: message,
		target:       aiPlaylist{ID: "playlist-1", Name: "[AI] 夜间"},
		awaitingSeed: true, awaitingInput: true, request: "夜里",
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register session")
	}
	ctx := &aiPlaylistTextTestContext{
		aiPlaylistInteractionTestContext: aiPlaylistInteractionTestContext{sender: &tb.User{ID: 20}, chat: message.Chat},
		text:                             "周杰伦",
	}
	handled, err := app.handleAIPlaylistText(ctx)
	if err != nil || !handled {
		t.Fatalf("handled=%t err=%v", handled, err)
	}
	session, ok := app.getAIPlaylistSession(token)
	if !ok || session.processing || !session.awaitingSeed || session.request != "夜里" {
		t.Fatalf("seed text started generation: %#v", session)
	}
	if session.seedRequest != "像这首歌 周杰伦\n夜里" || len(session.seedChoices) != 2 || session.seedMore {
		t.Fatalf("seed search = %#v request=%q", session.seedChoices, session.seedRequest)
	}
	if session.seedChoices[1].Title != "七里香" || session.seedChoices[1].Artist != "周杰伦" {
		t.Fatalf("second choice = %#v", session.seedChoices[1])
	}
	markup := aiPlaylistSessionMarkup(session)
	assertTelegramButtons(t, markup)
	labels := aiPlaylistButtonLabels(markup)
	if labels[0] != "晴天 · 周杰伦 · 叶惠美" || labels[1] != "七里香 · 周杰伦 · 七里香" || labels[2] != "刷新候选" || labels[3] != "仍按这段文字继续" {
		t.Fatalf("seed menu = %#v", labels)
	}
	if strings.Contains(formatAIPlaylistSession(session), "提取伴奏") || !strings.Contains(formatAIPlaylistSession(session), "选择歌曲版本。") {
		t.Fatalf("seed card = %q", formatAIPlaylistSession(session))
	}

	pick := &aiPlaylistInteractionTestContext{
		args: []string{"seed_pick", token, "1"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(pick); err != nil {
		t.Fatal(err)
	}
	waitForAIPlaylistIdle(t, app, token)
	picked, ok := app.getAIPlaylistSession(token)
	if !ok || picked.request != "像这首歌 七里香 - 周杰伦\n夜里" || len(picked.seedChoices) != 0 {
		t.Fatalf("picked seed = request %q choices %#v", picked.request, picked.seedChoices)
	}
}

func TestAIPlaylistSeedWithoutMatchKeepsTypedRequest(t *testing.T) {
	logger = zap.NewNop()
	app := &BotApp{}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Files: []web.FileEntry{
		{Name: "周杰伦 - 晴天.flac", Artist: "周杰伦", Album: "叶惠美", Path: "sunny.flac", Size: 1000, Ext: ".flac"},
	}}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	token := strings.Repeat("d", 32)
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: token, userID: 20, chatID: 10, message: message,
		target:       aiPlaylist{ID: "playlist-1", Name: "[AI] 夜间"},
		awaitingSeed: true, awaitingInput: true,
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register session")
	}
	ctx := &aiPlaylistTextTestContext{
		aiPlaylistInteractionTestContext: aiPlaylistInteractionTestContext{sender: &tb.User{ID: 20}, chat: message.Chat},
		text:                             "不存在的歌 - 某歌手",
	}
	if _, err := app.handleAIPlaylistText(ctx); err != nil {
		t.Fatal(err)
	}
	session, _ := app.getAIPlaylistSession(token)
	if session.processing || !session.awaitingSeed || len(session.seedChoices) != 0 || !strings.Contains(session.notice, "曲库没有匹配") {
		t.Fatalf("empty search = %#v", session)
	}
	if session.seedRequest != "像这首歌 不存在的歌 - 某歌手" {
		t.Fatalf("typed request = %q", session.seedRequest)
	}
	continueCtx := &aiPlaylistInteractionTestContext{
		args: []string{"seed_text", token}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(continueCtx); err != nil {
		t.Fatal(err)
	}
	waitForAIPlaylistIdle(t, app, token)
	continued, _ := app.getAIPlaylistSession(token)
	if continued.request != session.seedRequest {
		t.Fatalf("continued request = %q, want %q", continued.request, session.seedRequest)
	}
}

func TestAIPlaylistSeedLibraryFailureStillAllowsTypedContinuation(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	token := strings.Repeat("e", 32)
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: token, userID: 20, chatID: 10, message: message,
		target:       aiPlaylist{ID: "playlist-1", Name: "[AI] 夜间"},
		awaitingSeed: true, awaitingInput: true,
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register session")
	}
	ctx := &aiPlaylistTextTestContext{
		aiPlaylistInteractionTestContext: aiPlaylistInteractionTestContext{sender: &tb.User{ID: 20}, chat: message.Chat},
		text:                             "晴天 - 周杰伦",
	}
	if _, err := app.handleAIPlaylistText(ctx); err != nil {
		t.Fatal(err)
	}
	session, _ := app.getAIPlaylistSession(token)
	if session.processing || session.notice != accompanimentLibraryError || session.seedRequest != "像这首歌 晴天 - 周杰伦" {
		t.Fatalf("library failure = notice %q request %q processing %t", session.notice, session.seedRequest, session.processing)
	}
	markup := aiPlaylistSessionMarkup(session)
	if !slices.Contains(aiPlaylistButtonLabels(markup), "仍按这段文字继续") {
		t.Fatalf("failure menu = %#v", aiPlaylistButtonLabels(markup))
	}
}

func TestAIPlaylistSeedChoiceRejectsStaleOrForeignCallbacks(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10}}
	token := strings.Repeat("f", 32)
	session := pendingAIPlaylistSession{
		token: token, userID: 20, chatID: 10, message: message,
		target:       aiPlaylist{ID: "playlist-1", Name: "[AI] 夜间"},
		awaitingSeed: true, awaitingInput: true,
		seedRequest: "像这首歌 晴天 - 周杰伦",
		seedChoices: []aiPlaylistSeedChoice{{Title: "晴天", Artist: "周杰伦"}},
		expiresAt:   time.Now().Add(time.Minute),
	}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("failed to register session")
	}
	foreign := &aiPlaylistInteractionTestContext{
		args: []string{"seed_pick", token, "0"}, sender: &tb.User{ID: 99},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(foreign); err != nil {
		t.Fatal(err)
	}
	otherCard := &aiPlaylistInteractionTestContext{
		args: []string{"seed_pick", token, "0"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: &tb.Message{ID: 99, Chat: message.Chat}}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(otherCard); err != nil {
		t.Fatal(err)
	}
	stale := &aiPlaylistInteractionTestContext{
		args: []string{"seed_pick", token, "3"}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(stale); err != nil {
		t.Fatal(err)
	}
	current, _ := app.getAIPlaylistSession(token)
	if current.processing || current.request != "" || len(current.seedChoices) != 1 {
		t.Fatalf("rejected callbacks changed the session: %#v", current)
	}
	themes := &aiPlaylistInteractionTestContext{
		args: []string{"themes", token}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAIPlaylistCallback(themes); err != nil {
		t.Fatal(err)
	}
	cleared, _ := app.getAIPlaylistSession(token)
	if cleared.awaitingSeed || cleared.seedRequest != "" || len(cleared.seedChoices) != 0 {
		t.Fatalf("themes did not clear the seed menu: %#v", cleared)
	}
}

func TestAccompanimentPickDoesNotUseAIPlaylistSeedChoices(t *testing.T) {
	app := &BotApp{}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 10, Type: tb.ChatPrivate}}
	token := strings.Repeat("a", 32)
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: token, userID: 20, chatID: 10, message: message,
		target:       aiPlaylist{ID: "playlist-1", Name: "[AI] 夜间"},
		awaitingSeed: true, seedRequest: "像这首歌 晴天",
		seedChoices: []aiPlaylistSeedChoice{{Title: "晴天", Artist: "周杰伦"}},
		expiresAt:   time.Now().Add(time.Minute),
	}) {
		t.Fatal("failed to register session")
	}
	ctx := &aiPlaylistInteractionTestContext{
		args: []string{"pick", token}, sender: &tb.User{ID: 20},
		callback: &tb.Callback{Message: message}, chat: message.Chat,
	}
	if err := app.HandleAccompanimentCallback(ctx); err != nil {
		t.Fatal(err)
	}
	session, _ := app.getAIPlaylistSession(token)
	if session.processing || session.request != "" || len(session.seedChoices) != 1 {
		t.Fatalf("accompaniment pick touched the playlist session: %#v", session)
	}
}

func TestAIPlaylistSeedCallbacksFitTelegramLimit(t *testing.T) {
	session := pendingAIPlaylistSession{
		token: strings.Repeat("a", 32), awaitingSeed: true, seedRequest: "像这首歌 晴天",
		target:   aiPlaylist{ID: "playlist", Name: "[AI] 夜间"},
		seedMore: true,
	}
	for index := 0; index < accompanimentCandidateLimit; index++ {
		session.seedChoices = append(session.seedChoices, aiPlaylistSeedChoice{Title: "晴天", Artist: "周杰伦", Album: "叶惠美"})
	}
	assertTelegramButtons(t, aiPlaylistSessionMarkup(session))
}

func waitForAIPlaylistIdle(t *testing.T, app *BotApp, token string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		session, ok := app.getAIPlaylistSession(token)
		if ok && !session.processing {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("AI playlist generation did not finish")
}
