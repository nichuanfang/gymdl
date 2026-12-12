package bot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/aichat"
	tb "gopkg.in/telebot.v4"
)

func TestAIEntryRoutesAndModePicker(t *testing.T) {
	prompts := make(chan string, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []aichat.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		for i := len(request.Messages) - 1; i >= 0; i-- {
			if request.Messages[i].Role == "user" {
				prompts <- request.Messages[i].Content
				break
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"已收到示例。"}}]}`)
	}))
	defer model.Close()
	api, calls := maintTestBot(t)
	app := maintTestApp(t, api)
	store, err := aichat.OpenStore(filepath.Join(t.TempDir(), "ai.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app.aiStore = store
	app.cfg.AI = &config.AIConfig{Enable: true, BaseUrl: model.URL, Model: "test", ApiKey: "test-key"}
	app.registerHandlers()
	chat := &tb.Chat{ID: 7, Type: tb.ChatPrivate}
	user := &tb.User{ID: 7}
	message := &tb.Message{ID: 42, Chat: chat}
	command := func(text string) {
		api.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 1, Chat: chat, Sender: user, Text: text}})
	}
	click := func(data string) {
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "click", Sender: user, Message: message, Data: data}})
	}
	command("/mode")
	picker := maintWait(t, calls, "sendMessage", nil)
	if !strings.Contains(picker.markup, "✓ 普通模式") {
		t.Fatal(picker.markup)
	}
	click("\fai_mode|ai")
	switched := maintWait(t, calls, "editMessageText", nil)
	if !strings.Contains(switched.markup, "✓ AI 模式") || !strings.Contains(switched.markup, "普通模式") {
		t.Fatal(switched.markup)
	}
	click("\fai_mode|ai")
	maintWait(t, calls, "editMessageText", nil)
	click("\fai_mode|invalid")
	maintWait(t, calls, "answerCallbackQuery", func(call maintCall) bool { return strings.Contains(call.text, "无效") })
	if enabled, _, err := store.ModeState(7, 7); err != nil || !enabled {
		t.Fatalf("malformed callback changed mode: %v", err)
	}
	command("/ai")
	entry := maintWait(t, calls, "sendMessage", nil)
	for _, want := range []string{"AI 助手", "当前：", "/clear"} {
		if !strings.Contains(entry.text, want) {
			t.Fatal(entry.text)
		}
	}
	var markup tb.ReplyMarkup
	if err := json.Unmarshal([]byte(entry.markup), &markup); err != nil {
		t.Fatal(err)
	}
	if count := len(buttonTexts(&markup)); count > 6 {
		t.Fatalf("AI entry has %d buttons", count)
	}
	assertTelegramButtons(t, &markup)
	click("\fai_entry|mode|normal")
	switched = maintWait(t, calls, "editMessageText", nil)
	if !strings.Contains(switched.markup, "切换模式") || !strings.Contains(switched.markup, "推荐通勤听的歌") {
		t.Fatal(switched.markup)
	}
	click("\fai_entry|ask|99")
	maintWait(t, calls, "answerCallbackQuery", func(call maintCall) bool { return strings.Contains(call.text, "失效") })
	for index := range aiEntryExamples {
		click("\fai_entry|ask|" + strconv.Itoa(index))
		maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.text, "已收到示例") })
		select {
		case prompt := <-prompts:
			if prompt != aiEntryExamples[index].Prompt {
				t.Fatal(prompt)
			}
		default:
			t.Fatal("example did not reach model")
		}
	}
	if enabled, found, err := store.ModeState(7, 7); err != nil || !found || enabled {
		t.Fatal("one-off examples changed mode")
	}
	click("\fstart_action|ai")
	maintWait(t, calls, "sendMessage", func(call maintCall) bool { return strings.Contains(call.text, "AI 助手") })
	click("\fai_entry|mode|picker")
	modePicker := maintWait(t, calls, "editMessageText", nil)
	if !strings.Contains(modePicker.markup, "✓ 普通模式") {
		t.Fatalf("mode picker did not open from AI entry: %s", modePicker.markup)
	}
}

func TestAIEnabledUsesDefaultOnlyWhenModeReadSucceeds(t *testing.T) {
	api, _ := maintTestBot(t)
	store, err := aichat.OpenStore(filepath.Join(t.TempDir(), "ai.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	app := &BotApp{aiStore: store, cfg: &config.Config{AI: &config.AIConfig{Enable: true, DefaultMode: true}}}
	ctx := maintContext(api, 7)
	if !app.aiEnabled(ctx) {
		t.Fatal("unconfigured private chat should still inherit the enabled default")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if app.aiEnabled(ctx) {
		t.Fatal("mode storage errors must not trigger the configured AI default")
	}
}
