package bot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"go.uber.org/zap"
	tb "gopkg.in/telebot.v4"
)

func TestAIClearCancelsActiveAndQueuedTurnsBeforeStartingFresh(t *testing.T) {
	started := make(chan struct{})
	var mu sync.Mutex
	var userPrompts []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []aichat.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		last := request.Messages[len(request.Messages)-1].Content
		mu.Lock()
		userPrompts = append(userPrompts, last)
		mu.Unlock()
		if last == "old" {
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("clear did not cancel the provider request")
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"新对话"}}]}`)
	}))
	defer model.Close()
	api, _ := maintTestBot(t)
	store, err := aichat.OpenStore(filepath.Join(t.TempDir(), "chat.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app := &BotApp{aiStore: store, cfg: &config.Config{AI: &config.AIConfig{Enable: true, BaseUrl: model.URL, Model: "m", ApiKey: "test-key"}}}
	done := make(chan error, 2)
	go func() { done <- app.runAITurn(maintContext(api, 7), "old") }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first AI request did not start")
	}
	go func() { done <- app.runAITurn(maintContext(api, 7), "queued") }()
	waitForAITurnLockRefs(t, app, 7, 2)
	cleared := make(chan error, 1)
	go func() { cleared <- app.AIClearCommand(maintContext(api, 7)) }()
	select {
	case err := <-cleared:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("clear waited for the model instead of cancelling it")
	}
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("cancelled turn did not exit")
		}
	}
	if err := app.runAITurn(maintContext(api, 7), "fresh"); err != nil {
		t.Fatal(err)
	}
	history, err := store.History(7, 7, 20)
	if err != nil || len(history) != 2 || history[0].Content != "fresh" {
		t.Fatalf("old context returned after clear: %+v, %v", history, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(userPrompts, ",") != "old,fresh" {
		t.Fatalf("cancelled queued turn reached the provider: %v", userPrompts)
	}
}

func TestAIChatContinuesWithIdlePlaylistAndAfterClear(t *testing.T) {
	const chatID = int64(7)
	previousLogger := logger
	logger = zap.NewNop()
	t.Cleanup(func() { logger = previousLogger })
	var telegram, prompts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/chat/completions":
			var request struct {
				Messages []aichat.Message `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			for _, message := range request.Messages {
				if message.Role == "user" {
					prompts = append(prompts, message.Content)
				}
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"可以继续聊天。"}}]}`)
		case "/bot1:test/sendMessage", "/bot1:test/editMessageText", "/bot1:test/answerCallbackQuery":
			var fields map[string]any
			if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
				t.Error(err)
			}
			if note, ok := fields["text"].(string); ok {
				telegram = append(telegram, note)
			}
			if strings.HasSuffix(r.URL.Path, "/answerCallbackQuery") {
				_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
				return
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":7,"type":"private"}}}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api, err := tb.NewBot(tb.Settings{
		Offline: true, Synchronous: true, URL: server.URL, Token: "1:test",
		OnError: func(err error, _ tb.Context) { t.Errorf("Telegram handler: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := aichat.OpenStore(filepath.Join(t.TempDir(), "ai.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app := &BotApp{
		bot: api, aiStore: store,
		cfg: &config.Config{
			AI:       &config.AIConfig{Enable: true, ApiKey: "test-key", Model: "test-model", BaseUrl: server.URL},
			Telegram: &config.TelegramConfig{AllowedUsers: []string{"7", "8"}},
		},
	}
	app.registerHandlers()
	user := &tb.User{ID: chatID}
	chat := &tb.Chat{ID: chatID, Type: tb.ChatPrivate}
	message := func(id int, text string) {
		api.ProcessUpdate(tb.Update{Message: &tb.Message{ID: id, Text: text, Chat: chat, Sender: user}})
	}
	message(1, "/mode ai")
	card := &tb.Message{ID: 55, Chat: chat}
	session := pendingAIPlaylistSession{token: "menu", userID: chatID, chatID: chatID, message: card, expiresAt: time.Now().Add(time.Minute)}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("could not register playlist menu")
	}
	message(2, "真是")
	if len(prompts) != 1 || prompts[0] != "真是" {
		t.Fatalf("idle playlist menu intercepted chat: %v; Telegram: %v", prompts, telegram)
	}
	for i, command := range []string{"/clear", "/new"} {
		before := len(telegram)
		message(3+i, command)
		replies := telegram[before:]
		if len(replies) == 0 || replies[len(replies)-1] != "✅ 上下文已清空" {
			t.Fatalf("%s reply = %v", command, replies)
		}
		for _, reply := range replies {
			if strings.Contains(reply, "上下文已清空") && reply != "✅ 上下文已清空" || strings.Contains(reply, "正在清空") {
				t.Fatalf("%s emitted extra reset text: %q", command, reply)
			}
		}
	}
	if app.hasAIPlaylistSessionForChat(chatID) {
		t.Fatal("clear left the playlist menu open")
	}
	api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "stale", Sender: user, Message: card, Data: "\fai_playlist|new|menu"}})
	message(5, "你的")
	if len(prompts) != 2 || prompts[1] != "你的" {
		t.Fatalf("chat history or routing survived clear: %v", prompts)
	}
	output := strings.Join(telegram, "\n")
	for _, want := range []string{"✅ 上下文已清空", "AI 歌单会话已过期", "可以继续聊天"} {
		if !strings.Contains(output, want) {
			t.Errorf("Telegram output missing %q: %s", want, output)
		}
	}

	callbackCount := len(telegram)
	group := &tb.Chat{ID: -99, Type: tb.ChatGroup}
	api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
		ID: "other", Sender: &tb.User{ID: 8}, Message: &tb.Message{ID: 56, Chat: group},
		Data: "\fai_candidate|page|other-users-batch|0",
	}})
	if len(telegram) != callbackCount+1 || !strings.Contains(telegram[callbackCount], "不属于你") {
		t.Fatalf("invalid group callback must only answer the clicker: %v", telegram[callbackCount:])
	}
}
