package bot

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/musiccover"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	"golang.org/x/sync/singleflight"
	tb "gopkg.in/telebot.v4"
)

const (
	accompanimentPrefix        = "伴奏 "
	accompanimentPageSize      = 15
	accompanimentSelectionTTL  = 15 * time.Minute
	accompanimentSelectionText = "已选择歌曲，提取进度将在机器人私聊更新。"
	accompanimentLegacyText    = "已选择一首歌曲。请在机器人私聊确认提取。"
	accompanimentUploadNotice  = "选中歌曲后会上传完整音频到 MVSep，使用免费额度。"

	libraryPickAccompaniment = "acc"
	libraryPickAssign        = "assign"
	libraryPickRecommend     = "recommend"
	libraryPickTags          = "tags"
	libraryPickAIPlaylist    = "ai_playlist"
)

var accompanimentEndpoint = tb.InlineButton{Unique: "acc"}

type accompanimentState struct {
	queue  *accompanimentQueue
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}

	mu          sync.Mutex
	library     *accompanimentLibrarySnapshot
	libraryDB   *sql.DB
	libraryCtx  context.Context
	libraryDone chan struct{}
	indexFlight singleflight.Group
	selections  map[string]accompanimentSelection
}

type accompanimentSelection struct {
	user          int64
	file          web.FileEntry
	inline        bool
	kind          string
	playlistToken string
	pickerToken   string
	expires       time.Time
}

func (app *BotApp) accompanimentEnabled() bool {
	return app.cfg != nil && app.cfg.Telegram != nil && app.cfg.Telegram.Accompaniment != nil &&
		app.cfg.Tidy != nil && app.cfg.Telegram.Accompaniment.Enable && strings.TrimSpace(app.cfg.Telegram.Accompaniment.APIKey) != ""
}

func (app *BotApp) AccompanimentCommand(c tb.Context) error {
	return app.showAccompanimentLibrary(c, strings.TrimSpace(c.Message().Payload))
}

func (app *BotApp) showAccompanimentLibrary(c tb.Context, query string) error {
	if !isAccompanimentPrivateChat(c) {
		return c.Send("请在机器人私聊中使用 /accompaniment。")
	}
	if !app.accompanimentEnabled() || app.accompaniment.queue == nil {
		return c.Send("伴奏提取尚未启用，请配置 MVSep 免费账户的 API token。")
	}
	if query == "" {
		markup := &tb.ReplyMarkup{}
		markup.Inline(markup.Row(markup.QueryChat("搜索曲库", accompanimentPrefix)))
		text := "提取伴奏\n按歌名、歌手或专辑搜索曲库。也可以在 /accompaniment 后描述想找的歌。\n\n" + accompanimentUploadNotice
		if app.accompanimentLibrary() != nil {
			return c.Send(text, markup)
		}
		status, err := c.Bot().Send(c.Chat(), "正在读取曲库，完成后会在这条消息显示搜索按钮。")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), accompanimentIndexTimeout)
		defer cancel()
		if _, err := app.waitAccompanimentLibrary(ctx); err != nil {
			text, markup = accompanimentLibraryError, &tb.ReplyMarkup{}
		}
		_, err = c.Bot().Edit(status, text, markup)
		return err
	}
	return app.sendAccompanimentSearch(c, query)
}

func (app *BotApp) searchAccompaniment(query string, offset, limit int, wait time.Duration) ([]web.FileEntry, bool, error) {
	return app.searchLibraryFiles(query, offset, limit, wait, libraryPickAccompaniment)
}

func (app *BotApp) searchLibraryFiles(query string, offset, limit int, wait time.Duration, kind string) ([]web.FileEntry, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	library, err := app.waitAccompanimentLibrary(ctx)
	if err != nil {
		return nil, false, err
	}
	files, more := matchLibraryPickFiles(library.Files, kind, query, offset, limit)
	return files, more, nil
}

func matchAccompanimentFiles(files []web.FileEntry, query string, offset, limit int) ([]web.FileEntry, bool) {
	if offset < 0 || offset > 100000 {
		return nil, false
	}
	words := strings.Fields(strings.ToLower(query))
	matched := make([]web.FileEntry, 0, limit)
	for _, file := range files {
		if len(words) != 0 {
			haystack := strings.ToLower(file.Name + " " + file.Artist + " " + file.Album)
			if slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(haystack, word) }) {
				continue
			}
		}
		if offset > 0 {
			offset--
			continue
		}
		if len(matched) == limit {
			return matched, true
		}
		matched = append(matched, file)
	}
	return matched, false
}

func (app *BotApp) HandleAccompanimentQuery(c tb.Context) error {
	resp := &tb.QueryResponse{Results: tb.Results{}, IsPersonal: true, CacheTime: 1}
	q := c.Query()
	// Telegram reports the type, but not the ID, of the chat that opened inline mode.
	if q == nil || c.Sender() == nil {
		return nil
	}
	kind, query, ok := libraryQueryKind(q.Text)
	if !ok || (q.ChatType != "sender" && q.ChatType != "private") {
		return c.Answer(resp)
	}
	if kind == libraryPickAccompaniment && (!app.accompanimentEnabled() || app.accompaniment.queue == nil) {
		return c.Answer(resp)
	}
	var playlist pendingAIPlaylistSession
	if kind == libraryPickAIPlaylist {
		playlist, query, ok = app.aiPlaylistSeedQuery(c.Sender().ID, query)
		if !ok {
			return c.Answer(resp)
		}
	}
	offset, _ := strconv.Atoi(q.Offset)
	library := app.accompanimentLibrary()
	if library == nil {
		resp.Button = libraryPickStartButton(kind)
		return c.Answer(resp)
	}
	files, more := matchLibraryPickFiles(library.Files, kind, query, offset, accompanimentPageSize)
	for _, file := range files {
		token := app.newLibrarySelection(c.Sender().ID, file, true, kind)
		if kind == libraryPickAIPlaylist {
			app.accompaniment.mu.Lock()
			selection := app.accompaniment.selections[token]
			selection.playlistToken, selection.pickerToken = playlist.token, playlist.seedPickerToken
			app.accompaniment.selections[token] = selection
			app.accompaniment.mu.Unlock()
		}
		content := librarySelectionContent(app, token, kind)
		title := accompanimentTitle(file)
		result := &tb.ArticleResult{
			ResultBase: tb.ResultBase{ID: token, Content: content},
			Title:      title, Description: accompanimentDescription(file),
			ThumbURL: app.accompanimentCoverURL(file, library.Covers),
		}
		if result.ThumbURL != "" {
			result.ThumbWidth, result.ThumbHeight = musiccover.LibraryPreviewSize, musiccover.LibraryPreviewSize
		}
		resp.Results = append(resp.Results, result)
	}
	if more {
		resp.NextOffset = strconv.Itoa(offset + accompanimentPageSize)
	}
	return c.Answer(resp)
}

func (app *BotApp) accompanimentCoverURL(file web.FileEntry, covers map[string]string) string {
	if len(covers) == 0 || app.cfg == nil || app.cfg.PlaylistOrganizer == nil {
		return ""
	}
	id := covers[libraryCoverPath(file.Path)]
	base, err := playlistWebAppBaseURL(app.cfg.PlaylistOrganizer.WebAppURL)
	if err != nil || !web.ValidLibraryCoverID(id) {
		return ""
	}
	base.Path = "/api/discovery/music-preview"
	query := base.Query()
	query.Set("image", "library")
	query.Set("id", id)
	base.RawQuery = query.Encode()
	return base.String()
}

func (app *BotApp) accompanimentSelectionLink() string {
	if app.bot == nil || app.bot.Me == nil || app.bot.Me.Username == "" {
		return ""
	}
	return "https://t.me/" + app.bot.Me.Username + "#acc_"
}

func (app *BotApp) handleAccompanimentSelectionMessage(c tb.Context) (bool, error) {
	return app.handleLibrarySelectionMessage(c)
}

func (app *BotApp) handleLibrarySelectionMessage(c tb.Context) (bool, error) {
	message := c.Message()
	if message == nil || message.Via == nil || app.bot == nil || app.bot.Me == nil ||
		app.bot.Me.ID == 0 || message.Via.ID != app.bot.Me.ID {
		return false, nil
	}
	if !isAccompanimentPrivateChat(c) {
		return true, nil
	}
	kind := librarySelectionTextKind(message.Text)
	if kind == "" {
		return true, nil
	}
	prefix := app.accompanimentSelectionLink()
	if prefix == "" {
		return true, nil
	}
	for _, entity := range message.Entities {
		if entity.Type == tb.EntityTextLink && strings.HasPrefix(entity.URL, prefix) {
			return true, app.finishLibrarySelection(c, strings.TrimPrefix(entity.URL, prefix), kind)
		}
	}
	return true, c.Send("没有读到所选歌曲，请重新搜索曲库。")
}

func (app *BotApp) finishLibrarySelection(c tb.Context, token, kind string) error {
	if kind == libraryPickAccompaniment && (!app.accompanimentEnabled() || app.accompaniment.queue == nil) {
		return c.Send("伴奏提取尚未启用。")
	}
	selection, ok := app.claimLibrarySelection(token, c.Sender().ID, true, kind)
	if !ok {
		return nil
	}
	switch kind {
	case libraryPickAssign:
		return app.openLibraryAssignment(c, selection.file)
	case libraryPickRecommend:
		return app.openLibraryRecommendation(c, selection.file)
	case libraryPickTags:
		return app.openMusicTagFromLibrary(c, selection.file)
	case libraryPickAIPlaylist:
		return app.openAIPlaylistLibrarySeed(c, selection)
	default:
		_, err := app.enqueueAccompanimentSelection(c.Bot(), token, selection)
		return err
	}
}

func isAccompanimentPrivateChat(c tb.Context) bool {
	return c.Sender() != nil && c.Chat() != nil && c.Chat().Type == tb.ChatPrivate && c.Chat().ID == c.Sender().ID
}

func accompanimentTitle(file web.FileEntry) string {
	return strings.TrimSuffix(file.Name, filepath.Ext(file.Name))
}

func accompanimentDescription(file web.FileEntry) string {
	return strings.Join(slices.DeleteFunc([]string{file.Artist, file.Album, strings.ToUpper(strings.TrimPrefix(file.Ext, "."))}, func(value string) bool { return value == "" }), " · ")
}

func (app *BotApp) newAccompanimentSelection(user int64, file web.FileEntry, inline bool) string {
	return app.newLibrarySelection(user, file, inline, libraryPickAccompaniment)
}

func (app *BotApp) newLibrarySelection(user int64, file web.FileEntry, inline bool, kind string) string {
	token := strings.ReplaceAll(uuid.NewString(), "-", "")
	state := &app.accompaniment
	state.mu.Lock()
	defer state.mu.Unlock()
	now := time.Now()
	for key, selection := range state.selections {
		if !now.Before(selection.expires) {
			delete(state.selections, key)
		}
	}
	if state.selections == nil {
		state.selections = make(map[string]accompanimentSelection)
	}
	if kind == "" {
		kind = libraryPickAccompaniment
	}
	state.selections[token] = accompanimentSelection{user: user, file: file, inline: inline, kind: kind, expires: now.Add(accompanimentSelectionTTL)}
	return token
}

func (app *BotApp) HandleAccompanimentCallback(c tb.Context) error {
	args := c.Args()
	if len(args) < 2 || c.Callback() == nil || c.Sender() == nil || !app.accompanimentEnabled() || app.accompaniment.queue == nil {
		return c.Respond(&tb.CallbackResponse{Text: "伴奏操作不可用", ShowAlert: true})
	}
	action, token := args[0], args[1]
	if action == "retry" {
		return app.retryAccompanimentJob(c, token)
	}
	if action == "ingest" {
		return app.ingestAccompaniment(c, args)
	}
	if len(args) != 2 || action != "pick" {
		return c.Respond(&tb.CallbackResponse{Text: "按钮无效", ShowAlert: true})
	}
	if !isAccompanimentPrivateChat(c) || c.Callback().IsInline() {
		return c.Respond(&tb.CallbackResponse{Text: "请在机器人私聊重新选择歌曲。", ShowAlert: true})
	}
	selection, ok := app.claimAccompanimentSelection(token, c.Sender().ID, false)
	if !ok {
		return c.Respond(&tb.CallbackResponse{Text: "按钮已过期或不属于你，请重新搜索。", ShowAlert: true})
	}
	added, err := app.enqueueAccompanimentSelection(c.Bot(), token, selection)
	if err != nil {
		return c.Respond(&tb.CallbackResponse{Text: "暂时无法加入队列，请重试。", ShowAlert: true})
	}
	if !added {
		return c.Respond(&tb.CallbackResponse{Text: "这首歌已在提取队列中。"})
	}
	return c.Respond(&tb.CallbackResponse{Text: "已加入提取队列"})
}

func (app *BotApp) retryAccompanimentJob(c tb.Context, id string) error {
	if !isAccompanimentPrivateChat(c) || c.Sender() == nil {
		return c.Respond(&tb.CallbackResponse{Text: "请在机器人私聊重新提交。", ShowAlert: true})
	}
	if app.accompaniment.queue == nil {
		return c.Respond(&tb.CallbackResponse{Text: "伴奏操作不可用", ShowAlert: true})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	job, err := app.accompaniment.queue.get(ctx, id)
	if err != nil || job.user != c.Sender().ID {
		return c.Respond(&tb.CallbackResponse{Text: "任务已不存在，请重新搜索。", ShowAlert: true})
	}
	if job.state != "submitting" && job.state != "finished" {
		return c.Respond(&tb.CallbackResponse{Text: "这首歌已在处理。"})
	}
	job.hash = ""
	job.started = 0
	if err := app.accompaniment.queue.change(ctx, job, "queued"); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return c.Respond(&tb.CallbackResponse{Text: "这首歌已在提取队列中。"})
		}
		return c.Respond(&tb.CallbackResponse{Text: "暂时无法重新提交，请稍后再试。", ShowAlert: true})
	}
	if wake := app.accompaniment.wake; wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	title, _, _ := accompanimentMetadata(job)
	_ = c.Respond(&tb.CallbackResponse{Text: "已重新提交"})
	return c.Edit("《"+utils.TruncateString(title, 80)+"》已重新加入提取队列。完成后会更新此卡片。", &tb.ReplyMarkup{})
}

func (app *BotApp) claimAccompanimentSelection(token string, user int64, inline bool) (accompanimentSelection, bool) {
	return app.claimLibrarySelection(token, user, inline, libraryPickAccompaniment)
}

func (app *BotApp) claimLibrarySelection(token string, user int64, inline bool, kind string) (accompanimentSelection, bool) {
	state := &app.accompaniment
	state.mu.Lock()
	defer state.mu.Unlock()
	selection, ok := state.selections[token]
	if !ok || selection.user != user || selection.inline != inline || !time.Now().Before(selection.expires) {
		return accompanimentSelection{}, false
	}
	if selection.kind == "" {
		selection.kind = libraryPickAccompaniment
	}
	if kind == "" {
		kind = libraryPickAccompaniment
	}
	if selection.kind != kind {
		return accompanimentSelection{}, false
	}
	delete(state.selections, token)
	return selection, true
}

func (app *BotApp) librarySelectionKind(token string, user int64) (string, bool) {
	state := &app.accompaniment
	state.mu.Lock()
	defer state.mu.Unlock()
	selection, ok := state.selections[token]
	if !ok || selection.user != user || !time.Now().Before(selection.expires) {
		return "", false
	}
	if selection.kind == "" {
		return libraryPickAccompaniment, true
	}
	return selection.kind, true
}

func (app *BotApp) HandleAccompanimentChoice(c tb.Context) error {
	choice := c.InlineResult()
	if choice == nil || c.Sender() == nil {
		return nil
	}
	kind, ok := app.librarySelectionKind(choice.ResultID, c.Sender().ID)
	// Assignment and recommendation need the inserted private message, which
	// carries the chat. Claiming here would drop that path.
	if !ok || kind != libraryPickAccompaniment {
		return nil
	}
	return app.enqueueInlineAccompaniment(c, choice.ResultID)
}

func (app *BotApp) enqueueInlineAccompaniment(c tb.Context, token string) error {
	if c.Sender() == nil || !app.accompanimentEnabled() || app.accompaniment.queue == nil {
		return nil
	}
	selection, ok := app.claimAccompanimentSelection(token, c.Sender().ID, true)
	if !ok {
		return nil
	}
	_, err := app.enqueueAccompanimentSelection(c.Bot(), token, selection)
	return err
}

func (app *BotApp) enqueueAccompanimentSelection(bot tb.API, token string, selection accompanimentSelection) (added bool, err error) {
	state := &app.accompaniment
	defer func() {
		if err == nil {
			return
		}
		state.mu.Lock()
		state.selections[token] = selection
		state.mu.Unlock()
	}()
	// Deliver status privately even if the inline article was posted elsewhere.
	title := accompanimentTitle(selection.file)
	message, err := bot.Send(tb.ChatID(selection.user), "《"+title+"》已加入提取队列。完成后会更新此卡片。")
	if err != nil {
		return false, errors.New("could not send the accompaniment queue card")
	}
	if message == nil || message.ID == 0 {
		return false, errors.New("missing Telegram accompaniment queue card")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	added, err = state.queue.enqueue(ctx, token, selection.user, message.ID, selection.file, app.cfg.Tidy.Mode)
	if err != nil {
		_, _ = bot.Edit(message, "暂时无法加入提取队列，请重新选择歌曲。")
		return false, errors.New("could not enqueue accompaniment")
	}
	if !added {
		_, _ = bot.Edit(message, "《"+title+"》已在提取队列中。")
		return false, nil
	}
	select {
	case state.wake <- struct{}{}:
	default:
	}
	return true, nil
}

func (app *BotApp) ingestAccompaniment(c tb.Context, args []string) error {
	if len(args) != 2 {
		return c.Respond(&tb.CallbackResponse{Text: "入库按钮无效，请使用伴奏完成卡片上的按钮。", ShowAlert: true})
	}
	if !isAccompanimentPrivateChat(c) {
		return c.Respond(&tb.CallbackResponse{Text: "请在机器人私聊操作伴奏", ShowAlert: true})
	}
	token := args[1]
	action, ok := app.getMusicAction(token)
	if !ok || action.userID != c.Sender().ID || action.chatID != c.Chat().ID {
		return c.Respond(&tb.CallbackResponse{Text: "伴奏操作已过期，请重新提取", ShowAlert: true})
	}
	if action.choice != "" || !sameMusicActionMessage(action.origin, c.Message()) {
		return c.Respond(&tb.CallbackResponse{Text: "请使用伴奏完成消息中的按钮", ShowAlert: true})
	}
	return app.ingestAccompanimentFile(c, token, action)
}

func (app *BotApp) ingestAccompanimentFile(c tb.Context, token string, action pendingMusicAction) error {
	if !app.setMusicActionBusy(token, true) {
		return c.Respond(&tb.CallbackResponse{Text: "伴奏正在入库或已处理，请查看卡片。"})
	}
	defer app.setMusicActionBusy(token, false)
	if action.localPath == "" {
		return c.Respond(&tb.CallbackResponse{Text: "伴奏临时文件已删除，请重新提取。", ShowAlert: true})
	}

	title := strings.TrimSpace(action.title)
	artist := strings.TrimSpace(action.artist)
	album := strings.TrimSpace(action.album)
	if title == "" || artist == "" {
		return c.Respond(&tb.CallbackResponse{Text: "伴奏缺少标题或艺人信息，无法入库。", ShowAlert: true})
	}
	_ = c.Respond(&tb.CallbackResponse{Text: "正在入库伴奏…"})
	coverCtx, cancelCover := context.WithTimeout(context.Background(), 15*time.Second)
	cover := app.accompanimentArtwork(coverCtx, action.accompanimentSource)
	cancelCover()
	song := &music.SongInfo{
		SongName: strings.TrimPrefix(title, artist+" - "), SongArtists: artist, SongAlbum: album, Year: action.year,
		Lyric: "[00:00.00]此歌曲为没有填词的纯音乐，请您欣赏",
		Genre: "纯音乐",
	}
	_, pending, err := storeAccompanimentAudio(app.cfg, song, action.localPath, cover)
	if err != nil {
		utils.WarnWithFormat("[Telegram] Could not store the accompaniment file")
		return c.Edit("伴奏入库失败。可重试入库，或重新提取后再试。", cloneMusicActionMarkup(action.markup))
	}
	app.musicActionMu.Lock()
	delete(app.musicActions, token)
	app.musicActionMu.Unlock()
	removeAccompanimentTempFile(action)
	heading := "✅ <b>伴奏入库成功</b>"
	if pending {
		heading = "☁️ <b>伴奏已暂存，等待上传到曲库</b>"
	}
	displayTitle := strings.TrimSpace(strings.TrimPrefix(title, artist+" - "))
	if displayTitle == "" {
		displayTitle = title
	}
	text := heading + "\n\n🎵 <b>" + utils.EscapeHTML(utils.TruncateString(displayTitle, 80)) + "</b>"
	if artist != "" {
		text += "\n🎤 " + utils.EscapeHTML(utils.TruncateString(artist, 80))
	}
	if album != "" {
		text += "\n💿 " + utils.EscapeHTML(utils.TruncateString(album, 80))
	}
	if len(cover) == 0 {
		text += "\n未能读取原曲封面。"
	}
	return c.Edit(text, tb.ModeHTML, &tb.ReplyMarkup{})
}
