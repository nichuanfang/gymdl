package bot

import (
	"strconv"
	"strings"

	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

const aiEntryCallback = "ai_entry"

var aiEntryEndpoint = tb.InlineButton{Unique: aiEntryCallback}

// aiExample is a one-tap prompt on the AI card. Someone who does not yet know
// what the agent can do can start a real turn without typing anything.
type aiExample struct {
	Label  string
	Prompt string
}

var aiEntryExamples = []aiExample{
	{"推荐通勤听的歌", "推荐几首适合通勤听的歌，先说明理由，再给我候选。"},
	{"看看我的曲库", "我的曲库现在有多少首歌？看看主要艺人和已有的曲风分布，没有记录的数据请明确说明。"},
	{"整理一个歌单", "帮我看看有哪些歌单适合整理，先说结论再给建议。"},
}

// AIModeCommand switches between agent mode and the original link-only mode.
// /mode opens a picker; /mode ai and /mode normal switch directly.
func (app *BotApp) AIModeCommand(c tb.Context) error {
	if !app.aiAvailable() {
		return c.Send("AI 模式未启用，请先在配置中开启 ai.enable。")
	}
	arg := strings.ToLower(strings.TrimSpace(c.Message().Payload))
	userID, chatID := aiScope(c)
	switch arg {
	case "":
		text, markup := app.aiModePicker(c)
		return c.Send(text, tb.ModeHTML, markup)
	case "ai", "on":
		if err := app.aiStore.SetMode(userID, chatID, true); err != nil {
			utils.WarnWithFormat("[AI] 更新模式失败 chat=%d: %v", chatID, err)
			return c.Send("切换失败，请稍后重试。")
		}
		return c.Send("✅ <b>AI 模式</b>\n直接说话；发链接仍会下载。", tb.ModeHTML)
	case "normal", "off":
		if err := app.aiStore.SetMode(userID, chatID, false); err != nil {
			utils.WarnWithFormat("[AI] 更新模式失败 chat=%d: %v", chatID, err)
			return c.Send("切换失败，请稍后重试。")
		}
		return c.Send("✅ <b>普通模式</b>\n发链接下载；对话用 /ai。", tb.ModeHTML)
	default:
		return c.Send("用法：/mode 打开选择，或 /mode ai、/mode normal")
	}
}

// aiModePicker keeps both options on the card after a switch, so the tick
// moves instead of the keyboard disappearing.
func (app *BotApp) aiModePicker(c tb.Context) (string, *tb.ReplyMarkup) {
	enabled := app.aiEnabled(c)
	markup := &tb.ReplyMarkup{}
	markup.Inline(
		markup.Row(
			markup.Data(discoverySelectedLabel("AI 模式", enabled), aiModeSettingCallback, "ai"),
			markup.Data(discoverySelectedLabel("普通模式", !enabled), aiModeSettingCallback, "normal"),
		),
	)
	return aichat.ModeSummary(enabled, app.cfg.AI.DefaultMode), markup
}

func (app *BotApp) HandleAIModeCallback(c tb.Context) error {
	if !app.aiAvailable() {
		return c.Respond(&tb.CallbackResponse{Text: "AI 模式当前不可用，请稍后再试。", ShowAlert: true})
	}
	args := c.Args()
	if len(args) != 1 {
		return c.Respond(&tb.CallbackResponse{Text: "无效操作", ShowAlert: true})
	}
	userID, chatID := aiScope(c)
	// Only the two advertised values are accepted; anything else used to be
	// silently treated as "normal", so a malformed payload changed the mode.
	var enable bool
	switch args[0] {
	case "ai":
		enable = true
	case "normal":
		enable = false
	default:
		return c.Respond(&tb.CallbackResponse{Text: "无效操作", ShowAlert: true})
	}
	if err := app.aiStore.SetMode(userID, chatID, enable); err != nil {
		utils.WarnWithFormat("[AI] 更新模式失败 chat=%d: %v", chatID, err)
		return c.Respond(&tb.CallbackResponse{Text: "切换失败", ShowAlert: true})
	}
	_ = c.Respond(&tb.CallbackResponse{Text: "已切换到 " + aichat.ModeLabel(enable)})
	text, markup := app.aiModePicker(c)
	return editDiscoveryText(c.Bot(), c.Message(), text, markup, true, "")
}

// AICommand runs one agent turn without changing the chat mode. Repeating /ai
// keeps the same conversation, so the user never has to "end" anything.
func (app *BotApp) AICommand(c tb.Context) error {
	text := strings.TrimSpace(c.Message().Payload)
	if text == "" {
		return app.showAIEntry(c)
	}
	return app.runAITurn(c, text)
}

// showAIEntry is the shared "AI 对话" landing card for /ai and the /start
// button: current mode, the one rule that surprises people, and examples that
// run as soon as they are tapped.
func (app *BotApp) showAIEntry(c tb.Context) error {
	if !app.aiAvailable() {
		return c.Send("AI 模式未启用，请先在配置中开启 ai.enable。")
	}
	text, markup := app.aiEntryCard(c)
	if c.Chat() == nil {
		return c.Send(text, tb.ModeHTML, markup)
	}
	_, err := c.Bot().Send(c.Chat(), text, tb.ModeHTML, markup)
	return err
}

func (app *BotApp) aiEntryCard(c tb.Context) (string, *tb.ReplyMarkup) {
	enabled := app.aiEnabled(c)
	markup := &tb.ReplyMarkup{}
	button := func(label string, args ...string) tb.Btn {
		return markup.Data(label, aiEntryCallback, args...)
	}
	rows := []tb.Row{
		markup.Row(button("推荐通勤听的歌", "ask", "0"), button("看看我的曲库", "ask", "1")),
		markup.Row(button("AI 歌单", "playlist", "menu"), button("整理一个歌单", "ask", "2")),
		markup.Row(button("切换模式", "mode", "picker")),
	}
	markup.Inline(rows...)
	var text strings.Builder
	text.WriteString("🤖 <b>AI 助手</b>\n──────────────────\n")
	if enabled {
		text.WriteString("直接说想听什么，也可以查曲库、做歌单。")
	} else {
		text.WriteString("在 /ai 后说想听什么，或选择下面的入口。")
	}
	text.WriteString("\n\n当前：" + aichat.ModeLabel(enabled) + "\n发链接仍会下载 · /clear 清空对话")

	return text.String(), markup
}

func (app *BotApp) HandleAIEntryCallback(c tb.Context) error {
	if !app.aiAvailable() {
		return c.Respond(&tb.CallbackResponse{Text: "AI 模式当前不可用，请稍后再试。", ShowAlert: true})
	}
	args := c.Args()
	if len(args) != 2 {
		return c.Respond(&tb.CallbackResponse{Text: "无效操作", ShowAlert: true})
	}
	switch args[0] {
	case "playlist":
		if args[1] != "menu" {
			return c.Respond(&tb.CallbackResponse{Text: "无效操作"})
		}
		_ = c.Respond()
		return app.startAIPlaylist(c)
	case "mode":
		if args[1] == "picker" {
			if err := c.Respond(); err != nil {
				return err
			}
			text, markup := app.aiModePicker(c)
			return editDiscoveryText(c.Bot(), c.Message(), text, markup, true, "")
		}
		var enable bool
		switch args[1] {
		case "ai":
			enable = true
		case "normal":
			enable = false
		default:
			return c.Respond(&tb.CallbackResponse{Text: "无效操作", ShowAlert: true})
		}
		userID, chatID := aiScope(c)
		if err := app.aiStore.SetMode(userID, chatID, enable); err != nil {
			utils.WarnWithFormat("[AI] 更新模式失败 chat=%d: %v", chatID, err)
			return c.Respond(&tb.CallbackResponse{Text: "切换失败", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "已切换到 " + aichat.ModeLabel(enable)}); err != nil {
			return err
		}
		text, markup := app.aiEntryCard(c)
		return editDiscoveryText(c.Bot(), c.Message(), text, markup, true, "")
	case "ask":
		index, err := strconv.Atoi(args[1])
		if err != nil || index < 0 || index >= len(aiEntryExamples) {
			return c.Respond(&tb.CallbackResponse{Text: "这个例子已失效，请重新发送 /ai。", ShowAlert: true})
		}
		if err := c.Respond(); err != nil {
			return err
		}
		return app.runAITurn(c, aiEntryExamples[index].Prompt)
	}
	return c.Respond(&tb.CallbackResponse{Text: "无效操作", ShowAlert: true})
}
