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
	click(button(done, "查看详情"), 1, 42)
	take("editMessageText", "FLAC")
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
	click(button(failed, "重试"), 1, 42)
	take("editMessageText", "排队中")
}
