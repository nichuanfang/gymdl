package bot

import (
	"context"

	tb "gopkg.in/telebot.v4"

	"github.com/nichuanfang/gymdl/utils"
)

// AIClearCommand clears the conversation and closes its idle playlist card.
func (app *BotApp) AIClearCommand(c tb.Context) error {
	if !app.aiAvailable() {
		return c.Send("AI 模式未启用。")
	}
	userID, chatID := aiScope(c)
	message, err := c.Bot().Send(c.Chat(), "🧹 正在清空当前对话…")
	if err != nil {
		return err
	}
	ctx, ready, unlock, _ := app.enqueueAITurn(context.Background(), userID, chatID, true)
	defer unlock()
	select {
	case <-ready:
	case <-ctx.Done():
		return deliverAIReply(c, message, "已由新的清空请求接替。", nil, "")
	}
	if ctx.Err() != nil {
		return deliverAIReply(c, message, "已由新的清空请求接替。", nil, "")
	}
	if err := app.aiStore.Reset(userID, chatID); err != nil {
		utils.WarnWithFormat("[AI] 清空对话失败 chat=%d: %v", chatID, err)
		if _, editErr := c.Bot().Edit(message, "❌ 清空失败，请稍后重试。"); editErr != nil {
			return c.Send("❌ 清空失败，请稍后重试。")
		}
		return nil
	}
	reply := "✅ 上下文已清空"
	if session, ok := app.getAIPlaylistSessionByChat(chatID); ok && session.userID == userID {
		if app.cancelAIPlaylistSession(session.token) {
			app.retireMaintenanceCard(session.message, aiPlaylistCancelText(session))
			reply += "，已退出歌单操作。"
		} else if _, stillOpen := app.getAIPlaylistSession(session.token); stillOpen {
			reply += "。已开始的歌单操作仍会继续，完成后可在卡片上处理。"
		}
	}
	if _, err := c.Bot().Edit(message, reply); err != nil {
		return c.Send(reply)
	}
	return nil
}
