package bot

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/core"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/mvsep"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/sashabaranov/go-openai"
	"github.com/studio-b12/gowebdav"
	"go.senan.xyz/taglib"
	"go.uber.org/zap"
	tb "gopkg.in/telebot.v4"
)

func TestAccompanimentInlineSelectionAndQueue(t *testing.T) {
	type request struct {
		method string
		body   map[string]json.RawMessage
	}
	requests := make(chan request, 20)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		method := filepath.Base(r.URL.Path)
		requests <- request{method, payload}
		if method == "sendMessage" || method == "editMessageText" {
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":43,"chat":{"id":10,"type":"private"}}}`)
		} else {
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		}
	}))
	defer server.Close()
	bot, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, Token: "1:test", URL: server.URL,
		OnError: func(err error, _ tb.Context) { t.Errorf("Telegram handler error: %v", err) }})
	if err != nil {
		t.Fatal(err)
	}
	bot.Me = &tb.User{ID: 1, Username: "example_bot", IsBot: true}
	root := t.TempDir()
	for _, song := range []string{"Artist/Album/First.flac", "Other/Different/Second.flac"} {
		file := filepath.Join(root, song)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("audio fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	queue, err := openAccompanimentQueue(filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer queue.db.Close()
	app := &BotApp{bot: bot, cfg: &config.Config{
		Tidy:              &config.TidyConfig{Mode: 1, DistDir: root},
		PlaylistOrganizer: &config.PlaylistOrganizerConfig{WebAppURL: "https://webapp.example.com"},
		Telegram: &config.TelegramConfig{AllowedUsers: []string{"10", "11"},
			Accompaniment: &config.AccompanimentConfig{Enable: true, APIKey: "test-key"}},
	}}
	app.accompaniment.queue = queue
	oldLogger := logger
	logger = zap.NewNop()
	t.Cleanup(func() { logger = oldLogger })
	app.registerHandlers()

	next := func(method string) map[string]json.RawMessage {
		t.Helper()
		select {
		case result := <-requests:
			if result.method != method {
				t.Fatalf("got %s, want %s", result.method, method)
			}
			return result.body
		default:
			t.Fatalf("missing %s", method)
			return nil
		}
	}
	markup := func(body map[string]json.RawMessage) tb.ReplyMarkup {
		t.Helper()
		var keyboard string
		var result tb.ReplyMarkup
		if err := json.Unmarshal(body["reply_markup"], &keyboard); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(keyboard), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	user := &tb.User{ID: 10}
	chat := &tb.Chat{ID: 10, Type: tb.ChatPrivate}
	bot.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 1, Sender: user, Chat: chat, Text: "/accompaniment"}})
	if got := next("sendMessage"); !bytes.Contains(got["text"], []byte("正在读取曲库")) {
		t.Fatalf("missing cold start status: %v", got)
	}
	entry := next("editMessageText")
	if b := markup(entry).InlineKeyboard[0][0]; b.InlineQueryChat != accompanimentPrefix ||
		!bytes.Contains(entry["text"], []byte(accompanimentUploadNotice)) {
		t.Fatalf("missing inline search trigger: %+v", b)
	}
	query := func(user *tb.User, chatType, text string) json.RawMessage {
		bot.ProcessUpdate(tb.Update{Query: &tb.Query{ID: "q", Sender: user, ChatType: chatType, Text: text}})
		response := next("answerInlineQuery")
		if string(response["is_personal"]) != "true" {
			t.Fatal("inline query must be personal")
		}
		return response["results"]
	}
	if got := string(query(&tb.User{ID: 12}, "private", "伴奏 First")); got != "[]" {
		t.Fatalf("unapproved user received results: %s", got)
	}
	if got := string(query(user, "group", "伴奏 First")); got != "[]" {
		t.Fatalf("group search received results: %s", got)
	}
	bot.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 2, Sender: user, Chat: chat, Text: "/accompaniment First"}})
	keyword := next("sendMessage")
	if b := markup(keyword).InlineKeyboard[0][0]; !strings.Contains(b.Text, "First") ||
		!bytes.Contains(keyword["text"], []byte(accompanimentUploadNotice)) {
		t.Fatalf("keyword fallback selected the wrong song: %+v", b)
	}

	// The command uses the configured model and skills, then renders only real
	// files. The model has neither write tools nor any library path.
	var modelCalls int
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls++
		var req openai.ChatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if len(req.Messages) != 2 || !strings.Contains(req.Messages[0].Content, "音乐推荐") ||
			req.Messages[1].Content != "想找小时候听过的那一首" || len(req.Tools) != 0 {
			t.Error("unexpected request to find an accompaniment candidate")
		}
		writeJSON(t, w, openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Content: `{"songs":[{"title":"Second"},{"title":"First","artist":"Artist"}]}`},
		}}})
	}))
	defer model.Close()
	modelConfig := openai.DefaultConfig("test-key")
	modelConfig.BaseURL = model.URL
	oldAI := core.GlobalAI
	t.Cleanup(func() { core.GlobalAI = oldAI })
	core.GlobalAI = &core.AI{Client: openai.NewClientWithConfig(modelConfig)}
	app.cfg.AI = &config.AIConfig{Enable: true, DefaultMode: true, Model: "test-model"}
	app.aiStore, err = aichat.OpenStore(filepath.Join(t.TempDir(), "ai.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer app.aiStore.Close()
	app.aiSkills = aichat.NewSkillRegistry([]string{"../../skills"}, []string{"music-recommendation"})
	bot.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 3, Sender: user, Chat: chat, Text: "/accompaniment 想找小时候听过的那一首"}})
	next("sendMessage")
	ranked := next("editMessageText")
	rankedRows := markup(ranked).InlineKeyboard
	if len(rankedRows) != 2 || !strings.HasPrefix(rankedRows[0][0].Text, "First") ||
		!bytes.Contains(ranked["text"], []byte("按匹配度排序")) || modelCalls != 1 {
		t.Fatalf("natural-language search: %v", ranked)
	}
	if _, _, err := queue.next(t.Context()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("search auto-enqueued a song: %v", err)
	}
	var results []struct {
		ID, Title  string
		ThumbURL   string `json:"thumbnail_url"`
		ThumbWidth int    `json:"thumbnail_width"`
		Content    struct {
			Text      string `json:"message_text"`
			ParseMode string `json:"parse_mode"`
		} `json:"input_message_content"`
		ReplyMarkup tb.ReplyMarkup `json:"reply_markup"`
	}
	if err := json.Unmarshal(query(user, "private", "伴奏 First Album"), &results); err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Title != "First" {
		t.Fatalf("filtered results: %+v", results)
	}
	if results[0].ThumbURL != "" || results[0].ThumbWidth != 0 {
		t.Fatalf("a missing Navidrome path should leave the thumbnail empty: %q", results[0].ThumbURL)
	}
	app.accompaniment.mu.Lock()
	app.accompaniment.library = &accompanimentLibrarySnapshot{
		Files: app.accompaniment.library.Files, Covers: map[string]string{"Artist/Album/First.flac": "song-1"},
	}
	app.accompaniment.mu.Unlock()
	if err := json.Unmarshal(query(user, "private", "伴奏 First Album"), &results); err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].ThumbURL != "https://webapp.example.com/api/discovery/music-preview?id=song-1&image=library" || results[0].ThumbWidth != 300 {
		t.Fatalf("resolved thumbnail: %+v", results)
	}
	posted := func(id, text string) tb.Update {
		return tb.Update{Message: &tb.Message{ID: 4, Sender: user, Chat: chat, Via: bot.Me, Text: text,
			Entities: []tb.MessageEntity{{Type: tb.EntityTextLink, URL: app.accompanimentSelectionLink() + id}}}}
	}
	assertQueuedCard := func() {
		t.Helper()
		card := next("sendMessage")
		if !bytes.Contains(card["text"], []byte("已加入提取队列")) || len(card["reply_markup"]) != 0 {
			t.Fatalf("expected a single queue card without confirmation buttons: %v", card)
		}
	}
	result := results[0]
	if len(result.ReplyMarkup.InlineKeyboard) != 0 || result.Content.ParseMode != tb.ModeHTML ||
		!strings.Contains(result.Content.Text, app.accompanimentSelectionLink()+result.ID) {
		t.Fatal("inline result needs its fallback token and no confirmation buttons")
	}
	bot.ProcessUpdate(posted(result.ID, accompanimentSelectionText))
	assertQueuedCard()
	choice := tb.Update{InlineResult: &tb.InlineResult{ResultID: result.ID, Sender: user, MessageID: "inline"}}
	bot.ProcessUpdate(choice)
	bot.ProcessUpdate(posted(result.ID, accompanimentLegacyText))
	if len(requests) != 0 || modelCalls != 1 {
		t.Fatal("the second Telegram update created another card or entered AI")
	}
	job, mode, err := queue.next(t.Context())
	if err != nil || mode != 1 || job.file.Path != "Artist/Album/First.flac" || job.user != 10 || job.message != 43 {
		t.Fatalf("queued job: %+v mode=%d err=%v", job, mode, err)
	}
	if err := queue.change(t.Context(), job, "finished"); err != nil {
		t.Fatal(err)
	}

	pick := rankedRows[1][0].Data
	click := func(data string, sender *tb.User) {
		t.Helper()
		if len(data) > 64 {
			t.Fatal("callback exceeds Telegram byte limit")
		}
		bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "callback", Sender: sender,
			Data: data, Message: &tb.Message{ID: 43, Chat: &tb.Chat{ID: sender.ID, Type: tb.ChatPrivate}}}})
	}
	click(pick, &tb.User{ID: 11})
	if got := next("answerCallbackQuery")["text"]; !bytes.Contains(got, []byte("不属于你")) {
		t.Fatalf("wrong user: %s", got)
	}
	click(pick, user)
	assertQueuedCard()
	if got := next("answerCallbackQuery")["text"]; !bytes.Contains(got, []byte("已加入提取队列")) {
		t.Fatalf("queue acknowledgment: %s", got)
	}
	click(pick, user)
	if got := next("answerCallbackQuery")["text"]; !bytes.Contains(got, []byte("已过期")) {
		t.Fatalf("duplicate click: %s", got)
	}
	job, _, err = queue.next(t.Context())
	if err != nil || job.file.Path != "Other/Different/Second.flac" {
		t.Fatalf("queued search button job: %+v, %v", job, err)
	}
	if err := queue.change(t.Context(), job, "finished"); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(query(user, "private", "伴奏 First"), &results); err != nil {
		t.Fatal(err)
	}
	// Chosen-result feedback can also arrive first.
	bot.ProcessUpdate(tb.Update{InlineResult: &tb.InlineResult{ResultID: results[0].ID, Sender: user, MessageID: "inline"}})
	assertQueuedCard()
	bot.ProcessUpdate(posted(results[0].ID, accompanimentSelectionText))
	if len(requests) != 0 || modelCalls != 1 {
		t.Fatal("the posted article duplicated the feedback-driven job")
	}
}

func TestAccompanimentResumesPollingAndUpdatesOnlyTheOriginalCard(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "queue.sqlite")
	queue, err := openAccompanimentQueue(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	file := web.FileEntry{Path: "Artist/Album/Song.flac", Name: "Song.flac"}
	if added, err := queue.enqueue(ctx, "first", 10, 40, file, 2); err != nil || !added {
		t.Fatalf("enqueue = %v, %v", added, err)
	}
	if added, err := queue.enqueue(ctx, "duplicate", 10, 41, file, 2); err != nil || added {
		t.Fatalf("active duplicate = %v, %v", added, err)
	}
	job, _, err := queue.next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	job.hash, job.started = "remote-hash", time.Now().Unix()
	if err := queue.change(ctx, job, "polling"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(accompanimentTempRoot, 0755); err != nil {
		t.Fatal(err)
	}
	if err := queue.db.Close(); err != nil {
		t.Fatal(err)
	}
	queue, err = openAccompanimentQueue(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer queue.db.Close()
	job, mode, err := queue.next(ctx)
	if err != nil || mode != 2 || job.hash != "remote-hash" || job.state != "polling" {
		t.Fatalf("reopened queue: %+v, mode=%d, %v", job, mode, err)
	}
	var methods []string
	var actionCard map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := filepath.Base(r.URL.Path)
		methods = append(methods, method)
		if method == "editMessageText" {
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if strings.Contains(payload["text"], "已提取") {
				actionCard = payload
			}
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":43,"chat":{"id":10,"type":"private"}}}`)
	}))
	defer server.Close()
	bot, err := tb.NewBot(tb.Settings{Offline: true, Token: "1:test", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	app := &BotApp{bot: bot, cfg: &config.Config{
		Tidy:     &config.TidyConfig{Mode: 2},
		Telegram: &config.TelegramConfig{Accompaniment: &config.AccompanimentConfig{Enable: true, APIKey: "test-key"}},
	}}
	app.accompaniment.queue = queue
	client := &mockAccompaniment{t: t}
	if err := app.processAccompanimentJob(ctx, job, mode, client); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(methods, ","); got != "editMessageText,editMessageText" {
		t.Fatalf("Telegram API methods = %s", got)
	}
	if actionCard == nil || actionCard["chat_id"] != "10" || actionCard["message_id"] != "40" ||
		!strings.Contains(actionCard["reply_markup"], "入库伴奏") ||
		!strings.Contains(actionCard["reply_markup"], "播放") || !strings.Contains(actionCard["reply_markup"], "选择歌单") {
		t.Fatalf("accompaniment action card = %#v", actionCard)
	}
	var keyboard tb.ReplyMarkup
	if err := json.Unmarshal([]byte(actionCard["reply_markup"]), &keyboard); err != nil {
		t.Fatal(err)
	}
	if len(keyboard.InlineKeyboard) < 2 || keyboard.InlineKeyboard[0][0].Text != "✅ 入库伴奏" {
		t.Fatalf("accompaniment buttons = %#v", keyboard.InlineKeyboard)
	}
	token := strings.TrimPrefix(keyboard.InlineKeyboard[0][0].Data, "\f"+accompanimentEndpoint.Unique+"|ingest|")
	action, ok := app.getMusicAction(token)
	if !ok {
		t.Fatalf("accompaniment action %q was not retained", token)
	}
	if body, err := os.ReadFile(action.localPath); err != nil || string(body) != "instrumental" || action.storage != "LOCAL" ||
		!sameMusicActionMessage(action.origin, &tb.Message{ID: 40, Chat: &tb.Chat{ID: 10}}) ||
		!strings.HasPrefix(filepath.Clean(action.localPath),
			filepath.Clean(accompanimentTempRoot)+string(os.PathSeparator)) {
		t.Fatalf("accompaniment staging file = %q, err=%v", action.localPath, err)
	}
	t.Cleanup(func() { removeAccompanimentTempFile(action) })
	if _, _, err := queue.next(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("finished job still in queue: %v", err)
	}
}

func TestMusicActionPurgeRemovesExpiredAccompanimentStaging(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(accompanimentTempRoot, 0755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(accompanimentTempRoot, "purge-")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "accompaniment.mp3")
	if err := os.WriteFile(file, []byte("instrumental"), 0600); err != nil {
		t.Fatal(err)
	}
	app := &BotApp{musicActions: map[string]pendingMusicAction{
		"expired":   {localPath: file, expiresAt: time.Now().Add(-time.Minute)},
		"unrelated": {localPath: filepath.Join(t.TempDir(), "library.mp3"), expiresAt: time.Now().Add(-time.Minute)},
	}}
	app.purgeMusicActionsLocked(time.Now())
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired accompaniment file still exists: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired accompaniment directory still exists: %v", err)
	}
}

func TestAccompanimentStartupPurgesOnlyExpiredStaging(t *testing.T) {
	root := t.TempDir()
	expired := filepath.Join(root, "expired")
	active := filepath.Join(root, "active")
	for _, dir := range []string{expired, active} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "accompaniment.mp3"), []byte("instrumental"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-musicActionTTL - time.Minute)
	if err := os.Chtimes(expired, old, old); err != nil {
		t.Fatal(err)
	}
	purgeAccompanimentStaging(root, time.Now().Add(-musicActionTTL))
	if _, err := os.Stat(expired); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired staging remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(active, "accompaniment.mp3")); err != nil {
		t.Fatalf("active staging was removed: %v", err)
	}
}

type mockAccompaniment struct{ t *testing.T }

func (m *mockAccompaniment) Submit(context.Context, string) (string, error) {
	m.t.Error("resumed job was submitted twice")
	return "", errors.New("unexpected submit")
}

func (m *mockAccompaniment) Result(_ context.Context, hash string) (string, error) {
	if hash != "remote-hash" {
		m.t.Errorf("incorrect poll hash: %s", hash)
	}
	return "https://mvsep.com/result.mp3", nil
}

func (m *mockAccompaniment) Download(_ context.Context, _ string, dst io.Writer) error {
	_, err := io.WriteString(dst, "instrumental")
	return err
}

func TestAccompanimentRanksTheRequestedRecording(t *testing.T) {
	files := []web.FileEntry{
		{Name: "别的歌手 - 晴天.flac"},
		{Name: "周杰伦 - 晴天（Live）.flac", Artist: "周杰伦", Album: "演唱会"},
		{Name: "周杰伦 - 晴天.flac", Artist: "周杰伦", Album: "叶惠美"},
	}
	hints := []accompanimentSongHint{{Title: "晴天", Artist: "周杰倫"}}
	got := rankAccompanimentSongs(files, hints)
	if len(got) != 2 || got[0] != files[2] || got[1] != files[1] {
		t.Fatalf("recording order: %+v", got)
	}
	hints[0].Title = "晴天（Live）"
	got = rankAccompanimentSongs(files, hints)
	if len(got) != 1 || got[0] != files[1] {
		t.Fatalf("live recording: %+v", got)
	}
}

func TestAccompanimentInvalidAINeverQueues(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "Artist/Album/First.flac")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("audio fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	queue, err := openAccompanimentQueue(filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer queue.db.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Content: `not json`},
		}}})
	}))
	defer model.Close()
	modelConfig := openai.DefaultConfig("test-key")
	modelConfig.BaseURL = model.URL
	oldAI := core.GlobalAI
	t.Cleanup(func() { core.GlobalAI = oldAI })
	core.GlobalAI = &core.AI{Client: openai.NewClientWithConfig(modelConfig)}
	app := &BotApp{cfg: &config.Config{
		Tidy: &config.TidyConfig{Mode: 1, DistDir: root},
		AI:   &config.AIConfig{Enable: true, Model: "test-model"},
	}}
	app.accompaniment.queue = queue
	files, more, err := app.searchAccompaniment("First", 0, accompanimentCandidateLimit, time.Second)
	if err != nil || more || len(files) != 1 {
		t.Fatalf("keyword fallback = %+v, more=%v, %v", files, more, err)
	}
	hints := app.accompanimentSongHints(t.Context(), core.GlobalAI.Client, "First")
	if hints != nil {
		t.Fatalf("invalid AI JSON returned hints: %+v", hints)
	}
	if _, _, err := queue.next(t.Context()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("invalid AI response enqueued a job: %v", err)
	}
	if got := rankAccompanimentSongs(files, []accompanimentSongHint{{Title: "Different"}}); len(got) != 0 {
		t.Fatalf("unmatched AI candidate returned a library file: %+v", got)
	}
}

func TestStoreAccompanimentAudioCopiesWithoutMovingTelegramSource(t *testing.T) {
	source := filepath.Join(t.TempDir(), "accompaniment.mp3")
	writeAudioCheckFixture(t, source, "-c:a", "libmp3lame")
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Tidy: &config.TidyConfig{Mode: 1, DistDir: t.TempDir()}}
	song := &music.SongInfo{
		SongName: "Example (伴奏)", SongArtists: "Artist", SongAlbum: "Album",
		FileExt: "mp3", MusicPath: source,
	}
	dest, pending, err := storeAccompanimentAudio(cfg, song, source, nil)
	if err != nil || pending {
		t.Fatalf("local storage: pending=%v, err=%v", pending, err)
	}
	if filepath.Base(dest) != "Artist - Example（伴奏）.mp3" {
		t.Fatalf("stored accompaniment name = %q", filepath.Base(dest))
	}
	stored, err := music.ReadTags(dest)
	if err != nil || stored.SongName != song.SongName {
		t.Fatalf("stored accompaniment = %+v, %v", stored, err)
	}
	if data, err := os.ReadFile(source); err != nil || !bytes.Equal(data, original) {
		t.Fatalf("staging source changed: %v", err)
	}
	if _, _, err := storeAccompanimentAudio(cfg, song, source, nil); err == nil {
		t.Fatal("an existing destination was overwritten")
	}
}

func TestAccompanimentIngestThroughCompletionCard(t *testing.T) {
	t.Chdir(t.TempDir())
	staging := filepath.Join(accompanimentTempRoot, "job-test")
	if err := os.MkdirAll(staging, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(staging, "accompaniment.mp3")
	writeAudioCheckFixture(t, source, "-c:a", "libmp3lame")
	bot, calls := checkTestBot(t)
	app := checkTestApp(t, bot)
	app.cfg.Telegram.AllowedUsers = []string{"7", "8"}
	app.cfg.Telegram.Accompaniment = &config.AccompanimentConfig{Enable: true, APIKey: "test-key"}
	queue, err := openAccompanimentQueue(filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer queue.db.Close()
	app.accompaniment.queue = queue
	app.registerHandlers()
	job := accompanimentJob{user: 7, message: 42, sourceYear: 2019, file: web.FileEntry{
		Path: "Artist/Album/Song.flac", Name: "Artist - Song & Title.flac", Artist: "Artist", Album: "Album",
	}}
	navidrome := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/getCoverArt.view" || r.URL.Query().Get("id") != "mf-original" || r.URL.Query().Get("size") != "500" {
			t.Errorf("unexpected library artwork request: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "image/png")
		if err := png.Encode(w, image.NewRGBA(image.Rect(0, 0, 64, 32))); err != nil {
			t.Error(err)
		}
	}))
	defer navidrome.Close()
	app.cfg.PlaylistOrganizer = &config.PlaylistOrganizerConfig{
		NavidromeURL: navidrome.URL, NavidromeUsername: "test", NavidromePassword: "test",
	}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Covers: map[string]string{job.file.Path: "mf-original"}}
	card := &tb.Message{ID: job.message, Chat: &tb.Chat{ID: job.user, Type: tb.ChatPrivate}}
	if err := app.updateAccompanimentReady(job, card, source); err != nil {
		t.Fatal(err)
	}
	ready := checkWait(t, calls, "editMessageText", nil)
	var markup tb.ReplyMarkup
	if err := json.Unmarshal([]byte(ready.markup), &markup); err != nil {
		t.Fatal(err)
	}
	button := findAudioCheckButton(&markup, "✅ 入库伴奏")
	if button == nil || !strings.HasPrefix(button.Data, "\facc|ingest|") || len(button.Data) > 64 {
		t.Fatalf("unexpected serialized ingest button: %#v", button)
	}
	click := func(id int64, message *tb.Message) string {
		t.Helper()
		bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{
			ID: "callback", Sender: &tb.User{ID: id}, Data: button.Data, Message: message,
		}})
		return checkWait(t, calls, "answerCallbackQuery", nil).text
	}
	if got := click(8, &tb.Message{ID: 42, Chat: &tb.Chat{ID: 8, Type: tb.ChatPrivate}}); !strings.Contains(got, "已过期") {
		t.Fatalf("wrong user got %q", got)
	}
	if got := click(7, &tb.Message{ID: 41, Chat: card.Chat}); !strings.Contains(got, "完成消息") {
		t.Fatalf("wrong message got %q", got)
	}
	if got := click(7, card); !strings.Contains(got, "正在入库") {
		t.Fatalf("ingest acknowledgment = %q", got)
	}
	completed := checkWait(t, calls, "editMessageText", nil)
	if completed.messageID != "42" || completed.parseMode != tb.ModeHTML ||
		!strings.Contains(completed.text, "伴奏入库成功") || !strings.Contains(completed.text, "Song &amp; Title") ||
		!strings.Contains(completed.text, "Artist") || !strings.Contains(completed.text, "Album") ||
		strings.Contains(completed.text, ".mp3") || strings.Contains(completed.markup, "入库伴奏") ||
		strings.Contains(completed.text, "未能读取原曲封面") {
		t.Fatalf("ingest response = %+v", completed)
	}
	file := filepath.Join(app.cfg.Tidy.DistDir, "Artist - Song & Title（伴奏）.mp3")
	info, err := music.ReadTags(file)
	if err != nil || info.SongName != "Song & Title（伴奏）" || info.SongArtists != "Artist" || info.SongAlbum != "Album" ||
		info.Year != 2019 || info.Genre != "纯音乐" || info.Lyric != "[00:00.00]此歌曲为没有填词的纯音乐，请您欣赏" {
		t.Fatalf("library tags = %+v, err=%v", info, err)
	}
	cover, err := taglib.ReadImage(file)
	if err != nil {
		t.Fatal(err)
	}
	dim, format, err := image.DecodeConfig(bytes.NewReader(cover))
	if err != nil || format != "jpeg" || dim.Width != 500 || dim.Height != 500 {
		t.Fatalf("embedded cover = %+v, %q, err=%v", dim, format, err)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging source was not cleaned: %v", err)
	}
	for range 2 {
		if got := click(7, card); !strings.Contains(got, "已过期") || len(calls) != 0 {
			t.Fatalf("replayed callback changed the completed card: %q", got)
		}
	}
}

func TestAccompanimentArtworkReadsEmbeddedOriginalCover(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "Song.mp3")
	writeAudioCheckFixture(t, original, "-c:a", "libmp3lame")
	var artwork bytes.Buffer
	if err := png.Encode(&artwork, image.NewRGBA(image.Rect(0, 0, 64, 32))); err != nil {
		t.Fatal(err)
	}
	if err := taglib.WriteImage(original, artwork.Bytes()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(original)
	if err != nil {
		t.Fatal(err)
	}
	app := &BotApp{cfg: &config.Config{Tidy: &config.TidyConfig{Mode: 1, DistDir: root}}}
	file := &web.FileEntry{Path: "Song.mp3", Size: info.Size(), ModTime: info.ModTime()}
	cover := app.accompanimentArtwork(t.Context(), file)
	dim, format, err := image.DecodeConfig(bytes.NewReader(cover))
	if err != nil || format != "jpeg" || dim.Width != 500 || dim.Height != 500 {
		t.Fatalf("fallback cover = %+v, %q, err=%v", dim, format, err)
	}
	file.Size++
	if cover := app.accompanimentArtwork(t.Context(), file); len(cover) != 0 {
		t.Fatal("used artwork from a changed source file")
	}
}

func TestStoreAccompanimentAudioUsesNamedWebDAVPayload(t *testing.T) {
	for _, deferred := range []bool{false, true} {
		t.Run(fmt.Sprintf("deferred=%t", deferred), func(t *testing.T) {
			const name = "Artist - Song（伴奏）.mp3"
			const destination = "Artist/Album/" + name
			uploaded := make(chan []byte, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodOptions:
					if deferred {
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				case "MKCOL":
					w.WriteHeader(http.StatusCreated)
				case http.MethodPut:
					body, err := io.ReadAll(r.Body)
					if r.URL.Path != "/music/"+destination || err != nil {
						t.Errorf("unexpected upload: %s (%v)", r.URL.Path, err)
					}
					uploaded <- body
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected WebDAV method %s", r.Method)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			oldDAV := core.GlobalWebDAV
			t.Cleanup(func() { core.GlobalWebDAV = oldDAV })
			core.InitWebDAV(&config.WebDAVConfig{
				WebDAVUrl: server.URL, WebDAVDir: "/music", WebDAVUser: "test", WebDAVPass: "test",
			})
			core.GlobalWebDAV.Client = gowebdav.NewClient(server.URL, "", "")
			core.GlobalWebDAV.Outbox = core.NewWebDAVOutbox(t.TempDir())
			source := filepath.Join(t.TempDir(), "accompaniment.mp3")
			writeAudioCheckFixture(t, source, "-c:a", "libmp3lame")
			original, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			song := &music.SongInfo{SongName: "Artist - Song（伴奏）", SongArtists: "Artist", SongAlbum: "Album", Lyric: "[00:00.00]纯音乐"}
			var artwork bytes.Buffer
			if err := png.Encode(&artwork, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
				t.Fatal(err)
			}
			dest, pending, err := storeAccompanimentAudio(&config.Config{Tidy: &config.TidyConfig{Mode: 2}}, song, source, artwork.Bytes())
			if dest != destination || pending != deferred || err != nil {
				t.Fatalf("WebDAV storage: %q, pending=%v, err=%v", dest, pending, err)
			}
			items, err := core.GlobalWebDAV.Outbox.List()
			if err != nil {
				t.Fatal(err)
			}
			var payload string
			if deferred {
				if len(items) != 1 || items[0].FileName != name || items[0].Title != song.SongName || len(uploaded) != 0 {
					t.Fatalf("unexpected upload queue: %+v", items)
				}
				payload = items[0].PayloadPath
			} else {
				if len(items) != 0 || len(uploaded) != 1 {
					t.Fatal("expected one direct upload and no deferred files")
				}
				payload = filepath.Join(t.TempDir(), name)
				if err := os.WriteFile(payload, <-uploaded, 0600); err != nil {
					t.Fatal(err)
				}
			}
			tags, err := music.ReadTags(payload)
			if err != nil || tags.Lyric != song.Lyric {
				t.Fatalf("WebDAV tags = %+v, err=%v", tags, err)
			}
			if cover, err := taglib.ReadImage(payload); err != nil || !bytes.Equal(cover, artwork.Bytes()) {
				t.Fatalf("WebDAV cover size = %d, err=%v", len(cover), err)
			}
			if body, err := os.ReadFile(source); err != nil || !bytes.Equal(body, original) {
				t.Fatalf("staging source changed: %v", err)
			}
		})
	}
}

type scriptedAccompaniment struct{ err error }

func (s scriptedAccompaniment) Submit(context.Context, string) (string, error) {
	return "", s.err
}
func (scriptedAccompaniment) Result(context.Context, string) (string, error) {
	return "", errors.New("not submitted")
}
func (scriptedAccompaniment) Download(context.Context, string, io.Writer) error {
	return errors.New("not submitted")
}

func TestAccompanimentSubmitFailureKeepsTheSongSelected(t *testing.T) {
	t.Chdir(t.TempDir())
	root := t.TempDir()
	relative := "Artist/Album/Song.flac"
	full := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("audio fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(accompanimentTempRoot, 0755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(full)
	if err != nil {
		t.Fatal(err)
	}
	file := web.FileEntry{Path: relative, Name: "Artist - Song.flac", Artist: "Artist", Album: "Album", Size: info.Size(), ModTime: info.ModTime()}
	for _, tc := range []struct {
		name, label, phrase, state string
		err                        error
	}{
		{"uncertain", "确认队列没有，重新提交", "不会自动重传", "submitting", mvsep.NewUncertainSubmit(0, "")},
		{"rejected", "重新提取这首", "拒绝了这次提交", "finished", mvsep.NewRejectedSubmit(http.StatusBadRequest, "bad file")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queue, err := openAccompanimentQueue(filepath.Join(t.TempDir(), "queue.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer queue.db.Close()
			if added, err := queue.enqueue(t.Context(), "job-"+tc.name, 10, 40, file, 1); err != nil || !added {
				t.Fatalf("enqueue = %v, %v", added, err)
			}
			var edited map[string]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "editMessageText") {
					if err := json.NewDecoder(r.Body).Decode(&edited); err != nil {
						t.Error(err)
					}
				}
				fmt.Fprint(w, `{"ok":true,"result":{"message_id":40,"chat":{"id":10,"type":"private"}}}`)
			}))
			defer server.Close()
			bot, err := tb.NewBot(tb.Settings{Offline: true, Token: "1:test", URL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			app := &BotApp{bot: bot, cfg: &config.Config{Tidy: &config.TidyConfig{Mode: 1, DistDir: root}}}
			app.accompaniment.queue = queue
			job, mode, err := queue.next(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := app.processAccompanimentJob(t.Context(), job, mode, scriptedAccompaniment{err: tc.err}); err != nil {
				t.Fatal(err)
			}
			stored, err := queue.get(t.Context(), job.id)
			if err != nil || stored.state != tc.state || stored.hash != "" {
				t.Fatalf("stored = %+v, %v", stored, err)
			}
			if _, _, err := queue.next(t.Context()); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("failed submit stayed runnable: %v", err)
			}
			if edited == nil || !strings.Contains(edited["text"], "已选中") || !strings.Contains(edited["text"], tc.phrase) || !strings.Contains(edited["reply_markup"], tc.label) {
				t.Fatalf("failure card = %#v", edited)
			}
		})
	}
}

func TestAccompanimentYearUsesTheSourceReleaseYear(t *testing.T) {
	if got := accompanimentYear("2019"); got != 2019 {
		t.Fatalf("plain year = %d", got)
	}
	if got := accompanimentYear("2019-05-01"); got != 2019 {
		t.Fatalf("dated year = %d", got)
	}
	if got := accompanimentYear("no-date"); got != 0 {
		t.Fatalf("invalid year = %d", got)
	}
}
