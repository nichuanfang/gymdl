package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/musicrag"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

const musicTagCallback = "music_tag"
const musicTagTTL = 30 * time.Minute
const musicTagPrefix = "标签 "
const musicTagSelectionText = "已选择要编辑标签的歌曲。"

var musicTagEndpoint = tb.InlineButton{Unique: musicTagCallback}

type musicTagSession struct {
	token       string
	expires     time.Time
	owner       int64
	chatID      int64
	message     *tb.Message
	query       string
	matches     []web.FileEntry
	more        bool
	offset      int
	selected    int
	file        web.FileEntry
	snap        music.TagSnapshot
	loaded      bool
	rag         musicrag.Song
	hasRAG      bool
	musicID     string
	lookupNote  string
	confirmed   map[string]string
	pending     []string
	overrides   map[string]string
	notice      string
	busy        bool
	retryRAG    bool
	actionsMore bool
	cfg         *config.Config
}

func (app *BotApp) MusicTagsCommand(c tb.Context) error {
	if !app.discoveryAuthorized(c) {
		return c.Send("请由授权用户在私聊中使用 /music_tags。")
	}
	if _, busy := app.currentAudioCheck(c.Chat().ID, c.Sender().ID); busy {
		return c.Send("曲库体检还在进行，请先结束体检再改标签。")
	}
	if session, ok := app.currentMusicTag(c.Chat().ID, c.Sender().ID); ok {
		app.refreshMusicTagCard(session)
		return nil
	}
	query := ""
	if c.Message() != nil {
		query = strings.TrimSpace(c.Message().Payload)
	}
	if query == "" {
		return app.showMusicTagPicker(c)
	}
	msg, err := c.Bot().Send(c.Recipient(), "正在查找曲库…")
	if err != nil {
		return err
	}
	session := musicTagSession{
		token: musicTagToken(), expires: time.Now().Add(musicTagTTL),
		owner: c.Sender().ID, chatID: c.Chat().ID, message: msg, query: query,
		selected: -1, busy: true, confirmed: map[string]string{}, overrides: map[string]string{},
		cfg: config.WithLiveTaskOverrides(app.cfg),
	}
	app.saveMusicTag(session)
	go app.searchMusicTags(session.chatID, session.token)
	return nil
}

func (app *BotApp) showMusicTagPicker(c tb.Context) error {
	if !app.discoveryAuthorized(c) {
		return c.Send("请由授权用户在私聊中使用 /music_tags。")
	}
	if c.Chat() != nil && c.Sender() != nil {
		if _, busy := app.currentAudioCheck(c.Chat().ID, c.Sender().ID); busy {
			return c.Send("曲库体检还在进行，请先结束体检再改标签。")
		}
	}
	return app.showLibraryPickCard(c, "音乐标签", "按歌名、歌手或专辑搜索。选中一首后，确认才会修改标签和这一首的 RAG。", musicTagPrefix, "搜索曲库")
}

func (app *BotApp) openMusicTagFromLibrary(c tb.Context, file web.FileEntry) error {
	if !app.discoveryAuthorized(c) {
		return c.Send("请由授权用户在私聊中使用 /music_tags。")
	}
	if _, busy := app.currentAudioCheck(c.Chat().ID, c.Sender().ID); busy {
		return c.Send("曲库体检还在进行，请先结束体检再改标签。")
	}
	if session, ok := app.currentMusicTag(c.Chat().ID, c.Sender().ID); ok && session.busy {
		return c.Send("上一项还在处理。")
	}
	msg, err := c.Bot().Send(c.Recipient(), "正在读取标签…")
	if err != nil {
		return err
	}
	session := musicTagSession{
		token: musicTagToken(), expires: time.Now().Add(musicTagTTL),
		owner: c.Sender().ID, chatID: c.Chat().ID, message: msg,
		query: accompanimentTitle(file), matches: []web.FileEntry{file},
		selected: 0, file: file, busy: true, notice: "正在读取标签…",
		confirmed: map[string]string{}, overrides: map[string]string{},
		cfg: config.WithLiveTaskOverrides(app.cfg),
	}
	app.saveMusicTag(session)
	go app.loadMusicTagSong(session.chatID, session.token, 0)
	return nil
}

func (app *BotApp) HandleMusicTagCallback(c tb.Context) error {
	args := c.Args()
	if len(args) < 2 || !app.discoveryAuthorized(c) {
		return c.Respond(&tb.CallbackResponse{Text: "请在私聊中使用 /music_tags。", ShowAlert: true})
	}
	action := args[0]
	token := args[len(args)-1]
	app.musicTagMu.Lock()
	session, ok := app.musicTagSessions[c.Chat().ID]
	if !ok || session.owner != c.Sender().ID || session.token != token || time.Now().After(session.expires) ||
		session.message == nil || c.Message() == nil || session.message.ID != c.Message().ID {
		app.musicTagMu.Unlock()
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期，请重新发送 /music_tags。", ShowAlert: true})
	}
	if session.busy {
		app.musicTagMu.Unlock()
		return c.Respond(&tb.CallbackResponse{Text: "上一项还在处理。"})
	}
	if action == "actions_more" || action == "actions_back" {
		session.actionsMore = action == "actions_more"
		session.expires = time.Now().Add(musicTagTTL)
		app.musicTagSessions[c.Chat().ID] = session
		app.musicTagMu.Unlock()
		if err := c.Respond(); err != nil {
			return err
		}
		app.refreshMusicTagCard(session)
		return nil
	}
	switch action {
	case "end":
		delete(app.musicTagSessions, c.Chat().ID)
		app.musicTagMu.Unlock()
		_, _ = app.bot.Edit(c.Message(), "音乐标签已结束。", &tb.ReplyMarkup{})
		return c.Respond()
	case "skip":
		session.actionsMore = false
		session.selected = -1
		session.loaded = false
		session.confirmed = map[string]string{}
		session.overrides = map[string]string{}
		session.pending = nil
		session.notice = "已跳过这一首。"
		session.retryRAG = false
		session.expires = time.Now().Add(musicTagTTL)
		app.musicTagSessions[c.Chat().ID] = session
		app.musicTagMu.Unlock()
		app.refreshMusicTagCard(session)
		return c.Respond()
	case "page":
		if len(args) != 3 {
			app.musicTagMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "搜索页码无效", ShowAlert: true})
		}
		offset, err := strconv.Atoi(args[1])
		if err != nil || offset < 0 {
			app.musicTagMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "搜索页码无效", ShowAlert: true})
		}
		session.offset = offset
		session.matches = nil
		session.more = false
		session.notice = "正在读取下一页…"
		session.busy = true
		session.expires = time.Now().Add(musicTagTTL)
		app.musicTagSessions[c.Chat().ID] = session
		app.musicTagMu.Unlock()
		_ = c.Respond()
		go app.searchMusicTags(c.Chat().ID, token)
		return nil
	case "pick":
		if len(args) != 3 {
			app.musicTagMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "请重新选择歌曲。", ShowAlert: true})
		}
		index, err := strconv.Atoi(args[1])
		if err != nil || index < 0 || index >= len(session.matches) {
			app.musicTagMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "请重新选择歌曲。", ShowAlert: true})
		}
		session.selected = index
		session.actionsMore = false
		session.file = session.matches[index]
		session.loaded = false
		session.busy = true
		session.notice = "正在读取标签…"
		session.confirmed = map[string]string{}
		session.overrides = map[string]string{}
		session.pending = nil
		session.retryRAG = false
		app.musicTagSessions[c.Chat().ID] = session
		app.musicTagMu.Unlock()
		_ = c.Respond()
		go app.loadMusicTagSong(c.Chat().ID, token, index)
		return nil
	case "ai":
		if !session.loaded {
			app.musicTagMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "请先选择一首歌。"})
		}
		session.busy = true
		session.notice = "正在检索依据…"
		app.musicTagSessions[c.Chat().ID] = session
		app.musicTagMu.Unlock()
		_ = c.Respond()
		go app.suggestMusicTags(c.Chat().ID, token)
		return nil
	case "write":
		if !session.loaded {
			app.musicTagMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "请先选择一首歌。"})
		}
		confirmed := effectiveMusicTags(session)
		if len(confirmed) == 0 {
			app.musicTagMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "没有可写入的建议。待确认项需要先回复「字段=值」。", ShowAlert: true})
		}
		session.busy = true
		session.notice = "正在写入…"
		app.musicTagSessions[c.Chat().ID] = session
		app.musicTagMu.Unlock()
		_ = c.Respond()
		go app.writeMusicTags(c.Chat().ID, token, confirmed)
		return nil
	case "retry":
		if !session.retryRAG || session.musicID == "" {
			app.musicTagMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "现在不用重试 RAG。"})
		}
		session.busy = true
		session.actionsMore = false
		session.notice = "正在重建这一首的 RAG…"
		app.musicTagSessions[c.Chat().ID] = session
		song := session.rag
		cfg := session.cfg
		app.musicTagMu.Unlock()
		_ = c.Respond()
		go app.retryMusicTagRAG(c.Chat().ID, token, cfg, song)
		return nil
	default:
		app.musicTagMu.Unlock()
		return c.Respond(&tb.CallbackResponse{Text: "不认识这个操作。"})
	}
}

func (app *BotApp) handleMusicTagText(c tb.Context) (bool, error) {
	if c.Chat() == nil || c.Sender() == nil {
		return false, nil
	}
	key, value, ok := parseMusicTagEdit(c.Text())
	if !ok {
		return false, nil
	}
	app.musicTagMu.Lock()
	session, found := app.musicTagSessions[c.Chat().ID]
	if !found || session.owner != c.Sender().ID || time.Now().After(session.expires) || !session.loaded {
		app.musicTagMu.Unlock()
		return false, nil
	}
	if err := validateMusicTagValue(key, value); err != nil {
		app.musicTagMu.Unlock()
		return true, c.Send(err.Error())
	}
	if session.overrides == nil {
		session.overrides = map[string]string{}
	}
	session.overrides[key] = value
	session.expires = time.Now().Add(musicTagTTL)
	session.notice = "已记下「" + key + "」，点「写入这些建议」后才会落盘。"
	app.musicTagSessions[c.Chat().ID] = session
	app.musicTagMu.Unlock()
	app.refreshMusicTagCard(session)
	return true, nil
}

func (app *BotApp) searchMusicTags(chat int64, token string) {
	app.musicTagMu.Lock()
	session, ok := app.musicTagSessions[chat]
	cfg := session.cfg
	query := session.query
	offset := session.offset
	app.musicTagMu.Unlock()
	if !ok || session.token != token {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	files, _, err := web.ListAllLibraryAudio(ctx, cfg)
	app.musicTagMu.Lock()
	session, ok = app.musicTagSessions[chat]
	if !ok || session.token != token {
		app.musicTagMu.Unlock()
		return
	}
	session.busy = false
	if err != nil {
		session.notice = "读取曲库失败，请稍后再试。"
	} else {
		session.matches, session.more = filterMusicTagFilesPage(files, query, offset)
		if len(session.matches) == 0 {
			session.notice = "没有找到符合的歌曲。请结束后换一个歌名、艺人或专辑。"
		}
	}
	app.musicTagSessions[chat] = session
	app.musicTagMu.Unlock()
	app.refreshMusicTagCard(session)
}

func (app *BotApp) loadMusicTagSong(chat int64, token string, index int) {
	app.musicTagMu.Lock()
	session, ok := app.musicTagSessions[chat]
	cfg := session.cfg
	file := session.file
	app.musicTagMu.Unlock()
	if !ok || session.token != token {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	snap, err := readMusicTagSnapshot(ctx, cfg, file)
	note := ""
	var rag musicrag.Song
	hasRAG := false
	musicID := ""
	if err == nil {
		id, lookupErr := web.LookupNavidromeAudioID(ctx, cfg.PlaylistOrganizer, file.Path)
		if lookupErr != nil {
			if errors.Is(lookupErr, web.ErrNavidromeAudioUnmatched) {
				note = "曲库编号对不上。确认后只会改文件，不会改 RAG。"
			} else {
				note = "暂时读不到曲库编号。确认后只会改文件。"
			}
		} else {
			musicID = id
			store, openErr := openMusicRAG()
			if openErr != nil {
				note = "RAG 索引打不开。确认后只会改文件。"
			} else {
				if row, found, getErr := store.Get(ctx, id); getErr != nil {
					note = "RAG 记录读失败。确认后会按文件和已确认的检索字段更新。"
				} else if found {
					rag = row
					hasRAG = true
				}
			}
		}
	}
	app.musicTagMu.Lock()
	session, ok = app.musicTagSessions[chat]
	if !ok || session.token != token || session.selected != index {
		app.musicTagMu.Unlock()
		return
	}
	session.busy = false
	if err != nil {
		session.loaded = false
		session.notice = "读取标签失败，请另选一首。"
	} else {
		session.loaded = true
		session.snap = snap
		session.rag = rag
		session.hasRAG = hasRAG
		session.musicID = musicID
		session.lookupNote = note
		session.notice = note
	}
	app.musicTagSessions[chat] = session
	app.musicTagMu.Unlock()
	app.refreshMusicTagCard(session)
}

func (app *BotApp) suggestMusicTags(chat int64, token string) {
	app.musicTagMu.Lock()
	session, ok := app.musicTagSessions[chat]
	cfg := session.cfg
	snap := session.snap
	file := session.file
	app.musicTagMu.Unlock()
	if !ok || session.token != token {
		return
	}
	notice := ""
	confirmed := map[string]string{}
	var pending []string
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	skill, skillErr := readMusicTagSkill(musicTagSkillDirs(cfg))
	excerpt := ""
	var searchErr error
	if skillErr != nil {
		notice = "找不到音乐标签技能，不能 AI 补全。仍可回复「艺人=名字」手工修改。"
	} else if cfg == nil || cfg.AI == nil || strings.TrimSpace(cfg.AI.Model) == "" || strings.TrimSpace(cfg.AI.ApiKey) == "" {
		notice = "还没配置 AI，不能补全。仍可手工修改。"
	} else {
		excerpt, searchErr = runWebSearchQuery(ctx, app.currentAIMCPTools(), musicTagSearchQuery(snap, file))
		if searchErr != nil {
			notice = "联网检索不可用，没有生成建议。仍可手工修改。"
		} else {
			raw, err := requestMusicTagJSON(ctx, cfg.AI, skill, excerpt, snap)
			if err != nil {
				notice = "AI 没有生成建议。仍可手工修改。"
			} else {
				confirmed, pending = parseMusicTagProposals(raw, excerpt)
				if len(confirmed) == 0 && len(pending) == 0 {
					notice = "检索里没有足够依据，没有可写入的建议。"
				} else {
					notice = "建议已起草。待确认项不会写入。"
				}
			}
		}
	}
	app.musicTagMu.Lock()
	session, ok = app.musicTagSessions[chat]
	if !ok || session.token != token {
		app.musicTagMu.Unlock()
		return
	}
	session.busy = false
	session.confirmed = confirmed
	session.pending = pending
	session.notice = notice
	app.musicTagSessions[chat] = session
	app.musicTagMu.Unlock()
	app.refreshMusicTagCard(session)
}

func (app *BotApp) writeMusicTags(chat int64, token string, confirmed map[string]string) {
	app.musicTagMu.Lock()
	session, ok := app.musicTagSessions[chat]
	if !ok || session.token != token {
		app.musicTagMu.Unlock()
		return
	}
	cfg := session.cfg
	file := session.file
	existing := session.rag
	hasRow := session.hasRAG
	musicID := session.musicID
	app.musicTagMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	store, storeErr := openMusicRAG()
	lookupErr := error(nil)
	if musicID == "" {
		lookupErr = web.ErrNavidromeAudioUnmatched
	}
	result, err := commitMusicTags(ctx, musicTagCommit{
		Confirmed: confirmed, Existing: existing, HasRow: hasRow, MusicID: musicID, LookupErr: lookupErr,
		Write: func(fields map[string]string) error {
			return web.RewriteLibraryAudio(ctx, cfg, file, func(path string) error {
				if err := music.WriteTagFields(path, fields); err != nil {
					return err
				}
				return music.TagFieldsMatch(path, fields)
			})
		},
		Store: store, Embed: musicTagEmbedder(cfg), Vectors: musicTagVectors(cfg),
	})
	if storeErr != nil && musicID != "" {
		result.Notice = "文件处理结束，但 RAG 索引打不开。"
		if err != nil {
			result.Notice = musicTagWriteError(err)
		}
	}
	app.musicTagMu.Lock()
	session, ok = app.musicTagSessions[chat]
	if !ok || session.token != token {
		app.musicTagMu.Unlock()
		return
	}
	session.busy = false
	session.retryRAG = false
	if err != nil {
		session.notice = musicTagWriteError(err)
	} else {
		session.notice = result.Notice
		session.retryRAG = result.RetryRAG
		applyConfirmedToSnapshot(&session.snap, confirmed)
		if result.RAGSong.MusicID != "" {
			session.rag = result.RAGSong
			session.hasRAG = true
		}
		if result.FileWritten || result.Notice != "" {
			session.confirmed = map[string]string{}
			session.overrides = map[string]string{}
			session.pending = nil
		}
	}
	app.musicTagSessions[chat] = session
	app.musicTagMu.Unlock()
	app.refreshMusicTagCard(session)
}

func (app *BotApp) retryMusicTagRAG(chat int64, token string, cfg *config.Config, song musicrag.Song) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	notice := "RAG 重建失败，可以再试一次。"
	retry := true
	store, err := openMusicRAG()
	if err != nil {
		notice = "RAG 索引打不开。"
	} else {
		if row, found, getErr := store.Get(ctx, song.MusicID); getErr == nil && found {
			song = row
		}
		err = musicrag.EmbedConfirmed(ctx, store, musicTagEmbedder(cfg), musicTagVectors(cfg), song)
		if errors.Is(err, musicrag.ErrMetaIncomplete) {
			notice = "描述不完整，未重建向量。"
			retry = false
			err = nil
		} else if err == nil {
			notice = "这一首的 RAG 已更新。"
			retry = false
		}
	}
	app.musicTagMu.Lock()
	session, ok := app.musicTagSessions[chat]
	if ok && session.token == token {
		session.busy = false
		session.notice = notice
		session.retryRAG = retry && err != nil
		if err == nil {
			session.rag = song
			session.hasRAG = true
		}
		app.musicTagSessions[chat] = session
	}
	app.musicTagMu.Unlock()
	if ok {
		app.refreshMusicTagCard(session)
	}
}

func readMusicTagSnapshot(ctx context.Context, cfg *config.Config, file web.FileEntry) (music.TagSnapshot, error) {
	path, err := web.CurrentLibraryAudioPathContext(ctx, cfg, file)
	if err != nil {
		return music.TagSnapshot{}, err
	}
	if cfg == nil || cfg.Tidy == nil || cfg.Tidy.Mode != 2 {
		return music.ReadTagSnapshot(path)
	}
	local, cleanup, err := web.MaterializeLibraryAudio(ctx, cfg, file)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return music.TagSnapshot{}, err
	}
	return music.ReadTagSnapshot(local)
}

func musicTagWriteError(err error) string {
	switch {
	case errors.Is(err, web.ErrLibraryAudioChanged):
		return "文件已经变化，没有写入。请重新选择这一首。"
	case errors.Is(err, web.ErrLibraryAudioUpload):
		return "上传失败，远程文件可能不完整，RAG 未改。"
	case err == nil:
		return ""
	default:
		return "没有写入：" + err.Error()
	}
}

func effectiveMusicTags(session musicTagSession) map[string]string {
	out := map[string]string{}
	for key, value := range session.confirmed {
		out[key] = value
	}
	for key, value := range session.overrides {
		out[key] = value
	}
	return out
}

func (app *BotApp) currentMusicTag(chat, owner int64) (musicTagSession, bool) {
	app.musicTagMu.Lock()
	defer app.musicTagMu.Unlock()
	session, ok := app.musicTagSessions[chat]
	if !ok || session.owner != owner || time.Now().After(session.expires) {
		return musicTagSession{}, false
	}
	return session, true
}

func (app *BotApp) saveMusicTag(session musicTagSession) {
	app.musicTagMu.Lock()
	defer app.musicTagMu.Unlock()
	if app.musicTagSessions == nil {
		app.musicTagSessions = map[int64]musicTagSession{}
	}
	app.musicTagSessions[session.chatID] = session
}

func (app *BotApp) refreshMusicTagCard(session musicTagSession) {
	if app == nil || app.bot == nil || session.message == nil {
		return
	}
	text, markup := formatMusicTagCard(session)
	if _, err := app.bot.Edit(session.message, text, tb.ModeHTML, markup); err != nil {
		utils.WarnWithFormat("更新音乐标签卡片失败: %v", err)
	}
}

func formatMusicTagCard(session musicTagSession) (string, *tb.ReplyMarkup) {
	var b strings.Builder
	b.WriteString("<b>音乐标签</b>\n")
	if session.notice != "" {
		b.WriteString(utils.EscapeHTML(session.notice) + "\n")
	}
	markup := &tb.ReplyMarkup{}
	button := func(text, action string, extra ...string) tb.Btn {
		data := append([]string{action}, extra...)
		data = append(data, session.token)
		return markup.Data(text, musicTagCallback, data...)
	}
	if !session.loaded {
		if session.query != "" {
			b.WriteString("筛选：" + utils.EscapeHTML(session.query) + "\n")
		}
		if session.more {
			b.WriteString("还有更多结果，可继续翻页。\n")
		}
		if len(session.matches) == 0 && !session.busy {
			b.WriteString("结束后可重新发送 /music_tags。")
		}
		rows := make([]tb.Row, 0, len(session.matches)+1)
		for i, file := range session.matches {
			label := musicTagChoiceLabel(i+1, file)
			rows = append(rows, markup.Row(button(label, "pick", strconv.Itoa(i))))
		}
		if session.offset > 0 || session.more {
			navigation := tb.Row{}
			if session.offset > 0 {
				navigation = append(navigation, button("◀ 上一页", "page", strconv.Itoa(max(0, session.offset-musicTagResultLimit))))
			}
			if session.more {
				navigation = append(navigation, button("下一页 ▶", "page", strconv.Itoa(session.offset+musicTagResultLimit)))
			}
			rows = append(rows, navigation)
		}
		rows = append(rows, markup.Row(button("结束", "end")))
		markup.Inline(rows...)
		return b.String(), markup
	}
	b.WriteString(utils.EscapeHTML(session.file.Name) + "\n")
	if session.snap.TitleFromFilename {
		b.WriteString("歌名：未写标签，当前文件名是 " + utils.EscapeHTML(session.snap.Title) + "\n")
	} else {
		b.WriteString("歌名：" + utils.EscapeHTML(blankMusicTag(session.snap.Title)) + "\n")
	}
	b.WriteString("艺人：" + utils.EscapeHTML(blankMusicTag(session.snap.Artist)) + "\n")
	b.WriteString("专辑：" + utils.EscapeHTML(blankMusicTag(session.snap.Album)) + "\n")
	b.WriteString("专辑艺人：" + utils.EscapeHTML(blankMusicTag(session.snap.AlbumArtist)) + "\n")
	b.WriteString("年份：" + utils.EscapeHTML(blankMusicTag(session.snap.Year)) + "\n")
	b.WriteString("流派：" + utils.EscapeHTML(blankMusicTag(session.snap.Genre)) + "\n")
	b.WriteString(fmt.Sprintf("歌词：%d 字\n", utf8.RuneCountInString(session.snap.Lyrics)))
	if session.hasRAG {
		b.WriteString("曲风：" + utils.EscapeHTML(blankMusicTag(session.rag.Genre)) + "\n")
		b.WriteString("听感：" + utils.EscapeHTML(blankMusicTag(session.rag.Mood)) + "\n")
		b.WriteString("语言：" + utils.EscapeHTML(blankMusicTag(session.rag.Language)) + "\n")
		b.WriteString("介绍：" + utils.EscapeHTML(shortMusicTag(session.rag.Description, 40)) + "\n")
	}
	confirmed := effectiveMusicTags(session)
	if len(confirmed) > 0 {
		b.WriteString("\n<b>将写入</b>\n")
		for _, key := range musicTagKeys {
			value, ok := confirmed[key]
			if !ok {
				continue
			}
			if key == "歌词" {
				b.WriteString("歌词：" + fmt.Sprintf("%d 字", utf8.RuneCountInString(value)) + "\n")
				continue
			}
			b.WriteString(utils.EscapeHTML(key) + "：" + utils.EscapeHTML(shortMusicTag(value, 40)) + "\n")
		}
	}
	if lines := pendingMusicTagLines(session); len(lines) > 0 {
		b.WriteString("\n<b>待确认</b>\n")
		for _, item := range lines {
			b.WriteString(utils.EscapeHTML(shortMusicTag(item, 80)) + "\n")
		}
	}
	if session.lookupNote != "" && session.notice != session.lookupNote {
		b.WriteString(utils.EscapeHTML(session.lookupNote) + "\n")
	}
	b.WriteString("\n回复「艺人=新名字」修改一项。文件流派用「流派」，检索曲风用「曲风」。")
	var rows []tb.Row
	if session.actionsMore {
		if session.retryRAG {
			rows = append(rows, markup.Row(button("重试 RAG", "retry")))
		}
		rows = append(rows,
			markup.Row(button("跳过", "skip"), button("结束", "end")),
			markup.Row(button("返回歌曲标签", "actions_back")),
		)
	} else {
		rows = append(rows, markup.Row(button("AI 补全", "ai"), button("写入这些建议", "write")))
		if session.retryRAG {
			rows = append(rows, markup.Row(button("更多", "actions_more")))
		} else {
			rows = append(rows, markup.Row(button("跳过", "skip"), button("结束", "end")))
		}
	}
	markup.Inline(rows...)
	return b.String(), markup
}

func musicTagChoiceLabel(index int, file web.FileEntry) string {
	label := fmt.Sprintf("%d. %s", index, strings.TrimSuffix(file.Name, filepath.Ext(file.Name)))
	if file.Artist != "" {
		label += " — " + file.Artist
	}
	if utf8.RuneCountInString(label) > 30 {
		runes := []rune(label)
		label = string(runes[:29]) + "…"
	}
	return label
}

func blankMusicTag(value string) string {
	if strings.TrimSpace(value) == "" {
		return "（空）"
	}
	return value
}

func shortMusicTag(value string, limit int) string {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit]) + "…"
}

func musicTagToken() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
}

func musicTagSkillDirs(cfg *config.Config) []string {
	if cfg != nil && cfg.AI != nil && len(cfg.AI.SkillsDirs) > 0 {
		return cfg.AI.SkillsDirs
	}
	return []string{"skills"}
}

func readMusicTagSkill(dirs []string) (string, error) {
	for _, dir := range dirs {
		path := filepath.Join(dir, "music-tag-edit", "SKILL.md")
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 || len(data) > 64<<10 {
			continue
		}
		return string(data), nil
	}
	return "", errors.New("找不到音乐标签技能")
}

func musicTagSearchQuery(snap music.TagSnapshot, file web.FileEntry) string {
	parts := []string{}
	if !snap.TitleFromFilename && snap.Title != "" {
		parts = append(parts, snap.Title)
	} else {
		parts = append(parts, strings.TrimSuffix(file.Name, filepath.Ext(file.Name)))
	}
	if snap.Artist != "" {
		parts = append(parts, snap.Artist)
	} else if file.Artist != "" {
		parts = append(parts, file.Artist)
	}
	if snap.Album != "" {
		parts = append(parts, snap.Album)
	}
	return strings.Join(parts, " ") + " 歌曲 发行年份 流派"
}

func requestMusicTagJSON(ctx context.Context, ai *config.AIConfig, skill, excerpt string, snap music.TagSnapshot) (string, error) {
	if ai == nil {
		return "", errors.New("AI 未配置")
	}
	current := map[string]string{
		"歌名": snap.Title, "艺人": snap.Artist, "专辑": snap.Album, "专辑艺人": snap.AlbumArtist,
		"年份": snap.Year, "流派": snap.Genre, "歌词字数": strconv.Itoa(utf8.RuneCountInString(snap.Lyrics)),
	}
	if snap.TitleFromFilename {
		current["歌名"] = ""
		current["文件名"] = snap.Title
	}
	payload, _ := json.Marshal(map[string]any{"current": current, "excerpt": shortMusicTag(excerpt, 3000)})
	body, err := json.Marshal(map[string]any{
		"model": ai.Model, "temperature": 0,
		"messages": []map[string]string{
			{"role": "system", "content": skill + "\n\n只输出 JSON。evidence 必须是摘录里的连续原文。没有依据的字段不要输出。"},
			{"role": "user", "content": string(payload)},
		},
	})
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(ai.BaseUrl), "/")
	if !strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/v1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ai.ApiKey)
	client := &http.Client{Timeout: 40 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", errors.New("AI 请求失败")
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", errors.New("AI 结果无法读取")
	}
	return parsed.Choices[0].Message.Content, nil
}

func musicTagEmbedder(cfg *config.Config) musicrag.Embedder {
	if cfg == nil || cfg.AI == nil {
		return nil
	}
	base := ""
	key := ""
	model := "text-embedding-3-small"
	if cfg.AIPlaylist != nil {
		base = strings.TrimSpace(cfg.AIPlaylist.EmbeddingBaseURL)
		key = strings.TrimSpace(cfg.AIPlaylist.EmbeddingAPIKey)
		if strings.TrimSpace(cfg.AIPlaylist.EmbeddingModel) != "" {
			model = strings.TrimSpace(cfg.AIPlaylist.EmbeddingModel)
		}
	}
	if base == "" {
		base = cfg.AI.BaseUrl
	}
	if key == "" {
		key = cfg.AI.ApiKey
	}
	return musicrag.OpenAIEmbedder{BaseURL: base, APIKey: key, Model: model, Client: &http.Client{Timeout: time.Minute}}
}

func musicTagVectors(cfg *config.Config) musicrag.Vectors {
	if cfg == nil || cfg.AIPlaylist == nil || strings.TrimSpace(cfg.AIPlaylist.PineconeHost) == "" {
		return nil
	}
	return musicrag.Pinecone{
		Host: cfg.AIPlaylist.PineconeHost, APIKey: cfg.AIPlaylist.PineconeAPIKey,
		Namespace: cfg.AIPlaylist.PineconeNamespace, Client: &http.Client{Timeout: time.Minute},
	}
}

func applyConfirmedToSnapshot(snap *music.TagSnapshot, confirmed map[string]string) {
	if snap == nil {
		return
	}
	if value, ok := confirmed["歌名"]; ok {
		snap.Title = value
		snap.TitleFromFilename = false
	}
	if value, ok := confirmed["艺人"]; ok {
		snap.Artist = value
	}
	if value, ok := confirmed["专辑"]; ok {
		snap.Album = value
	}
	if value, ok := confirmed["专辑艺人"]; ok {
		snap.AlbumArtist = value
	}
	if value, ok := confirmed["年份"]; ok {
		snap.Year = value
	}
	if value, ok := confirmed["流派"]; ok {
		snap.Genre = value
	}
	if value, ok := confirmed["歌词"]; ok {
		snap.Lyrics = value
	}
}

func pendingMusicTagLines(session musicTagSession) []string {
	lines := make([]string, 0, len(session.pending))
	for _, item := range session.pending {
		key, _, _ := strings.Cut(item, "：")
		if _, overridden := session.overrides[key]; overridden {
			continue
		}
		lines = append(lines, item)
	}
	return lines
}
