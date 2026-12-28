package bot

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
	tb "gopkg.in/telebot.v4"
)

func TestRecommendationCardStateActions(t *testing.T) {
	for _, kind := range []string{"recommend", discovery.TasteCardKind} {
		for _, state := range []string{"", "dismissed", discovery.Queued, discovery.NeedsConfirmation, discovery.Failed, discovery.Completed} {
			t.Run(kind+"/"+state, func(t *testing.T) {
				card := discovery.Card{Kind: kind, Managed: true, Token: "card", Tracks: []discovery.Track{
					{Platform: "netease", CardAction: state, IngestID: "job"},
				}}
				if kind == discovery.TasteCardKind {
					card.Taste = &discovery.TasteCard{Request: discovery.TasteRequest{SeedArtist: "Artist"}}
				}
				_, markup := discoveryRecommendationCard(card, 0)
				labels := buttonTexts(markup)
				settings := "平台设置"
				if kind == discovery.TasteCardKind {
					settings = "偏好设置"
				}
				if !labels["换一首"] || !labels[settings] || labels["更多操作"] || labels["关闭"] || labels["像曲库这首"] || labels["按我的口味"] {
					t.Fatalf("unexpected main actions: %v", buttonRowTexts(markup))
				}
				if labels["入库"] != (state == "") || labels["不再推荐"] != (state == "") {
					t.Fatalf("song actions do not match state %q: %v", state, buttonRowTexts(markup))
				}
				for _, action := range map[string][]string{
					"dismissed": {"恢复推荐"}, discovery.NeedsConfirmation: {"确认入库", "不再处理"},
					discovery.Failed: {"重试"},
				}[state] {
					if !labels[action] {
						t.Fatalf("state %q lost %s", state, action)
					}
				}
			})
		}
	}
}

func TestTasteActionsMenuPreservesSecondaryControls(t *testing.T) {
	card := discovery.Card{
		Token: "taste", Kind: discovery.TasteCardKind, Managed: true,
		Tracks: []discovery.Track{{Platform: "qq", ID: "1"}},
		Taste:  &discovery.TasteCard{Request: discovery.TasteRequest{Platform: "qq"}},
	}
	markup := tasteActionsMarkup(card, 0)
	if got, want := buttonRowTexts(markup), [][]string{{"不再推荐", "偏好设置"}, {"返回歌曲卡片"}}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("taste actions = %v, want %v", got, want)
	}
	assertTelegramButtons(t, markup)
}

func TestRecoveryMenusKeepAlternatePlatformWithinSixButtons(t *testing.T) {
	rediscover := discovery.Card{
		Token: "rediscover", Kind: "recommend", Managed: true, FindPlatform: "netease", Notice: "未找到歌曲",
		Tracks: []discovery.Track{{Platform: "netease", CardAction: discovery.Failed, IngestID: "job"}},
	}
	rediscoverLabels := buttonTexts(rediscoverActionsMarkup(rediscover, 0))
	for _, label := range []string{"换平台", "不再处理", "平台设置"} {
		if !rediscoverLabels[label] {
			t.Errorf("rediscover recovery menu lost %q: %v", label, rediscoverLabels)
		}
	}
	taste := rediscover
	taste.Kind = discovery.TasteCardKind
	taste.Taste = &discovery.TasteCard{Notice: "未找到歌曲", Request: discovery.TasteRequest{Platform: "netease"}}
	tasteLabels := buttonTexts(tasteActionsMarkup(taste, 0))
	for _, label := range []string{"换平台", "不再处理", "偏好设置"} {
		if !tasteLabels[label] {
			t.Errorf("taste recovery menu lost %q: %v", label, tasteLabels)
		}
	}
	for name, labels := range map[string]map[string]bool{"rediscover": rediscoverLabels, "taste": tasteLabels} {
		if len(labels) > 6 {
			t.Errorf("%s recovery menu has %d actions: %v", name, len(labels), labels)
		}
	}
}

func TestFavoriteBatchSongCardOmitsFavoritesShortcut(t *testing.T) {
	card := discovery.Card{
		Kind: discovery.FavoriteBatchKind, Managed: true, Token: "batch",
		Tracks: []discovery.Track{{Platform: "qq", ID: "1", CardAction: discovery.Completed}},
	}
	_, markup := discoveryRecommendationCard(card, 0)
	labels := buttonTexts(markup)
	if labels["查看详情"] || labels["收藏同步"] {
		t.Fatalf("favorite batch buttons = %v", buttonRowTexts(markup))
	}
}

func TestRecommendationEmptyRecoveryActions(t *testing.T) {
	for _, managed := range []bool{false, true} {
		for _, kind := range []string{"recommend", discovery.TasteCardKind} {
			card := discovery.Card{Kind: kind, Managed: managed, Token: "card", FindPlatform: "netease", Notice: "Not found"}
			if kind == discovery.TasteCardKind {
				card.Taste = &discovery.TasteCard{Notice: "Not found", Request: discovery.TasteRequest{Platform: "netease"}}
			}
			_, markup := discoveryRecommendationCard(card, 0)
			rows := buttonRowTexts(markup)
			moreLabel := "平台设置"
			if kind == discovery.TasteCardKind {
				moreLabel = "偏好设置"
			}
			if len(rows) != 1 || fmt.Sprint(rows[0]) != fmt.Sprintf("[再找一次 %s]", moreLabel) {
				t.Fatalf("empty %s managed=%t lost recovery actions: %v", kind, managed, rows)
			}
		}
	}
}

func TestRediscoverSettingsShowPlatformsDirectly(t *testing.T) {
	for _, variant := range []string{"managed", "empty", "legacy"} {
		t.Run(variant, func(t *testing.T) {
			store, err := discovery.Open(filepath.Join(t.TempDir(), "close.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			ctx := t.Context()
			track := discovery.Track{Platform: "netease", ID: "1", Title: "Song", Artist: "Artist"}
			jobID, err := store.Enqueue(ctx, 1, 1, track)
			if err != nil {
				t.Fatal(err)
			}
			track.CardAction, track.IngestID = discovery.Queued, jobID
			card := discovery.Card{User: 1, Chat: 1, MessageID: 42, Kind: "recommend", Managed: variant != "legacy", Tracks: []discovery.Track{track}}
			if variant == "empty" {
				card.Tracks = nil
			}
			card, err = store.SaveCard(ctx, card)
			if err != nil {
				t.Fatal(err)
			}
			responses := 0
			var edits []string
			var editedMarkup string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "answerCallbackQuery") {
					responses++
					fmt.Fprint(w, `{"ok":true,"result":true}`)
					return
				}
				var data struct {
					Text   string `json:"text"`
					Markup string `json:"reply_markup"`
				}
				if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
					t.Error(err)
				}
				edits = append(edits, data.Text)
				editedMarkup = data.Markup
				fmt.Fprint(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":1,"type":"private"}}}`)
			}))
			defer server.Close()
			bot, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, Token: "1:test", URL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			app := &BotApp{bot: bot, cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"1", "2"}}}, discovery: &discovery.Service{Store: store}}
			bot.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
			click := func(data string, user, chat int64, message int) {
				bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "cb", Data: data, Sender: &tb.User{ID: user}, Message: &tb.Message{ID: message, Chat: &tb.Chat{ID: chat, Type: tb.ChatPrivate}}}})
			}
			click("\fdiscovery|rediscover_settings|"+card.Token, 1, 1, 42)
			if len(edits) != 1 {
				t.Fatal("settings did not open")
			}
			markupOf := func() tb.ReplyMarkup {
				t.Helper()
				var markup tb.ReplyMarkup
				if err := json.Unmarshal([]byte(editedMarkup), &markup); err != nil {
					t.Fatal(err)
				}
				return markup
			}
			find := func(markup tb.ReplyMarkup, label string) string {
				t.Helper()
				for _, row := range markup.InlineKeyboard {
					for _, button := range row {
						if button.Text == label {
							if len(button.Data) > 64 {
								t.Fatal("callback exceeds Telegram limit")
							}
							return button.Data
						}
					}
				}
				t.Fatalf("missing %q in settings keyboard", label)
				return ""
			}
			markup := markupOf()
			if count := len(buttonTexts(&markup)); count > 6 {
				t.Fatalf("platform picker has %d buttons", count)
			}
			find(markup, "YouTube")
			click(find(markup, "返回歌曲卡片"), 1, 1, 42)
			if len(edits) != 2 {
				t.Fatalf("return from settings failed: %v", edits)
			}
			saved, err := store.Card(ctx, card.Token, 1, 1)
			if err != nil || saved.View == "closed" || (variant == "managed" && saved.View != "") {
				t.Fatalf("return did not preserve the song card: %+v %v", saved, err)
			}
			if responses != 2 || len(edits) != 2 {
				t.Fatalf("callbacks were not acknowledged: responses=%d edits=%d", responses, len(edits))
			}
			job, err := store.Job(ctx, jobID)
			if err != nil || job.State != discovery.Queued {
				t.Fatalf("closing cancelled the queued job: %+v %v", job, err)
			}
		})
	}
}

type downloadRoutingBot struct {
	tb.API
	sent []string
	err  error
}

func (b *downloadRoutingBot) Send(_ tb.Recipient, what interface{}, _ ...interface{}) (*tb.Message, error) {
	b.sent = append(b.sent, fmt.Sprint(what))
	return nil, b.err
}

type downloadRoutingContext struct {
	playlistDescTextContext
	bot tb.API
}

func (c *downloadRoutingContext) Bot() tb.API { return c.bot }

func TestSongLinkBypassesPlaylistInput(t *testing.T) {
	for _, editDescription := range []bool{false, true} {
		t.Run(fmt.Sprint(editDescription), func(t *testing.T) {
			app := &BotApp{cfg: &config.Config{AdditionalConfig: &config.AdditionalConfig{}}}
			chat := &tb.Chat{ID: 7, Type: tb.ChatPrivate}
			if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
				token: "ai", userID: 7, chatID: 7, awaitingInput: true, expiresAt: time.Now().Add(time.Minute),
			}) {
				t.Fatal("could not register playlist session")
			}
			if editDescription {
				store, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "catalog.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				app.playlistCatalog = store
				app.savePlaylistDesc(pendingPlaylistDesc{
					token: "desc", userID: 7, chatID: 7, editingID: "playlist", expiresAt: time.Now().Add(time.Minute),
				})
			}
			offline := errors.New("offline test transport")
			bot := &downloadRoutingBot{err: offline}
			c := &downloadRoutingContext{bot: bot, playlistDescTextContext: playlistDescTextContext{
				text: "https://music.163.com/song?id=123", sender: &tb.User{ID: 7}, chat: chat,
			}}
			err := app.HandleText(c)
			if !errors.Is(err, offline) || len(bot.sent) == 0 || !strings.Contains(bot.sent[len(bot.sent)-1], "正在识别链接") {
				t.Fatalf("link did not reach download: sent=%v err=%v", bot.sent, err)
			}
			if session, ok := app.getAIPlaylistSession("ai"); !ok || !session.awaitingInput || session.processing {
				t.Fatal("download changed AI playlist input state")
			}
			if _, awaiting := app.playlistDescAwaiting(7, 7); awaiting {
				t.Fatal("download left description editor capturing input")
			}
		})
	}
}

func TestFavoriteBatchKeepsOneSilentMessageAcrossRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "discovery.db")
	store, err := discovery.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	type request struct {
		method string
		data   map[string]json.RawMessage
	}
	requests := make(chan request, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			t.Error(err)
		}
		method := filepath.Base(r.URL.Path)
		requests <- request{method, data}
		if method == "answerCallbackQuery" {
			fmt.Fprint(w, `{"ok":true,"result":true}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":1,"type":"private"}}}`)
	}))
	defer server.Close()
	bot, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, Token: "1:test", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"1", "2"}}, PlaylistOrganizer: &config.PlaylistOrganizerConfig{WebAppURL: "https://webapp.example.com"}}
	app := &BotApp{bot: bot, cfg: cfg, discovery: &discovery.Service{Store: store}}
	bot.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
	var batch []discovery.FreshFavorite
	for i, title := range []string{"第一首", "第二首"} {
		id := fmt.Sprint(i + 100)
		track := discovery.Track{Platform: "netease", ID: id, Title: title, Artist: "艺人", URL: "https://music.163.com/song?id=" + id, InlineResult: true}
		jobID, err := store.Enqueue(ctx, 1, 1, track)
		if err != nil {
			t.Fatal(err)
		}
		batch = append(batch, discovery.FreshFavorite{User: 1, Chat: 1, Track: track, JobID: jobID})
	}
	take := func(method, title string) request {
		t.Helper()
		select {
		case r := <-requests:
			if r.method != method || !strings.Contains(string(r.data["text"]), title) {
				t.Fatalf("unexpected request: %+v", r)
			}
			if method == "editMessageText" && string(r.data["message_id"]) != `"42"` {
				t.Fatalf("edited a different message: %s", r.data["message_id"])
			}
			return r
		case <-time.After(time.Second):
			t.Fatalf("missing %s request", method)
			return request{}
		}
	}
	button := func(r request, label string) string {
		t.Helper()
		var encoded string
		var markup tb.ReplyMarkup
		if err := json.Unmarshal(r.data["reply_markup"], &encoded); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(encoded), &markup); err != nil {
			t.Fatal(err)
		}
		for _, row := range markup.InlineKeyboard {
			for _, item := range row {
				if item.Text == label {
					if n := len(item.Data); n == 0 || n > 64 {
						t.Fatalf("invalid callback length: %d", n)
					}
					return item.Data
				}
			}
		}
		t.Fatalf("missing button %q", label)
		return ""
	}
	labels := func(r request) map[string]bool {
		t.Helper()
		var encoded string
		var markup tb.ReplyMarkup
		if err := json.Unmarshal(r.data["reply_markup"], &encoded); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(encoded), &markup); err != nil {
			t.Fatal(err)
		}
		return buttonTexts(&markup)
	}
	click := func(data string, user int64, message int) {
		t.Helper()
		bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "cb", Data: data, Sender: &tb.User{ID: user},
			Message: &tb.Message{ID: message, Chat: &tb.Chat{ID: user, Type: tb.ChatPrivate}}}})
		take("answerCallbackQuery", "")
	}
	if err := app.sendFavoriteBatch(batch); err != nil {
		t.Fatal(err)
	}
	first := take("sendMessage", "第一首")
	if string(first.data["disable_notification"]) != "true" || strings.Contains(string(first.data["text"]), "第 1 / 2 首") {
		t.Fatal("expected one silent batch without a page count")
	}
	hold := button(first, "先别下载")
	click(hold, 2, 42)
	click(hold, 1, 43)
	click(button(first, "下一首"), 1, 42)
	second := take("editMessageText", "第二首")
	click(hold, 1, 42)
	if job, err := store.Job(ctx, batch[0].JobID); err != nil || job.State != discovery.Queued {
		t.Fatalf("stale callback changed job: %+v, %v", job, err)
	}
	job, err := store.Job(ctx, batch[0].JobID)
	if err != nil {
		t.Fatal(err)
	}
	job.File = &discovery.IngestedFile{Path: "first.flac", Extension: "flac", Bitrate: "900"}
	if err := store.Finish(ctx, job, discovery.PendingUpload, "", "", 0); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = discovery.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app = &BotApp{bot: bot, cfg: cfg, discovery: &discovery.Service{Store: store}}
	bot.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
	app.refreshSongCards(ctx)
	take("editMessageText", "第二首")
	click(button(second, "上一首"), 1, 42)
	pending := take("editMessageText", "待上传或曲库确认")
	if !strings.Contains(string(pending.data["link_preview_options"]), "id=100") {
		t.Fatalf("preview did not follow the page: %s", pending.data["link_preview_options"])
	}
	if err := store.Finish(ctx, job, discovery.Completed, "", "", 0); err != nil {
		t.Fatal(err)
	}
	app.refreshSongCards(ctx)
	done := take("editMessageText", "已入库")
	var doneText string
	if err := json.Unmarshal(done.data["text"], &doneText); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doneText, "音质：FLAC · 900 kbps") || strings.Contains(doneText, "🎧 音质：") || strings.Contains(doneText, "<b>音质：") || labels(done)["查看详情"] {
		t.Fatalf("completed favorite card should show plain quality inline without an icon or details button: %s", done.data["text"])
	}
	if err := app.sendDiscoveryIngested(job); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-requests:
		t.Fatalf("unexpected extra notification: %s", r.method)
	default:
	}
	if err := store.Finish(ctx, job, discovery.Failed, "上游暂时不可用", "", 0); err != nil {
		t.Fatal(err)
	}
	app.refreshSongCards(ctx)
	failed := take("editMessageText", "入库失败")
	if !strings.Contains(string(failed.data["text"]), "上游暂时不可用") || labels(failed)["查看详情"] {
		t.Fatalf("failure reason should be inline without a details button: %s", failed.data["text"])
	}
	click(button(failed, "下一首"), 1, 42)
	second = take("editMessageText", "第二首")
	click(button(second, "上一首"), 1, 42)
	failed = take("editMessageText", "入库失败")
	click(button(failed, "重试"), 1, 42)
	take("editMessageText", "排队中")
	if err := store.Finish(ctx, job, discovery.NeedsConfirmation, "同版本需要确认", "", 0); err != nil {
		t.Fatal(err)
	}
	app.refreshSongCards(ctx)
	confirm := take("editMessageText", "待确认")

	approve := button(confirm, "确认入库")
	click(approve, 1, 42)
	take("editMessageText", "排队中")
	click(approve, 1, 42)
	take("editMessageText", "排队中")
	if jobs, err := store.Jobs(ctx, 1, false); err != nil || len(jobs) != 2 {
		t.Fatalf("repeated approval created another job: %v %v", jobs, err)
	}
}
