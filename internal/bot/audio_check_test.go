package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/core"
	"github.com/nichuanfang/gymdl/internal/audiodupe"
	"github.com/nichuanfang/gymdl/internal/audioquality"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/storage"
	"github.com/nichuanfang/gymdl/utils"
	"github.com/studio-b12/gowebdav"
	tb "gopkg.in/telebot.v4"
)

func writeAudioCheckFixture(t *testing.T, file string, args ...string) {
	t.Helper()
	for _, tool := range []string{"ffprobe", "ffmpeg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("requires " + tool)
		}
	}
	cmd := exec.CommandContext(t.Context(), "ffmpeg", append(append([]string{
		"-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-metadata", "title=Test & Song", "-metadata", "artist=Artist",
	}, args...), file)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create audio fixture: %v %s", err, output)
	}
}

func TestAudioCheckTelegramCommandAndReview(t *testing.T) {
	t.Chdir(t.TempDir())
	library := t.TempDir()
	for _, name := range []string{"a.mp3", "b.mp3"} {
		writeAudioCheckFixture(t, filepath.Join(library, name), "-ac", "2", "-c:a", "libmp3lame", "-b:a", "96k")
	}
	type request struct {
		method string
		text   string
		markup string
	}
	requests := make(chan request, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Text   string
			Markup string `json:"reply_markup"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("invalid Telegram request: %v", err)
		}
		requests <- request{method: filepath.Base(r.URL.Path), text: payload.Text, markup: payload.Markup}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "answerCallbackQuery") {
			fmt.Fprint(w, `{"ok":true,"result":true}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":7,"type":"private"}}}`)
	}))
	defer server.Close()
	api, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, Token: "1:test", URL: server.URL, OnError: func(err error, _ tb.Context) { t.Errorf("Telegram handler: %v", err) }})
	if err != nil {
		t.Fatal(err)
	}
	previousLogger := logger
	logger = utils.Logger()
	t.Cleanup(func() { logger = previousLogger })
	app := &BotApp{bot: api, cfg: &config.Config{
		Tidy:     &config.TidyConfig{Mode: 1, DistDir: library},
		Telegram: &config.TelegramConfig{AllowedUsers: []string{"7", "8"}},
	}}
	app.registerHandlers()
	t.Cleanup(app.stopAudioCheck)
	chat := &tb.Chat{ID: 7, Type: tb.ChatPrivate}
	user := &tb.User{ID: 7}
	command := func() {
		api.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 10, Text: "/audio_check", Sender: user, Chat: chat}})
	}
	next := func(method string) request {
		t.Helper()
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		for {
			select {
			case r := <-requests:
				if r.method == method {
					return r
				}
			case <-timer.C:
				t.Fatalf("Telegram received no %s", method)
			}
		}
	}
	button := func(r request, label string) string {
		t.Helper()
		var markup tb.ReplyMarkup
		if err := json.Unmarshal([]byte(r.markup), &markup); err != nil {
			t.Fatal(err)
		}
		for _, row := range markup.InlineKeyboard {
			for _, b := range row {
				if b.Text == label {
					if len(b.Data) > 64 || !strings.HasPrefix(b.Data, "\faudio_check|") {
						t.Fatalf("invalid callback payload %q", b.Data)
					}
					return b.Data
				}
			}
		}
		t.Fatalf("missing button %q", label)
		return ""
	}
	click := func(data string, sender *tb.User, messageID int) {
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "callback", Data: data, Sender: sender,
			Message: &tb.Message{ID: messageID, Chat: chat}}})
	}
	waitScan := func() {
		t.Helper()
		app.audioCheckMu.Lock()
		done := app.audioCheckDone
		app.audioCheckMu.Unlock()
		if done == nil {
			return
		}
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Fatal("background scan did not finish")
		}
	}
	command()
	first := next("editMessageText")
	waitScan()
	if !strings.Contains(first.text, "已检查 1/2 首") || !strings.Contains(first.text, "Test &amp; Song") || !strings.Contains(first.text, "低码率") {
		t.Fatalf("unexpected first card: %s", first.text)
	}
	button(first, "▶️ 试听")
	button(first, "其他音源")
	button(first, "🗑 加入回收站")
	normal := button(first, "确认正常")
	click(normal, &tb.User{ID: 8}, 42)
	if got := next("answerCallbackQuery"); !strings.Contains(got.text, "已过期") {
		t.Fatalf("wrong user callback accepted: %q", got.text)
	}
	click(normal, user, 43)
	if got := next("answerCallbackQuery"); !strings.Contains(got.text, "已过期") {
		t.Fatalf("wrong message callback accepted: %q", got.text)
	}
	click(normal, user, 42)
	next("editMessageText") // Progress on the original card.
	second := next("editMessageText")
	if !strings.Contains(second.text, "已检查 2/2 首") {
		t.Fatalf("review did not open next finding: %q", second.text)
	}
	waitScan()
	click(normal, user, 42)
	if got := next("answerCallbackQuery"); !strings.Contains(got.text, "卡片已更新") {
		t.Fatalf("old callback moved the new card: %q", got.text)
	}
	app.audioCheckMu.Lock()
	session := app.audioCheckSessions[chat.ID]
	session.expires = time.Now().Add(-time.Second)
	app.audioCheckSessions[chat.ID] = session
	app.audioCheckMu.Unlock()
	click(button(second, "确认正常"), user, 42)
	if got := next("answerCallbackQuery"); !strings.Contains(got.text, "已过期") {
		t.Fatalf("expired callback accepted: %q", got.text)
	}
	command()
	restored := next("sendMessage")
	if !strings.Contains(restored.text, "已检查 2/2 首") || !strings.Contains(restored.text, "低码率") {
		t.Fatalf("expired card lost its pending review: %q", restored.text)
	}
}

func TestAudioCheckCardsUseOneContinueActionAndFocusedReviewControls(t *testing.T) {
	session := audioCheckSession{
		token:  "scan-token",
		report: audioCheckReport{total: 10, checked: 4, remaining: 3, deferred: 2, referenceQueue: 1},
	}
	text, markup := formatAudioCheckCard(session)
	if !strings.Contains(text, "已检查 4/10 首") || !strings.Contains(text, "5 首待检查") {
		t.Fatalf("result card lost progress: %s", text)
	}
	if len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 1 {
		t.Fatalf("result card should offer one next action: %#v", markup.InlineKeyboard)
	}
	next := markup.InlineKeyboard[0][0]
	if next.Text != "继续体检" || !strings.HasSuffix(next.Data, "continue|scan-token") {
		t.Fatalf("unexpected next action: %#v", next)
	}
	for _, hidden := range []string{"继续扫描", "深度扫描", "全库体检"} {
		if strings.Contains(text, hidden) {
			t.Fatalf("result card still exposes scan mode %q: %s", hidden, text)
		}
	}

	text, markup = formatAudioCheckProgressCard(session)
	if strings.Contains(text, "全库") || strings.Contains(text, "深度") {
		t.Fatalf("progress card still exposes scan mode: %s", text)
	}
	if !strings.Contains(text, "已检查 4/10 首") || strings.Contains(text, "%") {
		t.Fatalf("progress card should keep the count without a percentage: %s", text)
	}
	if len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 1 {
		t.Fatalf("progress card should have one stop control: %#v", markup.InlineKeyboard)
	}
	stop := markup.InlineKeyboard[0][0]
	if stop.Text != "停止" || !strings.HasSuffix(stop.Data, "stop|scan-token") {
		t.Fatalf("unexpected stop control: %#v", stop)
	}

	session.running = false
	_, markup = formatAudioCheckCard(session)
	if got := markup.InlineKeyboard[len(markup.InlineKeyboard)-1][0].Text; got != "继续体检" {
		t.Errorf("stopped full scan button = %q", got)
	}
}

func TestAudioCheckFindingOffersTrashConfirmation(t *testing.T) {
	session := audioCheckSession{
		token: "scan-token",
		report: audioCheckReport{
			total: 1, checked: 1,
			findings: []audioCheckFinding{{
				file: web.FileEntry{Name: "Artist - Song.aac", Artist: "Artist"},
				Result: audioquality.Result{
					Title: "Song", Artist: "Artist", Codec: "aac", Bitrate: 96,
				},
			}},
		},
	}
	_, markup := formatAudioCheckCard(session)
	trash := findAudioCheckButton(markup, "🗑 加入回收站")
	if trash == nil || !strings.HasSuffix(trash.Data, "trash|scan-token") {
		t.Fatalf("finding card trash button = %#v", markup.InlineKeyboard)
	}

	session.confirmTrash = "source"
	text, markup := formatAudioCheckCard(session)
	if !strings.Contains(text, "加入 Navidrome 回收站歌单") {
		t.Fatalf("missing trash confirmation: %s", text)
	}
	if findAudioCheckButton(markup, "确认加入回收站") == nil || findAudioCheckButton(markup, "返回") == nil {
		t.Fatalf("trash confirmation controls = %#v", markup.InlineKeyboard)
	}
	if findAudioCheckButton(markup, "▶️ 试听") != nil {
		t.Fatal("trash confirmation kept the playback action")
	}
}

func TestAudioCheckTrashActionOpensConfirmation(t *testing.T) {
	t.Chdir(t.TempDir())
	api, calls := checkTestBot(t)
	app := checkTestApp(t, api)
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}, Sender: &tb.User{ID: 7}}
	session := audioCheckSession{
		token: "scan-token", expires: time.Now().Add(time.Minute), owner: 7, message: message,
		report: audioCheckReport{
			total: 1, checked: 1,
			findings: []audioCheckFinding{{
				file: web.FileEntry{Path: "Artist/Song.flac", Name: "Song.flac"},
				Result: audioquality.Result{
					Title: "Song", Artist: "Artist", Codec: "aac", Bitrate: 96,
				},
			}},
		},
	}
	app.audioCheckSessions = map[int64]audioCheckSession{7: session}
	api.Handle(&audioCheckEndpoint, app.HandleAudioCheckCallback)
	update := tb.Update{Callback: &tb.Callback{
		ID: "callback", Data: "\faudio_check|trash|" + session.token,
		Sender: &tb.User{ID: 7}, Message: message,
	}}
	callback := &audioCheckCallbackTestContext{
		Context: app.bot.NewContext(update), args: []string{"trash", session.token},
		sender: &tb.User{ID: 7}, chat: message.Chat, message: message,
	}
	if err := app.HandleAudioCheckCallback(callback); err != nil {
		t.Fatal(err)
	}
	app.audioCheckMu.Lock()
	current := app.audioCheckSessions[7]
	app.audioCheckMu.Unlock()
	if current.confirmTrash != "source" {
		t.Fatalf("trash action did not open confirmation: %+v", current)
	}
	_ = checkWait(t, calls, "editMessageText", func(call checkCall) bool {
		return strings.Contains(call.markup, "确认加入回收站")
	})
}

func TestAudioCheckTrashMissingWebDAVFileUpdatesOriginalCard(t *testing.T) {
	t.Chdir(t.TempDir())
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" || r.URL.Path != "/music/Artist/Song.m4a" {
			t.Errorf("unexpected WebDAV request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer dav.Close()
	api, calls := checkTestBot(t)
	app := checkTestApp(t, api)
	app.cfg.Tidy.Mode = 2
	app.cfg.WebDAV = &config.WebDAVConfig{WebDAVUrl: dav.URL, WebDAVDir: "music"}
	oldDAV := core.GlobalWebDAV
	core.GlobalWebDAV = &core.WebDAV{Config: app.cfg.WebDAV, Client: gowebdav.NewClient(dav.URL, "", "")}
	t.Cleanup(func() { core.GlobalWebDAV = oldDAV })
	library, err := audioCheckLibrary(app.cfg)
	if err != nil {
		t.Fatal(err)
	}
	user := &tb.User{ID: 7}
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}
	app.setAudioCheckSession(audioCheckSession{
		token: "confirm-token", expires: time.Now().Add(time.Minute), owner: user.ID,
		message: message, library: library, confirmTrash: "source",
		report: audioCheckReport{total: 1, checked: 1, findings: []audioCheckFinding{{
			file:   web.FileEntry{Path: "/Artist/Song.m4a", Name: "Song.m4a", Size: 100},
			Result: audioquality.Result{Title: "Song", Artist: "Artist", Codec: "aac", Bitrate: 96},
		}}},
	})
	api.Handle(&audioCheckEndpoint, app.HandleAudioCheckCallback)
	confirm := func() {
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{
			ID: "callback", Data: "\faudio_check|confirm|confirm-token", Sender: user, Message: message,
		}})
	}
	confirm()
	for _, method := range []string{"answerCallbackQuery", "editMessageText"} {
		select {
		case call := <-calls:
			if call.method != method {
				t.Fatalf("got %s, want %s", call.method, method)
			}
			if method == "editMessageText" && (call.messageID != "42" || !strings.Contains(call.text, "已找不到原文件") ||
				!strings.Contains(call.markup, "暂不处理") || strings.Contains(call.markup, "确认加入回收站")) {
				t.Fatalf("unexpected recovery card: %+v", call)
			}
		default:
			t.Fatalf("missing %s", method)
		}
	}
	confirm()
	checkWait(t, calls, "answerCallbackQuery", nil)
	if len(calls) != 0 {
		t.Fatal("replaying the old confirmation changed the card")
	}
	if current, _ := app.liveAudioCheckBinding(7); current.processed != 0 || len(current.trashed) != 0 {
		t.Fatalf("missing file was marked as trashed: %+v", current)
	}
}

func TestTrashAudioCheckCopyAddsAndVerifiesTheSong(t *testing.T) {
	songID := "song-1"
	added := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/login":
			writeJSON(t, w, map[string]string{"token": "nav-token"})
		case "/api/song":
			if r.URL.Query().Get("path") != "Artist/Album/Song.mp3" {
				t.Errorf("Navidrome path = %q", r.URL.Query().Get("path"))
			}
			writeJSON(t, w, []map[string]any{{"id": songID, "path": "Artist/Album/Song.mp3"}})
		case "/api/StartActionAndWait":
			var request oliveTinActionRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Fatal(err)
			}
			switch request.ActionID {
			case "playlist_tracks":
				ids := "[]"
				paths := "[]"
				count := 0
				if added {
					ids = `["song-1"]`
					paths = `["Artist/Album/Song.mp3"]`
					count = 1
				}
				stdout := fmt.Sprintf(`[{"playlist_name":"回收站","track_ids":%s,"file_paths":%s,"track_count":%d}]`, ids, paths, count)
				writeJSON(t, w, map[string]any{"logEntry": map[string]any{"exitCode": 0, "stdout": stdout}})
			case "playlists_without_track":
				stdout := `[{"playlist_id":"trash-1","playlist_name":"回收站"}]`
				if added {
					stdout = "[]"
				}
				writeJSON(t, w, map[string]any{"logEntry": map[string]any{"exitCode": 0, "stdout": stdout}})
			default:
				t.Errorf("unexpected OliveTin action %q", request.ActionID)
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/api/playlist/trash-1/tracks":
			added = true
			writeJSON(t, w, map[string]int{"added": 1})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	cfg := &config.Config{PlaylistOrganizer: &config.PlaylistOrganizerConfig{
		OliveTinURL:       server.URL,
		NavidromeURL:      server.URL,
		NavidromeUsername: "nav-user",
		NavidromePassword: "nav-pass",
	}}
	file := web.FileEntry{Path: "Artist/Album/Song.mp3"}
	if err := trashAudioCheckCopy(t.Context(), cfg, file, nil); err != nil {
		t.Fatal(err)
	}
	if !added {
		t.Fatal("song was not added to the recycle bin playlist")
	}
}

func findAudioCheckButton(markup *tb.ReplyMarkup, label string) *tb.InlineButton {
	if markup == nil {
		return nil
	}
	for row := range markup.InlineKeyboard {
		for index := range markup.InlineKeyboard[row] {
			if markup.InlineKeyboard[row][index].Text == label {
				return &markup.InlineKeyboard[row][index]
			}
		}
	}
	return nil
}

type audioCheckCallbackTestContext struct {
	tb.Context
	args    []string
	sender  *tb.User
	chat    *tb.Chat
	message *tb.Message
	answer  *tb.CallbackResponse
}

func (c *audioCheckCallbackTestContext) Args() []string       { return c.args }
func (c *audioCheckCallbackTestContext) Sender() *tb.User     { return c.sender }
func (c *audioCheckCallbackTestContext) Chat() *tb.Chat       { return c.chat }
func (c *audioCheckCallbackTestContext) Message() *tb.Message { return c.message }
func (c *audioCheckCallbackTestContext) Respond(response ...*tb.CallbackResponse) error {
	if len(response) > 0 {
		c.answer = response[0]
	}
	return nil
}

func TestAudioCheckStopCallbackCancelsCurrentRun(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}
	app := &BotApp{
		cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"7"}}},
		audioCheckSessions: map[int64]audioCheckSession{7: {
			token: "token", expires: time.Now().Add(time.Minute), owner: 7, message: message, running: true,
		}},
		audioCheckDone: make(chan struct{}), audioCheckCancel: cancel,
	}
	if err := persistAudioCheckSession(app.audioCheckSessions[7]); err != nil {
		t.Fatal(err)
	}
	callback := &audioCheckCallbackTestContext{
		args: []string{"stop", "token"}, sender: &tb.User{ID: 7}, chat: message.Chat,
		message: message,
	}
	if err := app.HandleAudioCheckCallback(callback); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != context.Canceled {
		t.Fatalf("stop callback did not cancel run: %v", ctx.Err())
	}
	if callback.answer == nil || !strings.Contains(callback.answer.Text, "正在停止") {
		t.Fatalf("stop callback response = %#v", callback.answer)
	}
	store, err := audioquality.Open(storage.DefaultDatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	records, err := store.Sessions(t.Context())
	if err != nil || len(records) != 1 || records[0].Phase != audioquality.SessionPaused {
		t.Fatalf("stop was not saved: %+v, %v", records, err)
	}
}

func TestCachedAudioCheckReportShowsCompletedFindingsWhenIndexStops(t *testing.T) {
	store, err := audioquality.Open(filepath.Join(t.TempDir(), "audio-check.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item := audioquality.CachedResult{
		FileVersion: audioquality.FileVersion{Path: "Artist/Album/Song.mp3", Size: 123, Mod: time.Now().UnixNano()},
		Result:      audioquality.Result{Title: "Song", Artist: "Artist", Album: "Album", Codec: "mp3", Bitrate: 96},
	}
	if err := store.Save(t.Context(), "library", item); err != nil {
		t.Fatal(err)
	}
	report, err := cachedAudioCheckReport(t.Context(), store, "library", 7)
	if err != nil {
		t.Fatal(err)
	}
	if !report.resumeAvailable || report.total != 1 || report.checked != 1 || len(report.findings) != 1 {
		t.Fatalf("cached partial report = %#v", report)
	}
	if report.findings[0].file.Path != item.Path || report.findings[0].Bitrate != 96 {
		t.Fatalf("cached finding was not restored: %#v", report.findings[0])
	}
}

func writeAudioCheckFingerprintFixture(t *testing.T) string {
	t.Helper()
	for _, tool := range []string{"ffprobe", "ffmpeg", "fpcalc"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("requires " + tool)
		}
	}
	file := filepath.Join(t.TempDir(), "recording.flac")
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "anoisesrc=seed=23:d=12", "-c:a", "flac", file)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create fingerprint fixture: %v %s", err, output)
	}
	return file
}

func TestAudioCheckWebDAVReusesFileAndHandlesPartialTransfers(t *testing.T) {
	fixture := writeAudioCheckFingerprintFixture(t)
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var downloads, listings atomic.Int32
	var partial, blockListing atomic.Bool
	var blockDownload atomic.Bool
	downloadStarted := make(chan struct{}, 1)
	releaseDownload := make(chan struct{}, 1)
	listingStarted := make(chan struct{}, 1)
	releaseListing := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "OPTIONS":
			w.WriteHeader(http.StatusOK)
		case r.Method == "PROPFIND":
			if blockListing.Load() && r.Header.Get("Depth") == "1" {
				_, _ = io.Copy(io.Discard, r.Body)
				listingStarted <- struct{}{}
				select {
				case <-r.Context().Done():
				case <-releaseListing:
				}
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:">`)
			if r.URL.Path == "/library/" || r.URL.Path == "/library" {
				if r.Header.Get("Depth") == "1" {
					listings.Add(1)
				}
				fmt.Fprint(w, `<d:response><d:href>/library/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
			}
			fmt.Fprintf(w, `<d:response><d:href>/library/song.flac</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>%d</d:getcontentlength><d:getlastmodified>Sat, 21 Nov 2026 12:00:00 GMT</d:getlastmodified></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, len(data))
		case r.Method == "GET" && r.URL.Path == "/library/song.flac":
			downloads.Add(1)
			if blockDownload.Load() {
				select {
				case downloadStarted <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-releaseDownload:
				}
			}
			if partial.Load() {
				_, _ = w.Write(data[:len(data)/2])
			} else {
				_, _ = w.Write(data)
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	defer close(releaseListing)
	cfg := &config.Config{
		Tidy:              &config.TidyConfig{Mode: 2},
		WebDAV:            &config.WebDAVConfig{WebDAVDir: "library", WebDAVUrl: server.URL},
		PlaylistOrganizer: &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "password"},
	}
	old := core.GlobalWebDAV
	client := gowebdav.NewClient(server.URL, "", "")
	if err := client.Connect(); err != nil {
		t.Fatal(err)
	}
	core.GlobalWebDAV = &core.WebDAV{Config: cfg.WebDAV, Client: client}
	t.Cleanup(func() { core.GlobalWebDAV = old })
	store, err := audioquality.Open(filepath.Join(t.TempDir(), "audio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	fingerprints, err := audiodupe.Open(filepath.Join(t.TempDir(), "fingerprints.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer fingerprints.Close()
	load := func(library string) *audioCheckScanState {
		t.Helper()
		state, err := newAudioCheckScanState(ctx, cfg, store, library, 1, true)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	scan := func(state *audioCheckScanState, library string) {
		t.Helper()
		finding, err := state.scanNext(ctx, cfg, store, fingerprints, audioCheckSession{library: library}, func(audioCheckReport) {})
		if err != nil || finding != nil {
			t.Fatalf("finding = %+v, err = %v", finding, err)
		}
	}
	state := load("webdav")
	scan(state, "webdav")
	scan(state, "webdav")
	if downloads.Load() != 1 || listings.Load() != 1 || state.report.checked != 1 || state.report.unfingerprinted != 0 {
		t.Fatalf("inspection and fingerprint should share one download and one directory snapshot: %+v, GET=%d PROPFIND=%d", state.report, downloads.Load(), listings.Load())
	}
	scan(load("webdav"), "webdav")
	if downloads.Load() != 1 {
		t.Fatalf("unchanged WebDAV file downloaded again: %d", downloads.Load())
	}
	// A short read is a transfer failure, not a verdict on the audio: it must
	// not be counted as unreadable, and the next scan must try again instead
	// of trusting the cached result.
	partial.Store(true)
	before := downloads.Load()
	state = load("partial-transfer")
	scan(state, "partial-transfer")
	if state.report.deferred != 1 || state.report.unreadable != 0 || state.report.checked != 0 {
		t.Fatalf("short WebDAV read should be deferred, not reported as damage: %+v", state.report)
	}
	if downloads.Load() != before+1 {
		t.Fatalf("short read should have downloaded once: GET=%d", downloads.Load())
	}
	state = load("partial-transfer")
	scan(state, "partial-transfer")
	if downloads.Load() != before+2 {
		t.Fatalf("a transfer failure must be retried on the next scan: GET=%d", downloads.Load())
	}
	blockListing.Store(true)
	listingCtx, cancelListing := context.WithCancel(ctx)
	defer cancelListing()
	listed := make(chan error, 1)
	go func() {
		_, err := newAudioCheckScanState(listingCtx, cfg, store, "webdav", 1, true)
		listed <- err
	}()
	select {
	case <-listingStarted:
		cancelListing()
	case <-ctx.Done():
		t.Fatal("WebDAV listing did not start")
	}
	select {
	case err := <-listed:
		if err != context.Canceled {
			t.Fatalf("canceling the listing returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled WebDAV listing did not return")
	}

	t.Run("continue retries deferred transfer on the live card", func(t *testing.T) {
		t.Chdir(t.TempDir())
		blockListing.Store(false)
		api, calls := checkTestBot(t)
		app := checkTestApp(t, api)
		app.cfg.Tidy = cfg.Tidy
		app.cfg.WebDAV = cfg.WebDAV
		t.Cleanup(app.stopAudioCheck)
		api.Handle("/audio_check", app.AudioCheckCommand)
		api.Handle(&audioCheckEndpoint, app.HandleAudioCheckCallback)
		chat := &tb.Chat{ID: 7, Type: tb.ChatPrivate}
		user := &tb.User{ID: 7}
		command := func() {
			api.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 90, Text: "/audio_check", Sender: user, Chat: chat}})
		}
		command()
		first := checkWait(t, calls, "editMessageText", nil)
		waitForAudioCheckScan(t, app)
		if !strings.Contains(first.text, "已检查 0/1 首") || !strings.Contains(first.text, "1 首没能取到文件") {
			t.Fatalf("transfer failure did not produce a retryable summary: %+v", first)
		}
		var markup tb.ReplyMarkup
		if err := json.Unmarshal([]byte(first.markup), &markup); err != nil {
			t.Fatal(err)
		}
		if len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 1 || markup.InlineKeyboard[0][0].Text != "继续体检" {
			t.Fatalf("retry control missing: %+v", markup)
		}
		beforeDownloads, beforeListings := downloads.Load(), listings.Load()
		partial.Store(false)
		blockDownload.Store(true)
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "retry", Sender: user,
			Message: &tb.Message{ID: 101, Chat: chat}, Data: markup.InlineKeyboard[0][0].Data}})
		select {
		case <-downloadStarted:
		case <-time.After(6 * time.Second):
			t.Fatal("continue did not retry the failed WebDAV read")
		}
		command()
		checkWait(t, calls, "sendMessage", func(c checkCall) bool {
			return strings.Contains(c.text, "正在检查") && strings.Contains(c.markup, "停止")
		})
		close(releaseDownload)
		result := checkWait(t, calls, "editMessageText", func(c checkCall) bool {
			return strings.Contains(c.text, "已检查 1/1 首")
		})
		waitForAudioCheckScan(t, app)
		if result.messageID != "102" || strings.Contains(result.markup, "继续体检") ||
			downloads.Load() != beforeDownloads+1 || listings.Load() != beforeListings+1 {
			t.Fatalf("expected one retry and the completed result on the moved card: %+v, GET=%d, listings=%d",
				result, downloads.Load()-beforeDownloads, listings.Load()-beforeListings)
		}
	})
}

func TestAudioCheckOnlyUsesTheSameSourceAndEditionForDuration(t *testing.T) {
	original := "https://music.163.com/song?id=10"
	tags := audioquality.Result{Title: "同名 Live", Artist: "歌手", Album: "演唱会"}
	items := []web.SearchResultItem{
		{URL: "https://music.163.com/song?id=11", Name: tags.Title, Artists: tags.Artist, Album: tags.Album, DurationSec: 300},
		{URL: original, Name: "同名", Artists: tags.Artist, Album: tags.Album, DurationSec: 260},
		{URL: original, Name: tags.Title, Artists: tags.Artist, Album: "其他专辑", DurationSec: 250},
		{URL: original, Name: tags.Title, Artists: tags.Artist, Album: tags.Album, DurationSec: 180},
	}
	if got := matchingAudioSourceDuration(original, tags, items[:3]); got != 0 {
		t.Fatalf("different source or recording used as reference: %.1f", got)
	}
	if got := matchingAudioSourceDuration(original, tags, items); got != 180 {
		t.Fatalf("exact reference missed: %.1f", got)
	}
}

func TestAudioCheckUsesFilenameForDamagedSongWithoutTags(t *testing.T) {
	finding := audioCheckFinding{file: web.FileEntry{Name: "Artist - Song.flac"}, Result: audioquality.Result{Damaged: true}}
	song := finding.musicAction("/music/Artist - Song.flac", 1)
	if song.title != "Song" || song.artist != "Artist" {
		t.Fatalf("could not reconstruct an alternate source query: %#v", song)
	}
}

func TestAudioCheckReplacesAnUneditableResultCard(t *testing.T) {
	t.Chdir(t.TempDir())
	requests := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			requests <- "edit"
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`)
			return
		}
		requests <- "send"
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":43,"chat":{"id":7,"type":"private"}}}`)
	}))
	defer server.Close()
	bot, err := tb.NewBot(tb.Settings{Offline: true, Token: "1:test", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	original := audioCheckSession{owner: 7, index: 1, library: "test", message: &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7}}}
	app := &BotApp{}
	started := time.Now()
	if err := app.presentAudioCheck(bot, original); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || <-requests != "edit" || <-requests != "send" {
		t.Fatal("expected one edit followed by a replacement card")
	}
	session := app.audioCheckSessions[7]
	if session.message.ID != 43 || session.index != 0 || session.token == "" {
		t.Fatalf("replacement session = %+v", session)
	}
	if session.expires.Before(started.Add(12*time.Hour)) || session.expires.After(time.Now().Add(12*time.Hour)) {
		t.Fatalf("replacement expiry = %v, want 12 hours after presentation", session.expires)
	}
	store, err := audioquality.Open(storage.DefaultDatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	records, err := store.Sessions(t.Context())
	if err != nil || len(records) != 1 {
		t.Fatalf("saved replacement sessions = %v, %v", records, err)
	}
	restored, err := decodeAudioCheckSession(records[0])
	if err != nil || restored.message.ID != 43 || restored.token != session.token || restored.expires.Unix() != session.expires.Unix() {
		t.Fatalf("restored replacement = %+v, %v", restored, err)
	}
}

func TestAudioCheckCardHidesTailGlitches(t *testing.T) {
	session := audioCheckSession{
		token: "card",
		report: audioCheckReport{
			total: 2, checked: 1, unreadable: 1,
			findings: []audioCheckFinding{{
				file:   web.FileEntry{Name: "A - Song.flac", Artist: "A"},
				Result: audioquality.Result{Title: "Song", Artist: "A", Codec: "flac", Damaged: true, Duration: 264.736, Decoded: 264.707},
			}},
		},
	}
	text, _ := formatAudioCheckCard(session)
	if strings.Contains(text, "文件损坏") || strings.Contains(text, "Song") || strings.Contains(text, "未能检查") {
		t.Fatal(text)
	}
	if !strings.Contains(text, "已检查的文件暂未发现问题") || !strings.Contains(text, "暂时没读到") {
		t.Fatal(text)
	}
	session.report.findings[0].Result = audioquality.Result{Title: "Cut", Artist: "A", Codec: "flac", Damaged: true, Duration: 200, Decoded: 120}
	text, _ = formatAudioCheckCard(session)
	if !strings.Contains(text, "文件损坏") || !strings.Contains(text, "解码 2:00／标注 3:20") {
		t.Fatal(text)
	}
}

func TestAudioCheckCardShowsCompactAudioInfoAndIssueSummary(t *testing.T) {
	session := audioCheckSession{
		token: "card",
		report: audioCheckReport{
			total: 8, checked: 8, lowBitrate: 2, damaged: 1, incomplete: 1, duplicates: 3,
			findings: []audioCheckFinding{{
				file:   web.FileEntry{Name: "song.flac", Size: 16*1024*1024 + 512*1024},
				Result: audioquality.Result{Title: "Song", Artist: "Artist", Codec: "flac", Bitrate: 320, Duration: 245, Damaged: true, Decoded: 240},
			}},
		},
	}
	text, markup := formatAudioCheckCard(session)
	if !strings.Contains(text, "FLAC · 320 kbps · 4:05 · 16.5 MB") {
		t.Errorf("finding card is missing audio info: %s", text)
	}
	if !buttonTexts(markup)["暂不处理"] || !buttonTexts(markup)["确认正常"] {
		t.Fatalf("finding actions are unclear: %v", buttonRowTexts(markup))
	}
	summary := audioCheckReport{total: 8, checked: 8, lowBitrate: 2, damaged: 1, incomplete: 1, duplicates: 3}
	text, _ = formatAudioCheckCard(audioCheckSession{token: "done", report: summary})
	for _, want := range []string{"低码率 2 首 · 文件损坏 1 首", "疑似缺尾 1 首 · 重复录音 3 组"} {
		if !strings.Contains(text, want) {
			t.Errorf("summary card is missing %q: %s", want, text)
		}
	}
}

func TestAudioCheckCardDistinguishesAnalysisTimeout(t *testing.T) {
	report := audioCheckReport{total: 2, checked: 1}
	report.countUnreadable(audioquality.CachedResult{Result: audioquality.Result{Unreadable: true, TimedOut: true}})
	text, _ := formatAudioCheckCard(audioCheckSession{report: report})
	if !strings.Contains(text, "已检查 1/2 首") || !strings.Contains(text, "1 首音频分析超时") ||
		strings.Contains(text, "暂时没读到") || strings.Contains(text, "损坏") {
		t.Fatalf("timeout misclassified on the summary card: %s", text)
	}
}

func TestAudioCheckReviewsDuplicateBeforeScanningNextFile(t *testing.T) {
	fixture := writeAudioCheckFingerprintFixture(t)
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"a.flac", "b.flac"} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "c.flac"), []byte("broken audio"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Tidy: &config.TidyConfig{Mode: 1, DistDir: dir}}
	database := filepath.Join(t.TempDir(), "audit.sqlite")
	store, err := audioquality.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	fingerprints, err := audiodupe.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer fingerprints.Close()
	ctx := t.Context()
	state, err := newAudioCheckScanState(ctx, cfg, store, "library", 7, true)
	if err != nil {
		t.Fatal(err)
	}
	session := audioCheckSession{library: "library", owner: 7}
	progress := func(audioCheckReport) {}
	finding, err := state.scanNext(ctx, cfg, store, fingerprints, session, progress)
	if err != nil || finding == nil || finding.duplicate == nil || finding.duplicate.Kind != audiodupe.KindSame || state.cursor != 2 {
		t.Fatalf("expected the duplicate before reading c.flac, cursor=%d, finding=%+v, err=%v", state.cursor, finding, err)
	}
	cached, err := store.Results(ctx, "library", 7)
	if err != nil || len(cached) != 2 {
		t.Fatalf("expected exactly two inspected files, got %d, err=%v", len(cached), err)
	}
	pair := audioCheckFilePair(finding.file, finding.duplicate.File)
	review := audioquality.DuplicateReview{First: pair.First, Second: pair.Second}
	if err := store.SaveDuplicateReview(ctx, "library", 7, review); err != nil {
		t.Fatal(err)
	}
	state.duplicates.review(review)
	finding, err = state.scanNext(ctx, cfg, store, fingerprints, session, progress)
	if err != nil || finding == nil || finding.file.Name != "c.flac" || !finding.Damaged {
		t.Fatalf("continue did not reach the next finding: %+v, %v", finding, err)
	}
	session.skipped = map[audioquality.FileVersion]struct{}{audioFileVersion(finding.file): {}}
	state, err = newAudioCheckScanState(ctx, cfg, store, "library", 7, true)
	if err != nil {
		t.Fatal(err)
	}
	finding, err = state.scanNext(ctx, cfg, store, fingerprints, session, progress)
	if err != nil || finding != nil {
		t.Fatalf("a reviewed pair reappeared after reloading the index: %+v, %v", finding, err)
	}
}

func TestAudioCheckDuplicateCardExplainsMatchAndComparison(t *testing.T) {
	button := func(text, unique string) tb.Btn { return tb.Btn{Text: text, Unique: unique} }
	base := audioCheckFinding{
		file:   web.FileEntry{Path: "Music/A.flac", Name: "A.flac", Size: 8 * 1024 * 1024},
		Result: audioquality.Result{Bitrate: 900, Duration: 210},
	}
	base.duplicate = &audioCheckDuplicate{
		File:       web.FileEntry{Path: "Music/B.flac", Name: "B.flac", Size: 5 * 1024 * 1024},
		Result:     audioquality.Result{},
		Kind:       audiodupe.KindSame,
		Similarity: .98,
	}
	base.duplicate.Result.Bitrate = 320
	base.duplicate.Result.Duration = 208
	text, markup := formatAudioCheckDuplicate(audioCheckSession{}, base, &tb.ReplyMarkup{}, button)
	for _, want := range []string{"指纹匹配度 98%", "很可能是同一录音", "A 时长更长", "A 标注码率更高", "A 文件更大"} {
		if !strings.Contains(text, want) {
			t.Errorf("duplicate card lacks %q: %s", want, text)
		}
	}
	buttons := buttonTexts(markup)
	for _, want := range []string{"保留两版", "暂不处理", "A 移入回收站"} {
		if !buttons[want] {
			t.Errorf("duplicate card lacks button %q", want)
		}
	}

	base.duplicate.Kind = audiodupe.KindSimilar
	text, _ = formatAudioCheckDuplicate(audioCheckSession{}, base, &tb.ReplyMarkup{}, button)
	if !strings.Contains(text, "可能是同曲不同版本") || strings.Contains(text, "很可能是同一录音") {
		t.Fatalf("similar-version guidance is unclear: %s", text)
	}
}

func TestAudioCheckFinishedCardClosesDurableSessionThroughTelegram(t *testing.T) {
	t.Chdir(t.TempDir())
	api, calls := maintTestBot(t)
	app := maintTestApp(t, api)
	api.Handle(&audioCheckEndpoint, app.HandleAudioCheckCallback)
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}
	session := audioCheckSession{token: "finished", owner: 7, message: message, expires: time.Now().Add(time.Minute), report: audioCheckReport{total: 10, checked: 10}}
	app.setAudioCheckSession(session)
	if err := persistAudioCheckSession(session); err != nil {
		t.Fatal(err)
	}
	text, markup := formatAudioCheckCard(session)
	if !strings.Contains(text, "本轮检查完成") || !buttonTexts(markup)["结束"] || !buttonTexts(markup)["再检查一轮"] || buttonTexts(markup)["继续体检"] {
		t.Fatalf("finished card: %s %#v", text, markup)
	}
	click := func(token string) {
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "close", Sender: &tb.User{ID: 7}, Message: message, Data: "\faudio_check|close|" + token}})
	}
	click("stale")
	maintWait(t, calls, "answerCallbackQuery", func(call maintCall) bool { return strings.Contains(call.text, "已更新") })
	click(session.token)
	maintWait(t, calls, "editMessageText", func(call maintCall) bool { return strings.Contains(call.text, "已结束") })
	if _, ok := app.audioCheckSessions[7]; ok {
		t.Fatal("finished session remains in memory")
	}
	store, err := audioquality.Open(storage.DefaultDatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	records, err := store.Sessions(t.Context())
	if err != nil || len(records) != 0 {
		t.Fatalf("finished session would be restored: %v, %v", records, err)
	}
	click(session.token)
	maintWait(t, calls, "answerCallbackQuery", func(call maintCall) bool { return strings.Contains(call.text, "已过期") })
}
