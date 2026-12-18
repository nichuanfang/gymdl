package bot

import (
	tb "gopkg.in/telebot.v4"
)

func (app *BotApp) registerHandlers() {
	app.bot.Use(app.recoverMiddleware())
	app.bot.Use(app.LoggingMiddleware)
	app.bot.Use(app.AuthMiddleware)

	// 欢迎语
	app.bot.Handle("/start", func(c tb.Context) error {
		switch c.Message().Payload {
		case "accompaniment":
			return app.showAccompanimentLibrary(c, "")
		case "assign_search":
			return app.showLibraryPickCard(c, "整理歌单", "选择要整理的歌曲。", assignLibraryPrefix, "搜索曲库")
		case "recommend_seed":
			return app.showLibraryPickCard(c, "猜你喜欢", "选择一首歌，查找相似歌曲。", recommendLibraryPrefix, "像曲库这首")
		case "music_tags":
			return app.showMusicTagPicker(c)
		case "ai_playlist_seed":
			return app.resumeAIPlaylistSeedPicker(c)
		}
		return StartCommand(c)
	})

	// 帮助信息
	app.bot.Handle("/help", HelpCommand)
	app.bot.Handle(&startActionEndpoint, app.HandleStartActionCallback)

	// qq音乐登录
	app.bot.Handle("/qq_login", app.QQLoginCommand)

	app.bot.Handle("/status", app.StatusCommand)
	app.bot.Handle(&serviceStatusEndpoint, app.HandleServiceStatusCallback)

	// 歌单整理
	app.bot.Handle("/assign_playlist", app.AssignPlaylistCommand)
	app.bot.Handle("/card_review", app.CardReviewCommand)
	app.bot.Handle("/playlist_desc", app.PlaylistDescCommand)
	app.bot.Handle(&playlistDescEndpoint, app.HandlePlaylistDescCallback)

	// AI智能歌单
	app.bot.Handle("/ai_playlist", app.AIPlaylistCommand)

	app.bot.Handle("/rediscover", app.RediscoverCommand)
	app.bot.Handle("/recommend", app.RecommendCommand)
	app.bot.Handle("/favorites", app.FavoritesCommand)
	app.bot.Handle("/audio_check", app.AudioCheckCommand)
	app.bot.Handle("/music_tags", app.MusicTagsCommand)
	app.bot.Handle("/accompaniment", app.AccompanimentCommand)
	app.bot.Handle(tb.OnQuery, app.HandleAccompanimentQuery)
	app.bot.Handle(tb.OnInlineResult, app.HandleAccompanimentChoice)
	app.bot.Handle(&accompanimentEndpoint, app.HandleAccompanimentCallback)
	app.bot.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
	app.bot.Handle(&audioCheckEndpoint, app.HandleAudioCheckCallback)
	app.bot.Handle(&musicTagEndpoint, app.HandleMusicTagCallback)

	// AI 模式切换
	app.bot.Handle("/mode", app.AIModeCommand)
	app.bot.Handle("/ai", app.AICommand)
	app.bot.Handle("/clear", app.AIClearCommand)
	app.bot.Handle("/new", app.AIClearCommand)

	// 清空回收站
	app.bot.Handle("/empty_trash", app.EmptyTrashCommand)

	// 指令注册器
	app.bot.Handle("/set_commands", SetCommands)

	// 普通文本
	app.bot.Handle(tb.OnText, app.HandleText)

	// 处理音频
	app.bot.Handle(tb.OnAudio, app.HandleAudio)

	// 处理Callback
	app.bot.Handle(&duplicateCallbackEndpoint, app.HandleDuplicateMusicCallback)
	app.bot.Handle(&musicActionCallbackEndpoint, app.HandleMusicActionCallback)
	app.bot.Handle(&playlistAssignmentCallbackEndpoint, app.HandlePlaylistAssignmentCallback)
	app.bot.Handle(&aiPlaylistCallbackEndpoint, app.HandleAIPlaylistCallback)
	app.bot.Handle(&emptyTrashCallbackEndpoint, app.HandleEmptyTrashCallback)
	app.bot.Handle(&maintenanceHoldEndpoint, app.HandleMaintenanceHoldCallback)
	app.bot.Handle(&aiCandidateEndpoint, app.HandleAICandidateCallback)
	app.bot.Handle(&aiModeSettingEndpoint, app.HandleAIModeCallback)
	app.bot.Handle(&aiEntryEndpoint, app.HandleAIEntryCallback)
	app.bot.Handle(tb.OnCallback, app.HandleCallBack)

}
