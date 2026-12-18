package bot

import (
	"context"
	"strings"
	"time"

	tb "gopkg.in/telebot.v4"
)

const (
	aiPlaylistLibraryPrefix        = "歌单 "
	aiPlaylistLibrarySelectionText = "已选择 AI 歌单种子歌曲。"
)

func aiPlaylistSeedInlineQuery(session pendingAIPlaylistSession) string {
	query := ""
	if strings.TrimSpace(session.seedRequest) != "" {
		query = aiPlaylistSeedSearchQuery(composeAIPlaylistFollowup(session, session.seedRequest))
	}
	return aiPlaylistLibraryPrefix + query
}

// Bind search results to one visit to the seed picker, including after the
// listener returns to themes and opens the picker again in the same session.
func (app *BotApp) aiPlaylistSeedQuery(user int64, query string) (pendingAIPlaylistSession, string, bool) {
	session, ok := app.getAIPlaylistSessionByChat(user)
	if !ok || session.userID != user || !session.awaitingSeed || session.processing ||
		session.pendingWrite || session.draft != nil || session.seedPickerToken == "" {
		return pendingAIPlaylistSession{}, "", false
	}
	return session, strings.TrimSpace(query), true
}

func (app *BotApp) openAIPlaylistLibrarySeed(c tb.Context, selection accompanimentSelection) error {
	session, ok := app.getAIPlaylistSession(selection.playlistToken)
	if !ok || session.userID != c.Sender().ID || session.chatID != c.Chat().ID ||
		!session.awaitingSeed || session.processing || session.pendingWrite || session.draft != nil ||
		selection.pickerToken == "" || session.seedPickerToken != selection.pickerToken {
		return c.Send("这次选歌已失效，请在当前 AI 歌单卡片点击「搜索曲库」重新选择。")
	}
	title, artist := accompanimentFileIdentity(selection.file)
	if strings.TrimSpace(title) == "" {
		return c.Send("所选歌曲缺少歌名，请重新选择。")
	}
	request := composeAIPlaylistFollowup(session, canonicalSeedLine(title, artist))
	return app.beginAIPlaylistGenerationWithPicker(c, session, request, nil, selection.pickerToken)
}

// Inline mode cannot wait for a cold library scan. Its start button returns
// here to warm the shared index, then reopens the current playlist card.
func (app *BotApp) resumeAIPlaylistSeedPicker(c tb.Context) error {
	if !isAccompanimentPrivateChat(c) {
		return c.Send("请在机器人私聊中搜索曲库。")
	}
	session, ok := app.getAIPlaylistSessionByChat(c.Chat().ID)
	if !ok || !session.awaitingSeed {
		return c.Send("选歌已过期，请重新发送 /ai_playlist 后点击「像这首歌」。")
	}
	ctx, cancel := context.WithTimeout(context.Background(), accompanimentIndexTimeout)
	defer cancel()
	if app.accompanimentLibrary() == nil {
		if err := c.Send("正在读取曲库，请稍等…"); err != nil {
			return err
		}
		if _, err := app.waitAccompanimentLibrary(ctx); err != nil {
			return c.Send("读取曲库失败，请稍后点击「搜索曲库」重试。")
		}
	}
	session, ok = app.getAIPlaylistSessionByChat(c.Chat().ID)
	if !ok || !session.awaitingSeed || session.processing || !time.Now().Before(session.expiresAt) {
		return c.Send("选歌状态已更新，请使用当前歌单卡片。")
	}
	return app.takeoverAIPlaylistCard(c, session)
}
