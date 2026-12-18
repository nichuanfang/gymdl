package bot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"go.uber.org/zap"
	tb "gopkg.in/telebot.v4"
)

func TestAIPlaylistSeedInlineRouterRoundTrip(t *testing.T) {
	var mu sync.Mutex
	var results []struct {
		ID          string                     `json:"id"`
		Title       string                     `json:"title"`
		Description string                     `json:"description"`
		Content     tb.InputTextMessageContent `json:"input_message_content"`
	}
	var lastMarkup tb.ReplyMarkup
	var editedIDs []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		switch filepath.Base(r.URL.Path) {
		case "answerInlineQuery":
			if err := json.Unmarshal(payload["results"], &results); err != nil {
				t.Error(err)
			}
		case "editMessageText":
			var raw string
			if err := json.Unmarshal(payload["reply_markup"], &raw); err != nil {
				t.Error(err)
			}
			if err := json.Unmarshal([]byte(raw), &lastMarkup); err != nil {
				t.Error(err)
			}
			id, err := strconv.Atoi(strings.Trim(string(payload["message_id"]), `"`))
			if err != nil {
				t.Error("invalid edited message ID")
			}
			editedIDs = append(editedIDs, id)
		case "answerCallbackQuery", "sendMessage":
		default:
			t.Errorf("unexpected Telegram action: %s", filepath.Base(r.URL.Path))
		}
		if filepath.Base(r.URL.Path) == "editMessageText" || filepath.Base(r.URL.Path) == "sendMessage" {
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":43,"chat":{"id":10,"type":"private"}}}`)
		} else {
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		}
	}))
	defer server.Close()
	bot, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, Token: "1:test", URL: server.URL,
		OnError: func(err error, _ tb.Context) { t.Errorf("handler error: %v", err) }})
	if err != nil {
		t.Fatal(err)
	}
	bot.Me = &tb.User{ID: 1, Username: "example_bot", IsBot: true}
	app := &BotApp{bot: bot, cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"10", "11"}}}}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Files: []web.FileEntry{
		{Name: "周杰伦 - 晴天.flac", Artist: "周杰伦", Album: "叶惠美", Size: 1000, Ext: ".flac"},
		{Name: "周杰伦 - 晴天 (Live).flac", Artist: "周杰伦", Album: "演唱会", Size: 2000, Ext: ".flac"},
		{Name: "Other.flac", Artist: "Other", Size: 1000, Ext: ".flac"},
	}}
	oldLogger := logger
	logger = zap.NewNop()
	t.Cleanup(func() { logger = oldLogger })
	app.registerHandlers()
	user := &tb.User{ID: 10}
	chat := &tb.Chat{ID: 10, Type: tb.ChatPrivate}
	card := &tb.Message{ID: 42, Chat: chat}
	if !app.registerAIPlaylistSession(pendingAIPlaylistSession{
		token: "session", userID: 10, chatID: 10, message: card,
		creating: true, operation: playlistCreate, newPlaylistName: "恋爱了", request: "8首，轻快，不要苦情",
		expiresAt: time.Now().Add(time.Minute),
	}) {
		t.Fatal("register session")
	}
	bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "seed", Sender: user, Message: card, Data: "\fai_playlist|seed|session"}})
	mu.Lock()
	queryText := lastMarkup.InlineKeyboard[0][0].InlineQueryChat
	mu.Unlock()
	if !strings.HasPrefix(queryText, aiPlaylistLibraryPrefix) {
		t.Fatalf("missing inline search: %q", queryText)
	}
	query := func(sender int64, chatType, text string) int {
		bot.ProcessUpdate(tb.Update{Query: &tb.Query{ID: "q", Sender: &tb.User{ID: sender}, ChatType: chatType, Text: text}})
		mu.Lock()
		defer mu.Unlock()
		return len(results)
	}
	if n := query(10, "private", queryText+"晴天"); n != 2 {
		t.Fatalf("song versions = %d", n)
	}
	mu.Lock()
	chosen := results[1]
	mu.Unlock()
	if !strings.Contains(chosen.Description, "演唱会") || !strings.Contains(chosen.Content.Text, aiPlaylistLibrarySelectionText) {
		t.Fatalf("version identity/return action missing: %+v", chosen)
	}
	if n := query(11, "private", queryText+"晴天"); n != 0 {
		t.Fatal("foreign user received session results")
	}
	if n := query(12, "private", queryText+"晴天"); n != 0 {
		t.Fatal("unauthorized user received results")
	}
	if n := query(10, "group", queryText+"晴天"); n != 0 {
		t.Fatal("group query received results")
	}
	bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "themes", Sender: user, Message: card, Data: "\fai_playlist|themes|session"}})
	bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "seed-again", Sender: user, Message: card, Data: "\fai_playlist|seed|session"}})
	post := func(id string, sender int64) *tb.Message {
		return &tb.Message{ID: 99, Sender: &tb.User{ID: sender}, Chat: &tb.Chat{ID: sender, Type: tb.ChatPrivate}, Via: bot.Me,
			Text: aiPlaylistLibrarySelectionText, Entities: []tb.MessageEntity{{Type: tb.EntityTextLink, URL: app.accompanimentSelectionLink() + id}}}
	}
	bot.ProcessUpdate(tb.Update{Message: post(chosen.ID, 10)})
	stale, _ := app.getAIPlaylistSession("session")
	if stale.processing || stale.request != "8首，轻快，不要苦情" {
		t.Fatal("previous picker result started generation")
	}
	if n := query(10, "private", queryText+"晴天"); n != 2 {
		t.Fatal("reopened picker did not return songs")
	}
	mu.Lock()
	chosen = results[1]
	mu.Unlock()
	bot.ProcessUpdate(tb.Update{Message: post(chosen.ID, 11)})
	if _, ok := app.librarySelectionKind(chosen.ID, 10); !ok {
		t.Fatal("foreign message consumed selection")
	}
	// Chosen-inline-result updates must not consume the selection before the
	// private message supplies its chat, and must never enqueue accompaniment.
	bot.ProcessUpdate(tb.Update{InlineResult: &tb.InlineResult{Sender: user, ResultID: chosen.ID}})
	if _, ok := app.librarySelectionKind(chosen.ID, 10); !ok {
		t.Fatal("selection consumed before private message")
	}
	posted := post(chosen.ID, 10)
	bot.ProcessUpdate(tb.Update{Message: posted})
	waitForAIPlaylistIdle(t, app, "session")
	session, ok := app.getAIPlaylistSession("session")
	if !ok || session.request != "像这首歌 晴天 (Live) - 周杰伦\n8首，轻快，不要苦情" || !session.creating || session.newPlaylistName != "恋爱了" {
		t.Fatalf("selected version or theme was lost: %+v", session)
	}
	// AI is deliberately unconfigured: failure must leave a fresh picker that
	// can retry, with no playlist creation or accompaniment side effects.
	if !session.awaitingSeed || session.seedPickerToken == "" {
		t.Fatal("generation failure did not restore picker")
	}
	mu.Lock()
	before := len(editedIDs)
	for _, id := range editedIDs {
		if id != card.ID {
			t.Errorf("edited selected user message %d instead of playlist card", id)
		}
	}
	mu.Unlock()
	bot.ProcessUpdate(tb.Update{Message: posted})
	mu.Lock()
	if len(editedIDs) != before {
		t.Error("duplicate result started generation again")
	}
	mu.Unlock()
}

func TestAIPlaylistSeedGenerationEditFailureRestoresPicker(t *testing.T) {
	app := &BotApp{}
	session := pendingAIPlaylistSession{token: "session", userID: 10, chatID: 10,
		creating: true, operation: playlistCreate, newPlaylistName: "恋爱了", request: "8首，轻快",
		awaitingSeed: true, awaitingInput: true, seedPickerToken: "picker", expiresAt: time.Now().Add(time.Minute)}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("register session")
	}
	c := &aiPlaylistInteractionTestContext{callback: &tb.Callback{}, editErr: fmt.Errorf("edit failed")}
	if err := app.beginAIPlaylistGenerationWithPicker(c, session, "像这首歌 晴天\n8首，轻快", nil, "picker"); err == nil {
		t.Fatal("edit failure was hidden")
	}
	restored, _ := app.getAIPlaylistSession("session")
	if restored.processing || !restored.awaitingSeed || restored.seedPickerToken != "picker" || restored.request != session.request {
		t.Fatalf("edit failure stranded the picker: %+v", restored)
	}
}
