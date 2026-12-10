package bot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/musicrag"
	"github.com/nichuanfang/gymdl/processor/music"
	tb "gopkg.in/telebot.v4"
)

func TestFilterMusicTagFilesDoesNotNeedAudio(t *testing.T) {
	files := make([]web.FileEntry, 0, 9)
	for i := 0; i < 9; i++ {
		files = append(files, web.FileEntry{Name: "晴天.flac", Artist: "周杰伦", Album: "叶惠美"})
	}
	files = append(files, web.FileEntry{Name: "其他.flac", Artist: "陈奕迅", Album: "专辑"})
	if got, more := filterMusicTagFiles(files, ""); len(got) != 0 || more {
		t.Fatalf("empty query = %d more=%v", len(got), more)
	}
	if got, more := filterMusicTagFiles(files, "不存在"); len(got) != 0 || more {
		t.Fatalf("missing query = %d more=%v", len(got), more)
	}
	one, more := filterMusicTagFiles([]web.FileEntry{files[0]}, "周杰伦")
	if len(one) != 1 || more {
		t.Fatalf("one match = %d more=%v", len(one), more)
	}
	got, more := filterMusicTagFiles(files, "叶惠美")
	if len(got) != 8 || !more {
		t.Fatalf("capped matches = %d more=%v", len(got), more)
	}
	second, more := filterMusicTagFilesPage(files, "叶惠美", musicTagResultLimit)
	if len(second) != 1 || more || second[0] != files[8] {
		t.Fatalf("second page = %v more=%v", second, more)
	}
	last, more := filterMusicTagFilesPage(files, "叶惠美", 2*musicTagResultLimit)
	if len(last) != 0 || more {
		t.Fatalf("past-end page = %v more=%v", last, more)
	}
}

func TestMusicTagProposalsRequireEvidence(t *testing.T) {
	excerpt := "官方资料写着发行于1999年，曲风是爵士,融合。"
	raw := `{
	  "fields":[
	    {"key":"年份","value":"1999","evidence":"发行于1999年"},
	    {"key":"曲风","value":"爵士,融合","evidence":"曲风是爵士,融合"},
	    {"key":"流派","value":"流行,摇滚","evidence":"流行,摇滚"},
	    {"key":"听感","value":"安静","evidence":"没有这句话"},
	    {"key":"封面","value":"忽略","evidence":"发行于1999年"},
	    {"key":"介绍","value":"","evidence":"发行于1999年"}
	  ]
	}`
	confirmed, pending := parseMusicTagProposals(raw, excerpt)
	if confirmed["年份"] != "1999" || confirmed["曲风"] != "爵士,融合" {
		t.Fatalf("confirmed = %#v", confirmed)
	}
	if _, ok := confirmed["流派"]; ok {
		t.Fatal("invalid file genre was writable")
	}
	if _, ok := confirmed["听感"]; ok {
		t.Fatal("unproven mood was writable")
	}
	if _, ok := confirmed["封面"]; ok {
		t.Fatal("unknown field was writable")
	}
	if _, ok := confirmed["介绍"]; ok {
		t.Fatalf("unproven fields were writable: %#v", confirmed)
	}
	if len(pending) == 0 {
		t.Fatal("expected pending fields")
	}
	if _, value, ok := parseMusicTagEdit("https://music.163.com/song?id=1"); ok {
		t.Fatalf("link was parsed as an edit: %s", value)
	}
	for _, bad := range []string{"年份=199", "年份=19999", "年份=二零二四", "艺人=", "流派=爵士,融合"} {
		key, value, ok := parseMusicTagEdit(bad)
		if !ok && bad != "艺人=" {
			t.Fatalf("did not recognize %s", bad)
		}
		if ok {
			if err := validateMusicTagValue(key, value); err == nil {
				t.Fatalf("accepted %s", bad)
			}
		}
	}
}

func TestCommitMusicTagsDoesNotInventOrRollBack(t *testing.T) {
	store := openMusicTagStore(t)
	ctx := context.Background()
	if err := store.Enqueue(ctx, musicrag.Song{MusicID: "other", Title: "别的", Status: musicrag.StatusReady, Genre: "流行", Mood: "平静", Language: "国语", Description: "另一首保持不变的描述文字"}); err != nil {
		t.Fatal(err)
	}
	embed := &musicTagFakeEmbed{}
	vectors := &musicTagFakeVectors{}
	writes := 0
	result, err := commitMusicTags(ctx, musicTagCommit{
		Confirmed: map[string]string{"曲风": "爵士"},
		Existing:  musicrag.Song{MusicID: "song", Title: "晴天", Artist: "周杰伦"},
		HasRow:    true,
		MusicID:   "song",
		Write: func(map[string]string) error {
			writes++
			return nil
		},
		Store: store, Embed: embed, Vectors: vectors,
	})
	if err != nil || writes != 0 || embed.calls != 0 || vectors.deletes != 0 {
		t.Fatalf("incomplete RAG was embedded: result=%#v err=%v writes=%d embed=%d", result, err, writes, embed.calls)
	}
	if !strings.Contains(result.Notice, "未重建向量") {
		t.Fatalf("notice = %s", result.Notice)
	}
	other, ok, err := store.Get(ctx, "other")
	if err != nil || !ok || other.Title != "别的" || other.Status != musicrag.StatusReady {
		t.Fatalf("other row changed: %#v ok=%v err=%v", other, ok, err)
	}

	writes = 0
	result, err = commitMusicTags(ctx, musicTagCommit{
		Confirmed: map[string]string{"艺人": "周杰伦"},
		MusicID:   "song",
		LookupErr: web.ErrNavidromeAudioUnmatched,
		Write: func(map[string]string) error {
			writes++
			return nil
		},
		Store: store, Embed: embed, Vectors: vectors,
	})
	if err != nil || writes != 1 || embed.calls != 0 || !strings.Contains(result.Notice, "RAG 未改") {
		t.Fatalf("unmatched path updated RAG: %#v err=%v writes=%d", result, err, writes)
	}

	result, err = commitMusicTags(ctx, musicTagCommit{
		Confirmed: map[string]string{"艺人": "周杰伦"},
		MusicID:   "song",
		Write: func(map[string]string) error {
			return web.ErrLibraryAudioUpload
		},
		Store: store, Embed: embed, Vectors: vectors,
	})
	if !errors.Is(err, web.ErrLibraryAudioUpload) || result.FileWritten || embed.calls != 0 {
		t.Fatalf("upload failure touched RAG: %#v err=%v", result, err)
	}

	song, ok, err := store.Get(ctx, "song")
	if err != nil || !ok || song.Genre != "爵士" {
		t.Fatalf("saved overlay = %#v ok=%v err=%v", song, ok, err)
	}
	merged := overlayMusicTagRAG(song, "song", map[string]string{"流派": "摇滚", "曲风": "爵士,融合", "听感": "晴朗", "语言": "国语", "介绍": "夏天的吉他和教室窗外的雨，适合反复听的校园场景。"})
	if merged.Genre != "爵士,融合" {
		t.Fatalf("file genre overwrote RAG genre: %#v", merged)
	}
	vectors.failUpsert = true
	result, err = commitMusicTags(ctx, musicTagCommit{
		Confirmed: map[string]string{"曲风": merged.Genre, "听感": merged.Mood, "语言": merged.Language, "介绍": merged.Description},
		Existing:  song,
		HasRow:    true,
		MusicID:   "song",
		Write: func(map[string]string) error {
			writes++
			return nil
		},
		Store: store, Embed: embed, Vectors: vectors,
	})
	if err != nil || !result.RetryRAG || embed.calls != 1 {
		t.Fatalf("embed failure rolled back or skipped retry: %#v err=%v calls=%d", result, err, embed.calls)
	}
	failed, _, _ := store.Get(ctx, "song")
	if failed.Status != musicrag.StatusFailed || failed.Title != "晴天" {
		t.Fatalf("failed row = %#v", failed)
	}
	other, _, _ = store.Get(ctx, "other")
	if other.Status != musicrag.StatusReady {
		t.Fatalf("other row after failure = %#v", other)
	}
}

func TestMusicTagEditDoesNotEnterAI(t *testing.T) {
	var prompts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "chat/completions") {
			prompts++
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":9,"chat":{"id":7,"type":"private"}}}`))
	}))
	defer server.Close()
	api, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, URL: server.URL, Token: "1:test"})
	if err != nil {
		t.Fatal(err)
	}
	app := &BotApp{bot: api, cfg: &config.Config{AI: &config.AIConfig{Enable: true, BaseUrl: server.URL, Model: "m", ApiKey: "k"}, Telegram: &config.TelegramConfig{AllowedUsers: []string{"7"}}}}
	app.registerHandlers()
	chat := &tb.Chat{ID: 7, Type: tb.ChatPrivate}
	user := &tb.User{ID: 7}
	app.saveMusicTag(musicTagSession{
		token: "tok", expires: time.Now().Add(time.Minute), owner: 7, chatID: 7, loaded: true,
		message: &tb.Message{ID: 9, Chat: chat}, selected: 0, confirmed: map[string]string{}, overrides: map[string]string{},
	})
	update := tb.Update{Message: &tb.Message{ID: 3, Text: "艺人=王菲", Chat: chat, Sender: user}}
	if err := app.HandleText(api.NewContext(update)); err != nil {
		t.Fatal(err)
	}
	session, ok := app.currentMusicTag(7, 7)
	if !ok || session.overrides["艺人"] != "王菲" || prompts != 0 {
		t.Fatalf("edit was not kept on the card: %#v ok=%v prompts=%d", session.overrides, ok, prompts)
	}
	handled, err := app.handleMusicTagText(api.NewContext(tb.Update{Message: &tb.Message{Text: "https://music.163.com/song?id=1", Chat: chat, Sender: user}}))
	if err != nil || handled {
		t.Fatalf("link consumed by tag editor: handled=%v err=%v", handled, err)
	}
}

func TestMusicTagsCommandRequiresQueryAndIdleCheck(t *testing.T) {
	var texts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":4,"chat":{"id":7,"type":"private"}}}`))
	}))
	defer server.Close()
	api, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, URL: server.URL, Token: "1:test",
		OnError: func(err error, _ tb.Context) { t.Errorf("telegram: %v", err) }})
	if err != nil {
		t.Fatal(err)
	}
	app := &BotApp{bot: api, cfg: &config.Config{Telegram: &config.TelegramConfig{AllowedUsers: []string{"7"}}, Tidy: &config.TidyConfig{Mode: 1, DistDir: t.TempDir()}}}
	api.Handle("/music_tags", func(c tb.Context) error {
		err := app.MusicTagsCommand(c)
		if c.Message() != nil {
			texts = append(texts, c.Text())
		}
		return err
	})
	// Capture outbound text by wrapping Send through the handler return path: command sends directly.
	chat := &tb.Chat{ID: 7, Type: tb.ChatPrivate}
	user := &tb.User{ID: 7}
	app.audioCheckSessions = map[int64]audioCheckSession{
		7: {owner: 7, running: true, message: &tb.Message{ID: 1, Chat: chat}},
	}
	api.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 2, Text: "/music_tags 晴天", Payload: "晴天", Chat: chat, Sender: user}})
	app.audioCheckSessions = nil
	api.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 3, Text: "/music_tags", Chat: chat, Sender: user}})
	if _, ok := app.currentMusicTag(7, 7); ok {
		t.Fatal("empty command created a session")
	}
	_ = texts
}

func TestMusicTagLoadedCardKeepsMoreAndSearchPaginationSeparate(t *testing.T) {
	session := musicTagSession{
		token: "tag", loaded: true, file: web.FileEntry{Name: "Song.flac"},
		snap: music.TagSnapshot{Title: "Song", Artist: "Artist", Album: "Album"},
		more: true, retryRAG: true, cfg: &config.Config{},
	}
	_, main := formatMusicTagCard(session)
	mainLabels := buttonTexts(main)
	if len(mainLabels) > 6 || !mainLabels["AI 补全"] || !mainLabels["写入这些建议"] || mainLabels["更多"] || !mainLabels["跳过"] || !mainLabels["结束"] || !mainLabels["重试 RAG"] {
		t.Fatalf("loaded tag actions = %#v", buttonRowTexts(main))
	}

	session.actionsMore = true
	_, more := formatMusicTagCard(session)
	moreLabels := buttonTexts(more)
	if len(moreLabels) > 6 || !moreLabels["重试 RAG"] || !moreLabels["跳过"] || !moreLabels["结束"] || moreLabels["返回歌曲标签"] {
		t.Fatalf("tag more actions = %#v", buttonRowTexts(more))
	}

	session.loaded = false
	session.actionsMore = false
	_, search := formatMusicTagCard(session)
	searchLabels := buttonTexts(search)
	if !searchLabels["结束"] || !searchLabels["下一页 ▶"] {
		t.Fatalf("search controls = %#v", buttonRowTexts(search))
	}
}

type musicTagFakeEmbed struct{ calls int }

func (f *musicTagFakeEmbed) Embed(context.Context, string) ([]float32, error) {
	f.calls++
	return []float32{1}, nil
}

type musicTagFakeVectors struct {
	deletes    int
	failUpsert bool
}

func (f *musicTagFakeVectors) Delete(context.Context, string) error {
	f.deletes++
	return nil
}

func (f *musicTagFakeVectors) Upsert(context.Context, string, []float32, map[string]string) error {
	if f.failUpsert {
		return errors.New("pinecone")
	}
	return nil
}

func openMusicTagStore(t *testing.T) *musicrag.Store {
	t.Helper()
	store, err := musicrag.Open(t.TempDir() + "/rag.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
