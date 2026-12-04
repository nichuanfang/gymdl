package bot

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/internal/audiodupe"
	"github.com/nichuanfang/gymdl/internal/bot/dispatch"
	"github.com/nichuanfang/gymdl/utils"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/core/linkparser"
	"github.com/nichuanfang/gymdl/internal/musicdedupe"
	"github.com/nichuanfang/gymdl/processor"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/processor/video"
	tb "gopkg.in/telebot.v4"
)

// HandleText 精简版交互逻辑
func (app *BotApp) HandleText(c tb.Context) error {
	text := c.Text()
	if handled, err := app.handleMusicTagText(c); handled {
		return err
	}
	if text == accompanimentSelectionText || text == accompanimentLegacyText || text == assignLibrarySelectionText || text == recommendLibrarySelectionText || text == musicTagSelectionText {
		if handled, err := app.handleLibrarySelectionMessage(c); handled {
			return err
		}
	}
	// Use a per-message config snapshot so safe WebUI hot-reload fields apply only
	// to new tasks and never change a task while it is running.
	taskConfig := config.WithLiveTaskOverrides(app.cfg)
	link, executor := linkparser.ParseLinkWithConfig(taskConfig, text)
	if link == "" {
		if handled, err := app.handlePlaylistDescText(c, false); handled {
			return err
		}
		if handled, err := app.handleAIPlaylistText(c); handled {
			return err
		}
		// No link: this is a conversation, not a download. AI mode takes plain
		// text; normal mode keeps the original "unsupported" behaviour.
		if app.aiEnabled(c) {
			return app.runAITurn(c, text)
		}
		const hint = "这不是歌曲链接。\n\n发链接会直接下载。想聊天或查曲库，用 /ai，或点下面的按钮切换到 AI 模式。按口味推荐一首用 /recommend。"
		if !app.aiAvailable() {
			return c.Send("这不是歌曲链接。\n\n发送歌曲链接可下载；猜你喜欢用 /recommend，找回遗珠用 /rediscover。")
		}
		markup := &tb.ReplyMarkup{}
		markup.Inline(markup.Row(markup.Data("切换到 AI 模式", aiModeSettingCallback, "ai")))
		return c.Send(hint, markup)
	}
	app.handlePlaylistDescText(c, true)
	user := c.Sender()
	b := c.Bot()
	// Links always take priority over AI mode so sharing a track never starts a
	// chat turn and never needs the user to leave the conversation first.
	if c.Chat() == nil {
		return c.Send("无法读取 Telegram 聊天信息，请重新发送链接。")
	}
	msg, err := b.Send(c.Chat(), "🔍 正在识别链接...")
	if err != nil {
		return err
	}
	utils.InfoWithFormat("[Telegram] 已识别链接 平台=%s", executor.Name())

	// 创建会话对象
	session := &dispatch.Session{
		Text:                    text,
		Context:                 c,
		User:                    user,
		Bot:                     b,
		Msg:                     msg,
		Link:                    link,
		Start:                   time.Now(),
		Cfg:                     taskConfig,
		CreateMusicActionMarkup: app.musicActionMarkup,
		SetMusicActionMessages:  app.setMusicActionMessages,
	}
	switch expr := executor.(type) {
	case music.Processor:
		// 初始化音乐处理器
		expr.Init(taskConfig)
		err = app.handleMusicWithDuplicateCheck(session, expr)
	case video.Processor:
		// 初始化视频处理器
		expr.Init(taskConfig)
		err = session.HandleVideo(expr)
	default:
		err = errors.New(fmt.Sprintf("未知处理器类型: %v", expr))
	}
	if err != nil {
		if music.IsQQShareLinkError(err) || errors.Is(err, errMusicDownloadAlreadyProcessing) ||
			errors.Is(err, errDuplicateConfirmationPending) || errors.Is(err, errMusicDedupeUnavailable) {
			return nil // handleMusicWithDuplicateCheck already edited the status message
		}
		errMsg := fmt.Sprintf(
			"❌ 处理失败\n\n"+
				"处理器: %s\n"+
				"详情: %s",
			utils.EscapeHTML(processorDisplayName(executor)), utils.EscapeHTML(utils.TruncateString(err.Error(), 400)),
		)
		_, _ = b.Edit(msg, errMsg, tb.ModeHTML)
	}
	return nil
}

// HandleAudio 处理音频
func (app *BotApp) HandleAudio(c tb.Context) error {
	if c.Message() == nil || c.Message().Audio == nil {
		return c.Send("❌ 没有收到可处理的音频文件，请重新发送。")
	}
	file := &c.Message().Audio.File
	if file.FileSize > 20*1024*1024 {
		return c.Send("❌ 音频超过 Telegram 机器人的下载限制（20 MB），请发送较小的文件。")
	}

	text := c.Text()
	user := c.Sender()
	b := c.Bot()

	// 初始提示
	if c.Chat() == nil {
		return c.Send("无法读取 Telegram 聊天信息，请重新发送音频。")
	}
	msg, err := b.Send(c.Chat(), "🎧 正在处理音频...")
	if err != nil {
		return err
	}

	// New Telegram audio tasks also capture the currently active safe overrides.
	taskConfig := config.WithLiveTaskOverrides(app.cfg)
	// 创建会话对象
	session := &dispatch.Session{
		Text:                    text,
		Context:                 c,
		User:                    user,
		Bot:                     b,
		Msg:                     msg,
		Start:                   time.Now(),
		Cfg:                     taskConfig,
		CreateMusicActionMarkup: app.musicActionMarkup,
		SetMusicActionMessages:  app.setMusicActionMessages,
	}

	forwardProcessor := &music.ForwardProcessor{}
	forwardProcessor.Init(taskConfig)

	// 获取文件流 最大支持20MB
	closer, err := b.File(file)
	if err != nil {
		_, _ = b.Edit(msg, fmt.Sprintf("处理失败：%s", err.Error()))
		return nil
	}
	defer closer.Close()

	// 读取全部文件内容
	data, err := io.ReadAll(closer)
	if err != nil {
		_, _ = b.Edit(msg, fmt.Sprintf("处理失败：%s", err.Error()))
		return nil
	}

	// data 完整的音频字节数组
	forwardProcessor.AudioBytes = data
	// file.FilePath
	fileName := strings.TrimSpace(c.Message().Audio.FileName)
	if fileName == "" {
		fileName = file.FilePath
	}
	forwardProcessor.FileName = filepath.Base(fileName)
	if forwardProcessor.FileName == "." || forwardProcessor.FileName == string(filepath.Separator) || strings.TrimSpace(forwardProcessor.FileName) == "" {
		_, _ = b.Edit(msg, "❌ 音频文件名无效，请重新发送文件。")
		return nil
	}
	identity := musicdedupe.Track{Platform: string(processor.LinkForwardMusic)}
	app.attachDownloadRecorder(session, processor.LinkForwardMusic, identity)
	session.AskSimilar = app.askSimilarAudio(session, identity, "", nil)

	// 处理音频
	err = session.HandleMusic(forwardProcessor)
	if err != nil {
		if errors.Is(err, errDuplicateConfirmationPending) {
			return nil
		}
		var heard *audiodupe.LibraryMatch
		if errors.As(err, &heard) {
			return nil
		}
		_, _ = b.Edit(msg, fmt.Sprintf("处理失败：%s", err.Error()))
		return nil
	}
	return nil
}

func processorDisplayName(value processor.Processor) string {
	if value == nil {
		return "未知"
	}
	return string(value.Name())
}
