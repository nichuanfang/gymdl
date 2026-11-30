package bot

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/mvsep"
	"github.com/nichuanfang/gymdl/processor"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	"golang.org/x/sync/singleflight"
	tb "gopkg.in/telebot.v4"
)

const (
	accompanimentPrefix       = "伴奏 "
	accompanimentPageSize     = 15
	accompanimentSelectionTTL = 15 * time.Minute
)

var accompanimentEndpoint = tb.InlineButton{Unique: "acc"}

type accompanimentState struct {
	queue   *accompanimentQueue
	cancel  context.CancelFunc
	done    chan struct{}
	wake    chan struct{}
	queueMu sync.Mutex

	mu            sync.Mutex
	index         []web.FileEntry
	libraryCovers map[string]string
	coversExpires time.Time
	indexExpires  time.Time
	indexFlight   singleflight.Group
	selections    map[string]accompanimentSelection
}

type accompanimentSelection struct {
	user      int64
	file      web.FileEntry
	messageID int
	inline    bool
	expires   time.Time
}

func (app *BotApp) accompanimentEnabled() bool {
	return app.cfg != nil && app.cfg.Telegram != nil && app.cfg.Telegram.Accompaniment != nil &&
		app.cfg.Tidy != nil && app.cfg.Telegram.Accompaniment.Enable && strings.TrimSpace(app.cfg.Telegram.Accompaniment.APIKey) != ""
}

func (app *BotApp) AccompanimentCommand(c tb.Context) error {
	if c.Sender() == nil || c.Chat() == nil || c.Chat().Type != tb.ChatPrivate || c.Chat().ID != c.Sender().ID {
		return c.Send("请在机器人私聊中使用 /accompaniment。")
	}
	if !app.accompanimentEnabled() || app.accompaniment.queue == nil {
		return c.Send("伴奏提取尚未启用，请配置 MVSep 免费账户的 API token。")
	}
	query := strings.TrimSpace(c.Message().Payload)
	if query == "" {
		markup := &tb.ReplyMarkup{}
		markup.Inline(markup.Row(markup.QueryChat("搜索曲库", accompanimentPrefix)))
		app.accompanimentIndexRefresh()
		return c.Send("提取伴奏\n按歌名、歌手或专辑搜索曲库。也可以在 /accompaniment 后描述想找的歌。", markup)
	}
	return app.sendAccompanimentSearch(c, query)
}

func (app *BotApp) accompanimentIndexRefresh() <-chan singleflight.Result {
	state := &app.accompaniment
	return state.indexFlight.DoChan("library", func() (any, error) {
		state.mu.Lock()
		index, expires := state.index, state.indexExpires
		state.mu.Unlock()
		if time.Now().Before(expires) {
			return index, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		files, incomplete, err := web.ListAllLibraryAudio(ctx, app.cfg)
		if err != nil || incomplete {
			return nil, errors.New("accompaniment library index unavailable")
		}
		files = slices.DeleteFunc(files, func(file web.FileEntry) bool {
			return file.Size <= 0 || file.Size > mvsep.MaxSourceBytes
		})
		sort.Slice(files, func(i, j int) bool {
			if !files[i].ModTime.Equal(files[j].ModTime) {
				return files[i].ModTime.After(files[j].ModTime)
			}
			return files[i].Path < files[j].Path
		})
		state.mu.Lock()
		state.index, state.indexExpires = files, time.Now().Add(3*time.Minute)
		state.mu.Unlock()
		return files, nil
	})
}

func (app *BotApp) searchAccompaniment(query string, offset, limit int, wait time.Duration) ([]web.FileEntry, bool, error) {
	if offset < 0 || offset > 100000 {
		return nil, false, nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var files []web.FileEntry
	select {
	case result := <-app.accompanimentIndexRefresh():
		if result.Err != nil {
			return nil, false, result.Err
		}
		files = result.Val.([]web.FileEntry)
	case <-timer.C:
		return nil, false, context.DeadlineExceeded
	}
	words := strings.Fields(strings.ToLower(query))
	matched := make([]web.FileEntry, 0, limit)
	for _, file := range files {
		haystack := strings.ToLower(file.Name + " " + file.Artist + " " + file.Album)
		if slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(haystack, word) }) {
			continue
		}
		if offset > 0 {
			offset--
			continue
		}
		if len(matched) == limit {
			return matched, true, nil
		}
		matched = append(matched, file)
	}
	return matched, false, nil
}

func (app *BotApp) HandleAccompanimentQuery(c tb.Context) error {
	resp := &tb.QueryResponse{Results: tb.Results{}, IsPersonal: true, CacheTime: 1}
	q := c.Query()
	// Telegram reports the type, but not the ID, of the chat that opened inline mode.
	if q == nil || c.Sender() == nil {
		return nil
	}
	if !app.accompanimentEnabled() || app.accompaniment.queue == nil ||
		(q.ChatType != "sender" && q.ChatType != "private") ||
		(strings.TrimSpace(q.Text) != strings.TrimSpace(accompanimentPrefix) && !strings.HasPrefix(q.Text, accompanimentPrefix)) {
		return c.Answer(resp)
	}
	offset, _ := strconv.Atoi(q.Offset)
	query := strings.TrimSpace(strings.TrimPrefix(q.Text, strings.TrimSpace(accompanimentPrefix)))
	files, more, err := app.searchAccompaniment(query, offset, accompanimentPageSize, 2*time.Second)
	if err != nil {
		resp.Results = append(resp.Results, &tb.ArticleResult{Title: "曲库暂未就绪", Description: "稍后继续输入，或使用 /accompaniment 关键词",
			ResultBase: tb.ResultBase{Content: &tb.InputTextMessageContent{Text: "曲库暂未就绪，请稍后重试。"}}})
	}
	covers := app.accompanimentCoverURLs()
	for _, file := range files {
		token := app.newAccompanimentSelection(c.Sender().ID, file, true)
		markup := &tb.ReplyMarkup{}
		markup.Inline(markup.Row(markup.Data("在机器人私聊确认", accompanimentEndpoint.Unique, "pick", token)))
		title := accompanimentTitle(file)
		resp.Results = append(resp.Results, &tb.ArticleResult{
			ResultBase: tb.ResultBase{ID: token, ReplyMarkup: markup,
				Content: &tb.InputTextMessageContent{Text: "已选择一首歌曲。请在机器人私聊确认提取。"}},
			Title: title, Description: accompanimentDescription(file),
			ThumbURL:   app.accompanimentCoverURL(file, covers),
			ThumbWidth: 300, ThumbHeight: 300,
		})
	}
	if more {
		resp.NextOffset = strconv.Itoa(offset + accompanimentPageSize)
	}
	return c.Answer(resp)
}

// accompanimentCoverURLs resolves library file paths to Navidrome cover IDs.
// A missing or ambiguous path simply omits the thumbnail.
func (app *BotApp) accompanimentCoverURLs() map[string]string {
	state := &app.accompaniment
	state.mu.Lock()
	covers, expires := state.libraryCovers, state.coversExpires
	state.mu.Unlock()
	if time.Now().Before(expires) {
		return covers
	}
	if app.cfg == nil || app.cfg.PlaylistOrganizer == nil {
		return covers
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	songs, err := discovery.ReadNavidromeSongRefs(ctx, app.cfg.PlaylistOrganizer, nil)
	if err != nil {
		state.mu.Lock()
		state.coversExpires = time.Now().Add(30 * time.Second)
		state.mu.Unlock()
		return covers
	}
	byPath := make(map[string][]string, len(songs))
	for _, song := range songs {
		key := libraryCoverPath(song.Path)
		if strings.TrimSpace(song.ID) == "" || key == "" {
			continue
		}
		byPath[key] = append(byPath[key], song.ID)
	}
	resolved := make(map[string]string, len(songs))
	for _, song := range songs {
		key := libraryCoverPath(song.Path)
		if len(byPath[key]) == 1 {
			resolved[key] = song.ID
		}
	}
	state.mu.Lock()
	state.libraryCovers, state.coversExpires = resolved, time.Now().Add(3*time.Minute)
	state.mu.Unlock()
	return resolved
}

func libraryCoverPath(value string) string {
	value = strings.ReplaceAll(strings.TrimSpace(value), "\\", "/")
	return strings.TrimPrefix(value, "/")
}

func (app *BotApp) accompanimentCoverURL(file web.FileEntry, covers map[string]string) string {
	if len(covers) == 0 || app.cfg == nil || app.cfg.PlaylistOrganizer == nil {
		return ""
	}
	id := covers[libraryCoverPath(file.Path)]
	base, err := playlistWebAppBaseURL(app.cfg.PlaylistOrganizer.WebAppURL)
	if err != nil || id == "" {
		return ""
	}
	base.Path = "/api/discovery/library-cover/" + id
	return base.String()
}

func accompanimentTitle(file web.FileEntry) string {
	return strings.TrimSuffix(file.Name, filepath.Ext(file.Name))
}

func accompanimentDescription(file web.FileEntry) string {
	return strings.Join(slices.DeleteFunc([]string{file.Artist, file.Album, strings.ToUpper(strings.TrimPrefix(file.Ext, "."))}, func(value string) bool { return value == "" }), " · ")
}

func (app *BotApp) newAccompanimentSelection(user int64, file web.FileEntry, inline bool) string {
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
	state.selections[token] = accompanimentSelection{user: user, file: file, inline: inline, expires: now.Add(accompanimentSelectionTTL)}
	return token
}

func (app *BotApp) HandleAccompanimentCallback(c tb.Context) error {
	args := c.Args()
	if len(args) < 2 || c.Callback() == nil || c.Sender() == nil || !app.accompanimentEnabled() || app.accompaniment.queue == nil {
		return c.Respond(&tb.CallbackResponse{Text: "伴奏操作不可用", ShowAlert: true})
	}
	action, token := args[0], args[1]
	if action == "ingest" {
		return app.ingestAccompaniment(c, args)
	}
	if len(args) != 2 {
		return c.Respond(&tb.CallbackResponse{Text: "按钮无效", ShowAlert: true})
	}
	user := c.Sender().ID
	state := &app.accompaniment
	state.mu.Lock()
	selection, ok := state.selections[token]
	if !ok || selection.user != user || !time.Now().Before(selection.expires) {
		state.mu.Unlock()
		return c.Respond(&tb.CallbackResponse{Text: "按钮已过期或不属于你，请重新搜索。", ShowAlert: true})
	}
	switch action {
	case "pick":
		if selection.messageID != 0 || (selection.inline != c.Callback().IsInline()) ||
			(!selection.inline && (c.Chat() == nil || c.Chat().Type != tb.ChatPrivate || c.Chat().ID != user)) {
			state.mu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "请在机器人私聊选择歌曲。", ShowAlert: true})
		}
		delete(state.selections, token)
		state.mu.Unlock()
		_ = c.Respond(&tb.CallbackResponse{Text: "请在机器人私聊确认上传"})
		return app.openAccompanimentConfirmation(c.Bot(), token, selection)
	case "queue", "cancel":
		if c.Chat() == nil || c.Chat().Type != tb.ChatPrivate || c.Chat().ID != user || c.Message() == nil ||
			selection.messageID == 0 || c.Message().ID != selection.messageID {
			state.mu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "请在机器人私聊的确认消息中操作。", ShowAlert: true})
		}
		if action == "cancel" {
			delete(state.selections, token)
			state.mu.Unlock()
			_ = c.Respond()
			return c.Edit("已取消提取。", &tb.ReplyMarkup{})
		}
	default:
		state.mu.Unlock()
		return c.Respond(&tb.CallbackResponse{Text: "按钮无效", ShowAlert: true})
	}
	delete(state.selections, token)
	state.mu.Unlock()

	// Write the queue status before the worker can edit the same card.
	state.queueMu.Lock()
	defer state.queueMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	added, err := state.queue.enqueue(ctx, token, user, selection.messageID, selection.file, app.cfg.Tidy.Mode)
	if err != nil {
		state.mu.Lock()
		state.selections[token] = selection
		state.mu.Unlock()
		return c.Respond(&tb.CallbackResponse{Text: "暂时无法加入队列，请重试。", ShowAlert: true})
	}
	if !added {
		_ = c.Respond()
		return c.Edit("这首歌已在提取队列中。", &tb.ReplyMarkup{})
	}
	_ = c.Respond(&tb.CallbackResponse{Text: "已加入提取队列"})
	err = c.Edit("《"+accompanimentTitle(selection.file)+"》已加入提取队列。完成后会在私聊发送伴奏。", &tb.ReplyMarkup{})
	select {
	case state.wake <- struct{}{}:
	default:
	}
	return err
}

func (app *BotApp) HandleAccompanimentChoice(c tb.Context) error {
	choice := c.InlineResult()
	if choice == nil || c.Sender() == nil || !app.accompanimentEnabled() || app.accompaniment.queue == nil {
		return nil
	}
	state := &app.accompaniment
	state.mu.Lock()
	selection, ok := state.selections[choice.ResultID]
	if !ok || !selection.inline || selection.user != c.Sender().ID || !time.Now().Before(selection.expires) {
		state.mu.Unlock()
		return nil
	}
	delete(state.selections, choice.ResultID)
	state.mu.Unlock()
	return app.openAccompanimentConfirmation(c.Bot(), choice.ResultID, selection)
}

func (app *BotApp) openAccompanimentConfirmation(bot tb.API, token string, selection accompanimentSelection) error {
	err := app.sendAccompanimentConfirmation(bot, selection)
	if err != nil {
		state := &app.accompaniment
		state.mu.Lock()
		state.selections[token] = selection
		state.mu.Unlock()
	}
	return err
}

func (app *BotApp) sendAccompanimentConfirmation(bot tb.API, selection accompanimentSelection) error {
	// The selected inline message may be outside the bot chat. Always ask for
	// upload confirmation, and later deliver the audio, in the selector's DM.
	chat := tb.ChatID(selection.user)
	token := app.newAccompanimentSelection(selection.user, selection.file, false)
	markup := &tb.ReplyMarkup{}
	markup.Inline(markup.Row(markup.Data("确认并加入队列", accompanimentEndpoint.Unique, "queue", token),
		markup.Data("取消", accompanimentEndpoint.Unique, "cancel", token)))
	text := fmt.Sprintf("提取《%s》的伴奏？\n%s\n\n确认后会上传完整音频到 MVSep，使用免费额度。完成后在本私聊发送 MP3。",
		accompanimentTitle(selection.file), accompanimentDescription(selection.file))
	message, err := bot.Send(chat, text, markup)
	if err == nil && (message == nil || message.ID == 0) {
		err = errors.New("missing Telegram confirmation message")
	}
	state := &app.accompaniment
	state.mu.Lock()
	defer state.mu.Unlock()
	if err != nil {
		delete(state.selections, token)
		return err
	}
	confirmed := state.selections[token]
	confirmed.messageID = message.ID
	state.selections[token] = confirmed
	return nil
}

func (app *BotApp) ingestAccompaniment(c tb.Context, args []string) error {
	if len(args) != 3 || c.Chat() == nil || c.Chat().Type != tb.ChatPrivate || c.Sender() == nil || c.Chat().ID != c.Sender().ID {
		return c.Respond(&tb.CallbackResponse{Text: "请在机器人私聊操作伴奏", ShowAlert: true})
	}
	action, ok := app.getMusicAction(args[2])
	if !ok || action.userID != c.Sender().ID || action.chatID != c.Chat().ID {
		return c.Respond(&tb.CallbackResponse{Text: "伴奏操作已过期，请重新提取", ShowAlert: true})
	}
	if action.choice != "" || !sameMusicActionMessage(action.origin, c.Message()) {
		return c.Respond(&tb.CallbackResponse{Text: "请使用伴奏完成消息中的按钮", ShowAlert: true})
	}
	_ = c.Respond(&tb.CallbackResponse{Text: "正在入库伴奏…"})
	return app.ingestAccompanimentFile(c, args[2], action)
}

func (app *BotApp) ingestAccompanimentFile(c tb.Context, token string, action pendingMusicAction) error {
	if action.localPath == "" {
		return c.Edit("伴奏临时文件已删除，请重新提取。", &tb.ReplyMarkup{})
	}
	if !app.setMusicActionBusy(token, true) {
		return c.Edit("伴奏已在入库，请稍候。", &tb.ReplyMarkup{})
	}
	defer app.setMusicActionBusy(token, false)

	title := strings.TrimSpace(action.title)
	artist := strings.TrimSpace(action.artist)
	album := strings.TrimSpace(action.album)
	if title == "" || artist == "" {
		return c.Edit("伴奏缺少标题或艺人信息，无法入库。", &tb.ReplyMarkup{})
	}
	song := &music.SongInfo{
		SongName: title, SongArtists: artist, SongAlbum: album,
		FileExt: action.extension, MusicSize: action.size,
		SourceURL: action.sourceURL, MusicPath: action.localPath,
		Tidy: processor.DetermineTidyType(app.cfg),
	}
	dest, err := storeAccompanimentAudio(app.cfg, song, action.localPath)
	if err != nil {
		return c.Edit("伴奏入库失败："+utils.EscapeHTML(utils.TruncateString(err.Error(), 220)), &tb.ReplyMarkup{})
	}
	removeAccompanimentTempFile(action)
	heading := "✅ <b>伴奏入库成功</b>"
	text := heading + "\n\n🎵 <b>" + utils.EscapeHTML(utils.TruncateString(title, 80)) +
		"</b>\n🎤 " + utils.EscapeHTML(utils.TruncateString(artist, 80)) +
		"\n📁 " + utils.EscapeHTML(dest)
	return c.Edit(text, &tb.ReplyMarkup{})
}
