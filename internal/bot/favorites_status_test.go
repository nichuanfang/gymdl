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
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/discovery"
	tb "gopkg.in/telebot.v4"
)

type favoritesStatusLibrary struct{ checks int }

func (l *favoritesStatusLibrary) Contains(context.Context, discovery.Track) (bool, error) {
	l.checks++
	return false, nil
}

func TestFavoritesAndStatusNavigationThroughTelebot(t *testing.T) {
	store, err := discovery.Open(filepath.Join(t.TempDir(), "navigation.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	if _, _, err := store.Apply(ctx, 1, 1, discovery.Snapshot{Platform: "netease", Account: "account", Complete: true}, true); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{discovery.NeedsConfirmation, discovery.Failed, discovery.PendingUpload} {
		track := discovery.Track{Platform: "netease", ID: state, Title: state, Artist: "Artist", Verified: true}
		id, err := store.Enqueue(ctx, 1, 1, track)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Finish(ctx, discovery.Job{ID: id, Track: track}, state, "", "", 0); err != nil {
			t.Fatal(err)
		}
	}
	type request struct {
		Text      string `json:"text"`
		Markup    string `json:"reply_markup"`
		MessageID string `json:"message_id"`
		Method    string
	}
	requests := make(chan request, 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data request
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			t.Error(err)
		}
		data.Method = filepath.Base(r.URL.Path)
		requests <- data
		w.Header().Set("Content-Type", "application/json")
		if data.Method == "answerCallbackQuery" {
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		} else {
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":1,"type":"private"}}}`)
		}
	}))
	defer server.Close()
	bot, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, Token: "1:test", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	library := &favoritesStatusLibrary{}
	app := &BotApp{bot: bot, cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"1", "2"}}},
		discovery: &discovery.Service{Store: store, Enabled: true, Library: library, Provider: snapshotOnlyProvider{
			fetch: func(context.Context, string) (discovery.Snapshot, error) {
				t.Error("navigation or refresh fetched external favorites")
				return discovery.Snapshot{}, nil
			},
		}}}
	bot.Handle("/status", app.StatusCommand)
	bot.Handle(&serviceStatusEndpoint, app.HandleServiceStatusCallback)
	bot.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
	read := func(method string) request {
		t.Helper()
		select {
		case data := <-requests:
			if data.Method != method {
				t.Fatalf("API method = %s, want %s", data.Method, method)
			}
			return data
		case <-time.After(time.Second):
			t.Fatalf("no %s response", method)
			return request{}
		}
	}
	markupOf := func(data request) *tb.ReplyMarkup {
		t.Helper()
		var markup tb.ReplyMarkup
		if err := json.Unmarshal([]byte(data.Markup), &markup); err != nil {
			t.Fatal(err)
		}
		return &markup
	}
	button := func(data request, label string) string {
		t.Helper()
		for _, row := range markupOf(data).InlineKeyboard {
			for _, btn := range row {
				if len(btn.Data) > 64 {
					t.Fatal("callback exceeds Telegram limit")
				}
				if btn.Text == label {
					return btn.Data
				}
			}
		}
		t.Fatalf("missing button %q in %s", label, data.Markup)
		return ""
	}
	click := func(data string, user, chat int64) {
		bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "cb", Data: data, Sender: &tb.User{ID: user}, Message: &tb.Message{ID: 42, Chat: &tb.Chat{ID: chat, Type: tb.ChatPrivate}}}})
		read("answerCallbackQuery")
	}
	clickCard := func(data request, label string) request {
		t.Helper()
		click(button(data, label), 1, 1)
		updated := read("editMessageText")
		if updated.MessageID != "42" {
			t.Fatal("navigation did not update the original card")
		}
		return updated
	}
	bot.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 7, Text: "/status", Sender: &tb.User{ID: 1}, Chat: &tb.Chat{ID: 1, Type: tb.ChatPrivate}}})
	status := read("sendMessage")
	if got := buttonRowTexts(markupOf(status)); fmt.Sprint(got) != "[[刷新状态 收藏同步] [处理待确认 · 1 查看入库异常 · 1]]" {
		t.Fatalf("status rows = %v", got)
	}
	if strings.Index(status.Text, "入库：") > strings.Index(status.Text, "失败：") {
		t.Fatal("pending work should precede failure history")
	}
	refresh := button(status, "刷新状态")
	click(refresh, 2, 1)
	click(refresh, 1, 2)
	select {
	case data := <-requests:
		t.Fatalf("wrong owner or chat edited the card: %+v", data)
	default:
	}
	status = clickCard(status, "刷新状态")
	status = clickCard(status, "刷新状态")
	pending := clickCard(status, "处理待确认 · 1")
	if !strings.Contains(pending.Text, "需要确认") {
		t.Fatalf("pending shortcut = %s", pending.Text)
	}
	failed := clickCard(status, "查看入库异常 · 1")
	if !strings.Contains(failed.Text, "入库异常") {
		t.Fatalf("failed shortcut = %s", failed.Text)
	}
	favorites := clickCard(status, "收藏同步")
	if got := buttonRowTexts(markupOf(favorites)); fmt.Sprint(got) != "[[同步全部 刷新状态] [处理待确认 · 1] [更多]]" {
		t.Fatalf("favorites rows = %v", got)
	}
	favorites = clickCard(favorites, "刷新状态")
	more := clickCard(favorites, "更多")
	if got := buttonRowTexts(markupOf(more)); fmt.Sprint(got) != "[[平台设置] [队列处理] [返回收藏同步]]" {
		t.Fatalf("favorites more rows = %v", got)
	}
	favorites = clickCard(more, "返回收藏同步")
	more = clickCard(favorites, "更多")
	queue := clickCard(more, "队列处理")
	if got := buttonRowTexts(markupOf(queue)); fmt.Sprint(got) != "[[处理待确认 · 1] [异常处理 · 1] [查看待上传 · 1] [返回收藏同步]]" {
		t.Fatalf("favorites queue rows = %v", got)
	}
	failures := clickCard(queue, "异常处理 · 1")
	if got := buttonRowTexts(markupOf(failures)); fmt.Sprint(got) != "[[查看异常] [重试全部异常] [返回队列处理]]" {
		t.Fatalf("failure actions = %v", got)
	}
	queue = clickCard(failures, "返回队列处理")
	pendingUpload := clickCard(queue, "查看待上传 · 1")
	if !strings.Contains(pendingUpload.Text, "待上传") {
		t.Fatalf("pending upload card = %s", pendingUpload.Text)
	}
	favorites = clickCard(pendingUpload, "返回收藏")
	more = clickCard(favorites, "更多")
	settings := clickCard(more, "平台设置")
	if got := buttonRowTexts(markupOf(settings)); fmt.Sprint(got) != "[[网易云] [QQ 音乐 · 未绑定] [YouTube · 未绑定] [返回收藏同步]]" {
		t.Fatalf("platform picker rows = %v", got)
	}
	settings = clickCard(settings, "网易云")
	if got := buttonRowTexts(markupOf(settings)); fmt.Sprint(got) != "[[同步网易云 暂停网易云 重新绑定] [返回平台设置]]" {
		t.Fatalf("platform actions = %v", got)
	}
	settings = clickCard(settings, "暂停网易云")
	if !buttonTexts(markupOf(settings))["恢复网易云"] || buttonTexts(markupOf(settings))["同步网易云"] {
		t.Fatal("paused platform still offers synchronization")
	}
	settings = clickCard(settings, "返回平台设置")
	favorites = clickCard(settings, "返回收藏同步")
	if buttonTexts(markupOf(favorites))["同步全部"] {
		t.Fatal("all-paused platforms still offer sync-all")
	}
	if library.checks != 0 {
		t.Fatal("refresh or navigation reconciled the library")
	}
	jobs, err := store.Jobs(ctx, 1, false)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("navigation changed jobs: %v %v", jobs, err)
	}
	var states []string
	for _, job := range jobs {
		states = append(states, job.State)
	}
	slices.Sort(states)
	if fmt.Sprint(states) != "[failed needs_confirmation pending_upload]" {
		t.Fatalf("navigation changed job states: %v", states)
	}
	app.discovery = nil
	status = clickCard(status, "刷新状态")
	if got := buttonRowTexts(markupOf(status)); fmt.Sprint(got) != "[[刷新状态]]" {
		t.Fatalf("unavailable discovery still offers shortcuts: %v", got)
	}
}
