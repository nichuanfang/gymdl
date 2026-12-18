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
	ctx, ready, unlock, _ := app.enqueueAITurn(context.Background(), userID, chatID, true)
	defer unlock()
	select {
	case <-ready:
	case <-ctx.Done():
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := app.aiStore.Reset(userID, chatID); err != nil {
		utils.WarnWithFormat("[AI] 清空对话失败 chat=%d: %v", chatID, err)
		return c.Send("❌ 清空失败，请稍后重试。")
	}
	if session, ok := app.getAIPlaylistSessionByChat(chatID); ok && session.userID == userID {
		if app.cancelAIPlaylistSession(session.token) {
			app.retireMaintenanceCard(session.message, aiPlaylistCancelText(session))
		}
	}
	return c.Send("✅ 上下文已清空")
}
