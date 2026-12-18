package bot

import (
	"context"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/mvsep"
	tb "gopkg.in/telebot.v4"
)

const (
	assignLibraryPrefix           = "归档 "
	recommendLibraryPrefix        = "推荐 "
	assignLibrarySelectionText    = "已选择要整理的歌曲。"
	recommendLibrarySelectionText = "已选择推荐种子。"
)

func libraryQueryKind(text string) (kind, query string, ok bool) {
	options := []struct {
		prefix string
		kind   string
	}{
		{accompanimentPrefix, libraryPickAccompaniment},
		{assignLibraryPrefix, libraryPickAssign},
		{recommendLibraryPrefix, libraryPickRecommend},
		{musicTagPrefix, libraryPickTags},
		{aiPlaylistLibraryPrefix, libraryPickAIPlaylist},
	}
	for _, option := range options {
		bare := strings.TrimSpace(option.prefix)
		if strings.TrimSpace(text) == bare || strings.HasPrefix(text, option.prefix) {
			return option.kind, strings.TrimSpace(strings.TrimPrefix(text, bare)), true
		}
	}
	return "", "", false
}

func librarySelectionTextKind(text string) string {
	switch text {
	case accompanimentSelectionText, accompanimentLegacyText:
		return libraryPickAccompaniment
	case assignLibrarySelectionText:
		return libraryPickAssign
	case recommendLibrarySelectionText:
		return libraryPickRecommend
	case musicTagSelectionText:
		return libraryPickTags
	case aiPlaylistLibrarySelectionText:
		return libraryPickAIPlaylist
	default:
		return ""
	}
}

func librarySelectionNotice(kind string) string {
	switch kind {
	case libraryPickAssign:
		return assignLibrarySelectionText
	case libraryPickRecommend:
		return recommendLibrarySelectionText
	case libraryPickTags:
		return musicTagSelectionText
	case libraryPickAIPlaylist:
		return aiPlaylistLibrarySelectionText
	default:
		return accompanimentSelectionText
	}
}

func libraryPickStartButton(kind string) *tb.QueryResponseButton {
	switch kind {
	case libraryPickAssign:
		return &tb.QueryResponseButton{Text: "打开整理选歌", Start: "assign_search"}
	case libraryPickRecommend:
		return &tb.QueryResponseButton{Text: "打开推荐选歌", Start: "recommend_seed"}
	case libraryPickTags:
		return &tb.QueryResponseButton{Text: "打开标签选歌", Start: "music_tags"}
	case libraryPickAIPlaylist:
		return &tb.QueryResponseButton{Text: "返回 AI 歌单", Start: "ai_playlist_seed"}
	default:
		return &tb.QueryResponseButton{Text: "打开伴奏曲库", Start: "accompaniment"}
	}
}

func librarySelectionContent(app *BotApp, token, kind string) *tb.InputTextMessageContent {
	notice := librarySelectionNotice(kind)
	content := &tb.InputTextMessageContent{Text: notice}
	if prefix := app.accompanimentSelectionLink(); prefix != "" {
		content.Text = `<a href="` + prefix + token + `">` + notice + `</a>`
		content.ParseMode = tb.ModeHTML
		content.PreviewOptions = &tb.PreviewOptions{Disabled: true}
	}
	return content
}

func matchLibraryPickFiles(files []web.FileEntry, kind, query string, offset, limit int) ([]web.FileEntry, bool) {
	if kind == libraryPickAccompaniment {
		eligible := make([]web.FileEntry, 0, len(files))
		for _, file := range files {
			if file.Size > 0 && file.Size <= mvsep.MaxSourceBytes {
				eligible = append(eligible, file)
			}
		}
		files = eligible
	}
	return matchAccompanimentFiles(files, query, offset, limit)
}

func libraryFileAction(cfg *config.Config, file web.FileEntry) pendingMusicAction {
	storage := "LOCAL"
	if cfg != nil && cfg.Tidy != nil && cfg.Tidy.Mode == 2 {
		storage = "WEBDAV"
	}
	return pendingMusicAction{
		path:      file.Path,
		localPath: file.Path,
		title:     accompanimentTitle(file),
		artist:    file.Artist,
		album:     file.Album,
		extension: file.Ext,
		size:      file.Size,
		storage:   storage,
	}
}

func (app *BotApp) showLibraryPickCard(c tb.Context, title, body, prefix, button string) error {
	if !isAccompanimentPrivateChat(c) {
		return c.Send("请在机器人私聊中搜索曲库。")
	}
	markup := &tb.ReplyMarkup{}
	markup.Inline(markup.Row(markup.QueryChat(button, prefix)))
	text := title + "\n" + body
	if app.accompanimentLibrary() != nil {
		return c.Send(text, markup)
	}
	status, err := c.Bot().Send(c.Chat(), "正在读取曲库，完成后会在这条消息显示搜索按钮。")
	if err != nil {
		return err
	}
	ctx, cancel := contextWithLibraryTimeout()
	defer cancel()
	if _, err := app.waitAccompanimentLibrary(ctx); err != nil {
		text, markup = "读取曲库失败，请稍后重试。", &tb.ReplyMarkup{}
	}
	_, err = c.Bot().Edit(status, text, markup)
	return err
}

func (app *BotApp) openLibraryAssignment(c tb.Context, file web.FileEntry) error {
	if c.Sender() == nil || c.Chat() == nil || c.Chat().Type != tb.ChatPrivate {
		return nil
	}
	if assignment, ok := app.playlistAssignmentForUser(c.Chat().ID, c.Sender().ID); ok {
		if assignment.processing {
			return c.Send("歌单整理正在处理，请稍后再选。")
		}
		return app.jumpPlaylistAssignment(assignment, file)
	}
	action := libraryFileAction(app.cfg, file)
	return app.startPlaylistAssignmentForSong(c, &action)
}

func (app *BotApp) openLibraryRecommendation(c tb.Context, file web.FileEntry) error {
	title := strings.TrimSpace(accompanimentTitle(file))
	artist := strings.TrimSpace(file.Artist)
	if artist == "" {
		return c.Send("这首没有艺人信息，不能当作推荐种子。")
	}
	if err := app.discoveryAvailable(c); err != nil {
		return c.Send(err.Error())
	}
	request := discovery.TasteRequest{
		Platform:   discovery.TasteBoth,
		SeedTitle:  title,
		SeedArtist: artist,
	}
	return app.startTasteRecommendation(c, request, nil)
}

func contextWithLibraryTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), accompanimentIndexTimeout)
}

func (app *BotApp) warmedLibraryFiles(ctx context.Context) ([]web.FileEntry, bool) {
	if app == nil {
		return nil, false
	}
	if snapshot := app.accompanimentLibrary(); snapshot != nil {
		return snapshot.Files, true
	}
	waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	snapshot, err := app.waitAccompanimentLibrary(waitCtx)
	if err != nil || snapshot == nil {
		return nil, false
	}
	return snapshot.Files, true
}

func (app *BotApp) warmedLibraryCount(ctx context.Context) (bool, int) {
	files, ready := app.warmedLibraryFiles(ctx)
	if !ready {
		return false, 0
	}
	return true, len(files)
}

func matchWarmedTracks(files []web.FileEntry, query string) []web.FileEntry {
	if len(files) == 0 {
		return nil
	}
	matched, _ := matchAccompanimentFiles(files, query, 0, len(files)+1)
	return matched
}

func findWarmedTrack(files []web.FileEntry, title, artist string) (web.FileEntry, bool) {
	title = strings.ToLower(strings.TrimSpace(title))
	artist = strings.ToLower(strings.TrimSpace(artist))
	for _, file := range matchWarmedTracks(files, strings.TrimSpace(title+" "+artist)) {
		name := strings.ToLower(accompanimentTitle(file) + " " + file.Name)
		if title != "" && !strings.Contains(name, title) {
			continue
		}
		if artist != "" && !strings.Contains(strings.ToLower(file.Artist), artist) {
			continue
		}
		return file, true
	}
	return web.FileEntry{}, false
}
