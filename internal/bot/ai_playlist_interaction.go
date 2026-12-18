package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"go.uber.org/zap"
	tb "gopkg.in/telebot.v4"
)

const (
	aiPlaylistSessionTTL     = 20 * time.Minute
	aiPlaylistPreviewLimit   = 10
	aiPlaylistDetailPageSize = 1
	aiPlaylistTargetPageSize = 8
	aiPlaylistSeedPageSize   = 4
	aiPlaylistTrackLineRunes = 60
	// Reorder lines add the release year, so they get a little more room.
	aiPlaylistReorderTrackLineRunes = 72
	aiPlaylistWebPreviewLimit       = 10
	aiPlaylistRequestMaxRunes       = 500
	aiPlaylistCallbackUnique        = "ai_playlist"
)

var aiPlaylistCallbackEndpoint = tb.InlineButton{Unique: aiPlaylistCallbackUnique}

type pendingAIPlaylistSession struct {
	operation        playlistOperation
	managing         bool
	advanced         bool
	themeMenu        bool
	themePage        int
	moreOrder        bool
	previewMore      bool
	savedPreviews    map[playlistOperation]aiPlaylistSavedPreview
	completionText   string
	previewBaseURL   string
	requestedCount   int
	token            string
	userID           int64
	chatID           int64
	message          *tb.Message
	totalPlaylists   int
	playlists        []aiPlaylist
	resumePlaylists  []aiPlaylist
	targetPage       int
	resumePlans      map[string]aiPlaylistResumePlan
	target           aiPlaylist
	creating         bool
	awaitingName     bool
	newPlaylistName  string
	createIntentID   string
	createIntents    []aiPlaylistCreateIntent
	request          string
	initialRequest   string
	excludedIDs      []string
	draft            *aiPlaylistDraft
	previewDetails   bool
	previewPage      int
	awaitingInput    bool
	awaitingSeed     bool
	seedRequest      string
	seedChoices      []aiPlaylistSeedChoice
	seedMore         bool
	seedPage         int
	confirmingDelete bool
	processing       bool
	pendingWrite     bool
	orderUndo        *aiPlaylistOrderUndo
	review           *playlistReviewSession
	reviewRevision   uint64
	notice           string
	expiresAt        time.Time
}

type aiPlaylistPreset struct {
	ID    string
	Label string
	Text  string
}

var aiPlaylistPresets = []aiPlaylistPreset{
	{ID: "commute", Label: "通勤节奏", Text: "适合通勤聆听，节奏明快但不吵，旋律容易进入状态。"},
	{ID: "focus", Label: "专注工作", Text: "适合专注工作，编曲克制、节奏稳定，避免过强的人声和情绪起伏。"},
	{ID: "night", Label: "夜间放松", Text: "适合夜晚放松，温柔舒缓、氛围安静，适合慢慢听。"},
	{ID: "workout", Label: "运动提神", Text: "适合运动，节奏有推动力、情绪积极，听起来有活力。"},
	{ID: "rain", Label: "雨天氛围", Text: "适合雨天独处，氛围感强、情绪细腻，整体不宜太激烈。"},
	{ID: "inst", Label: "器乐纯享", Text: "以纯音乐和器乐为主，适合作为背景聆听，避免明显人声。"},
}

func aiPlaylistSeedNotice() string {
	return "点选一首歌曲，再生成类似风格的歌单；也可以输入歌名或「歌名 - 歌手」缩小范围。"
}

func aiPlaylistCommandRequest(raw string) (string, error) {
	request := strings.TrimSpace(raw)
	if len([]rune(request)) > aiPlaylistRequestMaxRunes {
		return "", errors.New("歌单要求过长")
	}
	return request, nil
}

func (app *BotApp) startAIPlaylist(c tb.Context) error {
	if c.Chat() == nil || c.Sender() == nil {
		return c.Send("无法读取 Telegram 会话信息，请在聊天中重新发送 /ai_playlist。")
	}
	var payload string
	if message := c.Message(); message != nil {
		payload = message.Payload
	}
	request, err := aiPlaylistCommandRequest(payload)
	if err != nil {
		return c.Send("歌单要求最多 500 个字符，请精简后重试。")
	}
	// Re-sending /ai_playlist brings the open card to the bottom with its menu,
	// target, preview and pending input intact.
	if session, ok := app.getAIPlaylistSessionByChat(c.Chat().ID); ok && session.userID == c.Sender().ID {
		if request != "" && session.awaitingInput {
			return app.beginAIPlaylistGeneration(c, session, composeAIPlaylistFollowup(session, request), nil)
		}
		return app.takeoverAIPlaylistCard(c, session)
	}
	if hold, blocked := app.beginMaintenanceCommand(c, "i"); blocked {
		return app.presentMaintenanceHold(c, hold, "i", nil)
	}
	service, err := app.openAIPlaylistService()
	if err != nil {
		return c.Send("AI 智能歌单服务尚未配置：" + err.Error())
	}
	app.playlistMaintenanceStartMu.Lock()
	hold, ended, blocked := app.clearIdleMaintenanceConflictsLocked(c.Chat().ID, "i")
	if blocked {
		app.playlistMaintenanceStartMu.Unlock()
		app.editEndedMaintenanceCards(c, ended)
		_ = service.close()
		return app.presentMaintenanceHold(c, hold, "i", nil)
	}
	loading := "正在读取歌单…"
	if request != "" {
		loading = "正在准备歌单预览…"
	}
	message, err := c.Bot().Send(c.Chat(), loading)
	if err != nil {
		app.playlistMaintenanceStartMu.Unlock()
		app.editEndedMaintenanceCards(c, ended)
		_ = service.close()
		return err
	}
	session := pendingAIPlaylistSession{
		token:          strings.ReplaceAll(uuid.NewString(), "-", ""),
		previewBaseURL: aiPlaylistPreviewBaseURL(app),
		userID:         c.Sender().ID,
		chatID:         c.Chat().ID,
		message:        message,
		initialRequest: request,
		resumePlans:    make(map[string]aiPlaylistResumePlan),
		processing:     true,
		expiresAt:      time.Now().Add(aiPlaylistSessionTTL),
	}
	registered := app.registerAIPlaylistSession(session)
	app.playlistMaintenanceStartMu.Unlock()
	app.editEndedMaintenanceCards(c, ended)
	if !registered {
		_ = service.close()
		if again, ok := app.chatMaintenanceHold(session.chatID, ""); ok {
			hold = again
		} else {
			hold = maintenanceHold{text: "AI 歌单还开着。", busyText: "AI 歌单正在处理，请稍等。"}
		}
		return app.presentMaintenanceHold(c, hold, "i", message)
	}
	go app.prepareAIPlaylistMenu(session.token, service)
	return nil
}

func (app *BotApp) prepareAIPlaylistMenu(token string, service *aiPlaylistService) {
	defer func() {
		if err := service.close(); err != nil {
			logger.Warn("AI playlist resume store close failed", zap.Error(err))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), playlistAssignmentTimeout)
	defer cancel()
	session, ok := app.getAIPlaylistSession(token)
	if !ok {
		return
	}
	if request := strings.TrimSpace(session.initialRequest); request != "" {
		session.initialRequest = ""
		session.operation = playlistSuggest
		session.request = request
		session.awaitingInput = true
		session.processing = false
		app.updateAIPlaylistSession(session)
		claimed, ok := app.claimAIPlaylistSession(token, request, nil)
		if !ok || !app.beginAIPlaylistRun(session.chatID) {
			failed, _ := app.setAIPlaylistSessionProcessing(token, false)
			failed.awaitingInput = true
			failed.notice = "⏳ 另一项歌单维护正在运行，请稍后重试。"
			app.updateAIPlaylistSession(failed)
			app.presentAIPlaylistSession(failed)
			return
		}
		if !app.editAIPlaylistSessionMessage(claimed, "🤖 正在检索曲库并编排候选…", aiPlaylistSessionMarkup(claimed)) {
			app.finishAIPlaylistRun(claimed.chatID)
			failed, _ := app.setAIPlaylistSessionProcessing(token, false)
			app.notifyAIPlaylistEditFailed(failed, "歌单预览没有开始，请重新发送 /ai_playlist。")
			return
		}
		go app.generateAIPlaylistPreview(token)
		return
	}
	loaded, note, err := fillAIPlaylistMenu(ctx, session, service)
	if err != nil {
		app.failAIPlaylistMenu(token, note, err)
		return
	}
	loaded.processing = false
	loaded.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.updateAIPlaylistSession(loaded)
	app.presentAIPlaylistSession(loaded)
}

func fillAIPlaylistMenu(ctx context.Context, session pendingAIPlaylistSession, service *aiPlaylistService) (pendingAIPlaylistSession, string, error) {
	session.target = aiPlaylist{}
	session.operation = ""
	session.advanced = false
	session.themeMenu = false
	session.themePage = 0
	session.moreOrder = false
	session.previewMore = false
	session.managing = false
	session.savedPreviews = nil
	session.completionText = ""
	session.requestedCount = 0
	session.creating = false
	session.awaitingName = false
	session.newPlaylistName = ""
	session.createIntentID = ""
	session.request = ""
	session.excludedIDs = nil
	session.draft = nil
	session.awaitingInput = false
	session.awaitingSeed = false
	session.confirmingDelete = false
	session.pendingWrite = false
	session.review = nil
	session.playlists = nil
	session.resumePlaylists = nil
	session.targetPage = 0
	session.themeMenu = false
	session.themePage = 0
	session.resumePlans = make(map[string]aiPlaylistResumePlan)
	session.createIntents = nil
	playlists, err := service.managementPlaylists(ctx)
	if err != nil {
		return session, "❌ 读取歌单失败，请检查 Navidrome 连接。", err
	}
	intents, err := service.resumeStore.ListIntents(ctx)
	if err != nil {
		return session, "❌ 读取未完成的新建歌单状态失败，请稍后重试。", err
	}
	intentPlaylists := make(map[string]struct{}, len(intents))
	for _, intent := range intents {
		if intent.PlaylistID != "" {
			intentPlaylists[intent.PlaylistID] = struct{}{}
			continue
		}
		for _, playlist := range playlists {
			if playlist.Name == intent.Name && playlist.Description == intent.Marker {
				intentPlaylists[playlist.ID] = struct{}{}
			}
		}
	}
	session.totalPlaylists = len(playlists)
	for _, playlist := range playlists {
		if _, pendingCreate := intentPlaylists[playlist.ID]; pendingCreate {
			continue
		}
		resume, err := service.resumeStore.Load(ctx, playlist.ID)
		if err != nil {
			return session, "❌ 读取歌单续写状态失败，请稍后重试。", err
		}
		if resume != nil {
			session.resumePlaylists = append(session.resumePlaylists, playlist)
			session.resumePlans[playlist.ID] = *resume
			continue
		}
		session.playlists = append(session.playlists, playlist)
	}
	session.createIntents = intents
	return session, "", nil
}

func (app *BotApp) failAIPlaylistMenu(token, note string, cause error) {
	if cause != nil {
		logger.Warn("[Telegram] 准备 AI 歌单会话失败", zap.Error(cause))
	}
	session, ok := app.takeAIPlaylistSession(token)
	if !ok {
		return
	}
	if app.editAIPlaylistSessionMessage(session, note, &tb.ReplyMarkup{}) {
		return
	}
	app.notifyAIPlaylistEditFailed(session, "读取歌单没有完成。请重新发送 /ai_playlist。")
}

func (app *BotApp) HandleAIPlaylistCallback(c tb.Context) error {
	args := c.Args()
	if len(args) < 2 {
		return c.Respond(&tb.CallbackResponse{Text: "AI 歌单操作无效或已过期", ShowAlert: true})
	}
	action, token := args[0], args[1]
	session, ok := app.getAIPlaylistSession(token)
	if !ok {
		return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期，请重新发送 /ai_playlist", ShowAlert: true})
	}
	if c.Sender() == nil || c.Sender().ID != session.userID {
		return c.Respond(&tb.CallbackResponse{Text: "只有发起会话的人可以操作", ShowAlert: true})
	}
	if !aiPlaylistCallbackMatches(c.Callback(), session) {
		return c.Respond(&tb.CallbackResponse{Text: "按钮与 AI 歌单消息不匹配，请使用原消息中的按钮", ShowAlert: true})
	}
	if session.processing {
		return c.Respond(&tb.CallbackResponse{Text: "正在处理，请稍候。"})
	}
	if session.completionText != "" && action != "operations" && action != "change" && action != "undo_order" && action != "cancel" {
		return c.Respond(&tb.CallbackResponse{Text: "这次操作已完成，请选择继续管理或返回歌单列表。"})
	}
	if strings.HasPrefix(action, "r_") || session.review != nil {
		return app.handlePlaylistReviewCallback(c, session, args)
	}
	if session.confirmingDelete && action != "delete" && action != "delete_yes" && action != "delete_no" && action != "cancel" {
		return c.Respond(&tb.CallbackResponse{Text: "先确认删除，或点返回。"})
	}

	switch action {
	case "save":
		if len(args) != 2 || session.operation != playlistSuggest || session.draft == nil {
			return c.Respond(&tb.CallbackResponse{Text: "当前没有可保存的候选"})
		}
		updated, ok := app.beginAIPlaylistNameInput(token)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "预览已过期"})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "请发送歌单名称"})
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))
	case "details":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "曲目详情操作无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistPreviewView(token, true, session.previewPage)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "预览已过期，请重新生成", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "已打开曲目"}); err != nil {
			return err
		}
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "preview_more", "preview_back":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "预览操作无效", ShowAlert: true})
		}
		if action == "preview_back" {
			session.previewMore = false
			app.updateAIPlaylistSession(session)
			return app.showAIPlaylistSession(c, session, "已返回预览")
		}
		updated, ok := app.setAIPlaylistPreviewMore(token, action == "preview_more")
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "预览已过期，请重新生成", ShowAlert: true})
		}
		return app.showAIPlaylistSession(c, updated, "已更新预览操作")

	case "target_page":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "歌单页码无效", ShowAlert: true})
		}
		page, err := strconv.Atoi(args[2])
		if err != nil || page < 0 {
			return c.Respond(&tb.CallbackResponse{Text: "歌单页码无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistTargetPage(token, page)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "歌单列表已更新，请重新发送 /ai_playlist", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "已翻页"}); err != nil {
			return err
		}
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "preview_page", "detail_page":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "曲目页码无效", ShowAlert: true})
		}
		page, err := strconv.Atoi(args[2])
		if err != nil || page < 0 {
			return c.Respond(&tb.CallbackResponse{Text: "曲目页码无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistPreviewView(token, action == "detail_page" || session.previewDetails, page)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "曲目详情已过期或页码无效", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "已翻页"}); err != nil {
			return err
		}
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "summary":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "返回预览操作无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistPreviewView(token, false, session.previewPage)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "预览已过期，请重新生成", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "已返回预览"}); err != nil {
			return err
		}
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "new":
		if len(args) != 2 || session.target.ID != "" || session.creating {
			return c.Respond(&tb.CallbackResponse{Text: "当前不能开始新建歌单", ShowAlert: true})
		}
		updated, ok := app.beginAIPlaylistNameInput(token)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期", ShowAlert: true})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "请发送新歌单名称"})
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "select":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "歌单选择无效", ShowAlert: true})
		}
		index, err := strconv.Atoi(args[2])
		if err != nil || index < 0 || index >= len(session.playlists) || !aiPlaylistTargetVisible(session, index, "select") {
			return c.Respond(&tb.CallbackResponse{Text: "歌单选择无效", ShowAlert: true})
		}
		updated, ok := app.selectAIPlaylistTarget(token, session.playlists[index])
		if !ok {
			current, exists := app.getAIPlaylistSession(token)
			if exists && current.target.ID != "" && !current.processing {
				return app.showAIPlaylistSession(c, current, "继续这张歌单")
			}
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期，请重新发送 /ai_playlist", ShowAlert: true})
		}
		if err := c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated)); err != nil {
			if telegramMessageUnchanged(err) {
				return c.Respond(&tb.CallbackResponse{Text: "已选中这张歌单"})
			}
			_, _ = app.resetAIPlaylistTarget(token)
			return c.Respond(&tb.CallbackResponse{Text: "没能打开这张歌单，请再点一次", ShowAlert: true})
		}
		return c.Respond(&tb.CallbackResponse{Text: "已选中，请选择歌单操作"})

	case "operation":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "歌单操作无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistOperation(token, playlistOperation(args[2]))
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "请使用当前歌单菜单选择操作。"})
		}
		if err := c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated)); err != nil && !telegramMessageUnchanged(err) {
			app.updateAIPlaylistSession(session)
			return c.Respond(&tb.CallbackResponse{Text: "没能打开这项操作，请再点一次", ShowAlert: true})
		}
		return c.Respond(&tb.CallbackResponse{Text: "请发送要求，或使用卡片上的按钮"})

	case "operations":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "歌单操作无效", ShowAlert: true})
		}
		updated, ok := app.returnAIPlaylistOperations(token)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "当前不能返回歌单菜单。"})
		}
		return app.showAIPlaylistSession(c, updated, "已返回歌单菜单")

	case "more":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "歌单操作无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistAdvancedOperations(token, true)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "请使用当前歌单菜单选择操作。"})
		}
		return app.showAIPlaylistSession(c, updated, "已打开更多操作")

	case "operation_menu":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "歌单操作无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistAdvancedOperations(token, false)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "当前不能返回歌单菜单。"})
		}
		return app.showAIPlaylistSession(c, updated, "已返回常用操作")

	case "theme_menu":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "主题菜单无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistThemeMenu(token, true, 0)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "当前不能打开主题模板。"})
		}
		return app.showAIPlaylistSession(c, updated, "选择主题模板")

	case "theme_page":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "主题页码无效", ShowAlert: true})
		}
		page, err := strconv.Atoi(args[2])
		if err != nil || page < 0 {
			return c.Respond(&tb.CallbackResponse{Text: "主题页码无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistThemeMenu(token, true, page)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "主题页码无效", ShowAlert: true})
		}
		return app.showAIPlaylistSession(c, updated, "已切换主题")

	case "theme_back":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "主题菜单无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistThemeMenu(token, false, 0)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "当前不能返回主题菜单。"})
		}
		return app.showAIPlaylistSession(c, updated, "已返回主题菜单")

	case "order_more", "order_back":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "排序菜单无效", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistOrderMenu(token, action == "order_more")
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "当前不能切换排序菜单。"})
		}
		return app.showAIPlaylistSession(c, updated, "已更新排序选项")

	case "order":
		if len(args) != 3 || !session.managing || session.operation != playlistReorder || session.draft != nil || !session.awaitingInput {
			return c.Respond(&tb.CallbackResponse{Text: "请先打开调整顺序。"})
		}
		for _, preset := range aiPlaylistOrderPresets {
			if preset.ID == args[2] {
				return app.beginAIPlaylistGeneration(c, session, preset.Text, nil)
			}
		}
		return c.Respond(&tb.CallbackResponse{Text: "排序方式无效。"})

	case "base":
		if len(args) != 2 || session.target.ID == "" || playlistTheme(session.target) == "" || (session.managing && session.operation != playlistAppend && session.operation != playlistReplace) {
			return c.Respond(&tb.CallbackResponse{Text: "请先选一个有备注的 AI 歌单，或直接发送生成要求。", ShowAlert: true})
		}
		return app.beginAIPlaylistGeneration(c, session, session.request, nil)

	case "preset":
		if len(args) != 3 || !aiPlaylistAcceptsTheme(session) || (session.target.ID == "" && (!session.creating || session.newPlaylistName == "" || session.awaitingName)) {
			return c.Respond(&tb.CallbackResponse{Text: "请先选择歌单或填写新歌单名称", ShowAlert: true})
		}
		preset, ok := findAIPlaylistPreset(args[2])
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "快捷主题无效", ShowAlert: true})
		}
		app.setAIPlaylistThemeMenu(token, false, 0)
		request := mergeAIPlaylistRequest(session.request, preset.Text)
		return app.beginAIPlaylistGeneration(c, session, request, nil)

	case "seed":
		if len(args) != 2 || !aiPlaylistAcceptsTheme(session) || session.draft != nil || session.pendingWrite || (session.target.ID == "" && (!session.creating || session.newPlaylistName == "" || session.awaitingName)) {
			return c.Respond(&tb.CallbackResponse{Text: "请先选择歌单或填写新歌单名称", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistAwaitingSeed(token)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期", ShowAlert: true})
		}
		updated.themeMenu = false
		app.updateAIPlaylistSession(updated)
		if !app.beginAIPlaylistSeedLoading(c, updated) {
			return nil
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "正在搜索歌曲…"})
		go func() {
			choices, more, err := app.searchAIPlaylistSeeds("")
			notice := ""
			if err != nil {
				choices, more = nil, false
				notice = accompanimentLibraryError
			} else if len(choices) == 0 {
				notice = "曲库暂时没有可作为种子的歌曲。"
			}
			updated, ok := app.setAIPlaylistSeedChoices(token, "", notice, choices, more)
			if !ok {
				return
			}
			app.presentAIPlaylistSession(updated)
		}()
		return nil

	case "seed_pick", "seed_text":
		return app.chooseAIPlaylistSeed(c, session, args)

	case "seed_page":
		if len(args) != 3 || !session.awaitingSeed || len(session.seedChoices) == 0 {
			return c.Respond(&tb.CallbackResponse{Text: "搜索版本已更新，请重新选择。"})
		}
		page, err := strconv.Atoi(args[2])
		pageCount := max(1, (len(session.seedChoices)+aiPlaylistSeedPageSize-1)/aiPlaylistSeedPageSize)
		if err != nil || page < 0 || page >= pageCount {
			return c.Respond(&tb.CallbackResponse{Text: "搜索页码无效。"})
		}
		updated, ok := app.setAIPlaylistSeedPage(token, page)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "搜索版本已更新，请重新选择。"})
		}
		return app.showAIPlaylistSession(c, updated, "已翻页")

	case "seed_refresh":
		if len(args) != 2 || !session.awaitingSeed || !session.awaitingInput {
			return c.Respond(&tb.CallbackResponse{Text: "当前没有可刷新的歌曲候选。", ShowAlert: true})
		}
		return app.refreshAIPlaylistSeedChoices(c, session)

	case "themes":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单操作无效", ShowAlert: true})
		}
		updated, ok := app.clearAIPlaylistAwaitingSeed(token)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "已经在主题里"})
		}
		updated.themeMenu = false
		updated.themePage = 0
		app.updateAIPlaylistSession(updated)
		_ = c.Respond(&tb.CallbackResponse{Text: "已返回主题"})
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "delete":
		if !aiPlaylistCanDelete(session) {
			return c.Respond(&tb.CallbackResponse{Text: "当前不能删除这张歌单", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistConfirmingDelete(token, true)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期", ShowAlert: true})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "请确认删除"})
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "delete_no":
		if len(args) != 2 || !session.confirmingDelete {
			return c.Respond(&tb.CallbackResponse{Text: "当前没有待确认的删除", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistConfirmingDelete(token, false)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期", ShowAlert: true})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "已取消删除"})
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "delete_yes":
		if len(args) != 2 || !aiPlaylistCanDelete(session) || !session.confirmingDelete {
			return c.Respond(&tb.CallbackResponse{Text: "请先点删除歌单，再确认", ShowAlert: true})
		}
		claimed, ok := app.claimAIPlaylistDelete(token)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期或正在处理", ShowAlert: true})
		}
		if !app.beginAIPlaylistRun(claimed.chatID) {
			_, _ = app.setAIPlaylistSessionProcessing(claimed.token, false)
			return c.Respond(&tb.CallbackResponse{Text: "另一项歌单维护正在运行，请稍后重试。"})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "正在删除…"})
		if err := c.Edit("正在删除「"+aiPlaylistVisibleName(claimed.target.Name)+"」…", &tb.ReplyMarkup{}); err != nil {
			app.finishAIPlaylistRun(claimed.chatID)
			_, _ = app.setAIPlaylistSessionProcessing(claimed.token, false)
			return err
		}
		go app.deleteSelectedAIPlaylist(claimed.token)
		return nil

	case "refine":
		if session.draft == nil {
			return c.Respond(&tb.CallbackResponse{Text: "请先生成预览，再补充调整要求", ShowAlert: true})
		}
		updated, ok := app.setAIPlaylistAwaitingInput(token, true, "请发送调整要求。")
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期", ShowAlert: true})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "请直接发送补充要求"})
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "change":
		updated, ok := app.resetAIPlaylistTarget(token)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "当前不能更换目标歌单", ShowAlert: true})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "请重新选择歌单"})
		return c.Edit(formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))

	case "reroll":
		if session.operation == playlistReorder {
			return c.Respond(&tb.CallbackResponse{Text: "排序请使用调整要求"})
		}
		if session.draft == nil {
			return c.Respond(&tb.CallbackResponse{Text: "当前没有可更换的预览", ShowAlert: true})
		}
		excluded := append([]string(nil), session.excludedIDs...)
		for _, item := range session.draft.Plan.Playlist {
			excluded = append(excluded, item.ID)
		}
		return app.beginAIPlaylistGeneration(c, session, session.request, excluded)

	case "confirm":
		if (session.target.ID == "" && !session.creating && !session.pendingWrite) || (session.draft == nil && !session.pendingWrite) {
			return c.Respond(&tb.CallbackResponse{Text: "请先生成歌单预览", ShowAlert: true})
		}
		return app.beginAIPlaylistCommit(c, session)

	case "undo_order":
		if len(args) != 2 || session.completionText == "" || session.orderUndo == nil {
			return c.Respond(&tb.CallbackResponse{Text: "当前没有可撤销的排序", ShowAlert: true})
		}
		claimed, ok := app.claimAIPlaylistRowUndo(token)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期或正在处理", ShowAlert: true})
		}
		if !app.beginAIPlaylistRun(claimed.chatID) {
			app.releaseAIPlaylistRowUndo(claimed.token, "另一项歌单维护正在运行，请稍后重试。")
			return c.Respond(&tb.CallbackResponse{Text: "另一项歌单维护正在运行，请稍后重试。"})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "正在恢复排序前的曲目顺序…"})
		if err := c.Edit("⏳ 正在撤销本次排序，恢复原来的曲目顺序…", &tb.ReplyMarkup{}); err != nil {
			app.finishAIPlaylistRun(claimed.chatID)
			app.releaseAIPlaylistRowUndo(claimed.token, "")
			return err
		}
		go app.undoAIPlaylistOrder(claimed.token)
		return nil

	case "resume":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "续写操作无效", ShowAlert: true})
		}
		index, err := strconv.Atoi(args[2])
		if err != nil || index < 0 || index >= len(session.resumePlaylists) || !aiPlaylistTargetVisible(session, index, "resume") {
			return c.Respond(&tb.CallbackResponse{Text: "续写计划无效", ShowAlert: true})
		}
		updated, ok := app.selectAIPlaylistResume(token, session.resumePlaylists[index].ID)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "续写计划已过期，请重新发送 /ai_playlist", ShowAlert: true})
		}
		return app.beginAIPlaylistCommit(c, updated)

	case "resume_create":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "新建歌单续写操作无效", ShowAlert: true})
		}
		index, err := strconv.Atoi(args[2])
		if err != nil || index < 0 || index >= len(session.createIntents) || !aiPlaylistTargetVisible(session, index, "resume_create") {
			return c.Respond(&tb.CallbackResponse{Text: "新建歌单续写计划无效", ShowAlert: true})
		}
		updated, ok := app.selectAIPlaylistCreateIntent(token, session.createIntents[index])
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "新建歌单续写计划已过期，请重新发送 /ai_playlist", ShowAlert: true})
		}
		return app.beginAIPlaylistCommit(c, updated)

	case "cancel":
		if !app.cancelAIPlaylistSession(token) {
			return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期或正在处理", ShowAlert: true})
		}
		if session.completionText != "" {
			_ = c.Respond(&tb.CallbackResponse{Text: "已结束管理"})
			return c.Edit(session.completionText+"\n\n已结束管理，已完成的修改保留。", &tb.ReplyMarkup{})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "已取消"})
		return c.Edit(aiPlaylistCancelText(session), &tb.ReplyMarkup{})

	default:
		return c.Respond(&tb.CallbackResponse{Text: "未知 AI 歌单操作", ShowAlert: true})
	}
}

func (app *BotApp) beginAIPlaylistGeneration(c tb.Context, session pendingAIPlaylistSession, request string, excluded []string) error {
	if session.pendingWrite {
		return c.Respond(&tb.CallbackResponse{Text: "请先完成或取消上次的续写计划", ShowAlert: true})
	}
	if len([]rune(request)) > aiPlaylistRequestMaxRunes {
		return c.Respond(&tb.CallbackResponse{Text: "生成要求最多 500 个字符", ShowAlert: true})
	}
	claimed, ok := app.claimAIPlaylistSession(session.token, request, excluded)
	if !ok {
		return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期或正在处理", ShowAlert: true})
	}
	if !app.beginAIPlaylistRun(claimed.chatID) {
		app.setAIPlaylistSessionProcessing(claimed.token, false)
		return c.Respond(&tb.CallbackResponse{Text: "另一项歌单维护正在运行，请稍后重试。"})
	}
	_ = c.Respond(&tb.CallbackResponse{Text: "正在生成预览…"})
	if err := c.Edit("🤖 正在检索曲库并编排候选…", &tb.ReplyMarkup{}); err != nil {
		app.finishAIPlaylistRun(claimed.chatID)
		app.setAIPlaylistSessionProcessing(claimed.token, false)
		return err
	}
	go app.generateAIPlaylistPreview(claimed.token)
	return nil
}

func (app *BotApp) generateAIPlaylistPreview(token string) {
	session, ok := app.getAIPlaylistSession(token)
	if !ok {
		return
	}
	running := true
	defer func() {
		if running {
			app.finishAIPlaylistRun(session.chatID)
		}
	}()
	service, err := app.openAIPlaylistService()
	if err != nil {
		app.failAIPlaylistPreview(token, err)
		return
	}
	defer func() {
		if err := service.close(); err != nil {
			logger.Warn("AI playlist resume store close failed", zap.Error(err))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), aiPlaylistRunTimeout)
	defer cancel()
	target := session.target
	if session.creating {
		target = aiPlaylist{Name: session.newPlaylistName}
	}
	var draft aiPlaylistDraft
	if session.operation != "" {
		draft, err = service.previewManagedPlaylist(ctx, session)
	} else {
		draft, err = service.previewAIPlaylist(ctx, target, session.request, session.excludedIDs)
	}
	if err != nil {
		app.failAIPlaylistPreview(token, err)
		return
	}
	app.finishAIPlaylistRun(session.chatID)
	running = false
	session.draft = &draft
	session.awaitingInput = false
	session.awaitingSeed = false
	session.processing = false
	session.notice = ""
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.updateAIPlaylistSession(session)
	app.presentAIPlaylistSession(session)
}

func (app *BotApp) failAIPlaylistPreview(token string, cause error) {
	logger.Warn("[Telegram] AI 歌单预览生成失败", zap.Error(cause))
	session, ok := app.setAIPlaylistSessionProcessing(token, false)
	if !ok {
		return
	}
	session.notice = "❌ " + aiPlaylistDisplayValue(cause.Error(), 160)
	if session.draft == nil {
		session.awaitingInput = true
		if _, seeded := splitPlaylistSeed(session.request); seeded {
			session.awaitingSeed = true
		}
	}
	app.updateAIPlaylistSession(session)
	app.presentAIPlaylistSession(session)
}

func (app *BotApp) deleteSelectedAIPlaylist(token string) {
	session, ok := app.getAIPlaylistSession(token)
	if !ok {
		return
	}
	defer app.finishAIPlaylistRun(session.chatID)
	service, err := app.openAIPlaylistService()
	if err != nil {
		app.failAIPlaylistDelete(token, err)
		return
	}
	defer func() {
		if err := service.close(); err != nil && logger != nil {
			logger.Warn("AI playlist resume store close failed", zap.Error(err))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), playlistAssignmentTimeout)
	defer cancel()
	if err := service.organizer.deleteAIPlaylist(ctx, session.target); err != nil {
		app.failAIPlaylistDelete(token, err)
		return
	}
	if err := forgetDeletedAIPlaylistState(ctx, service.resumeStore, session.target.ID); err != nil && logger != nil {
		logger.Warn("[Telegram] 删除 AI 歌单后清理续写记录失败", zap.Error(err))
	}
	deletedID, deletedName := session.target.ID, session.target.Name
	loaded, note, err := fillAIPlaylistMenu(ctx, session, service)
	if err != nil {
		app.finishDeletedAIPlaylistWithoutMenu(token, deletedName, note, err)
		return
	}
	loaded = omitDeletedAIPlaylist(loaded, deletedID)
	loaded.processing = false
	loaded.notice = "已删除「" + aiPlaylistVisibleName(deletedName) + "」。歌还在曲库里。"
	loaded.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.updateAIPlaylistSession(loaded)
	app.presentAIPlaylistSession(loaded)
}

func (app *BotApp) failAIPlaylistDelete(token string, cause error) {
	if cause != nil && logger != nil {
		logger.Warn("[Telegram] 删除 AI 歌单失败", zap.Error(cause))
	}
	session, ok := app.setAIPlaylistSessionProcessing(token, false)
	if !ok {
		return
	}
	session.confirmingDelete = true
	session.awaitingInput = false
	session.awaitingSeed = false
	session.notice = "❌ " + aiPlaylistDisplayValue(cause.Error(), 160)
	app.updateAIPlaylistSession(session)
	app.presentAIPlaylistSession(session)
}

func (app *BotApp) finishDeletedAIPlaylistWithoutMenu(token, name, note string, cause error) {
	if cause != nil && logger != nil {
		logger.Warn("[Telegram] AI 歌单已删除，但列表没能刷新", zap.Error(cause))
	}
	session, ok := app.takeAIPlaylistSession(token)
	if !ok {
		return
	}
	text := "已删除「" + aiPlaylistVisibleName(name) + "」。列表没能刷新，请重新发送 /ai_playlist。"
	if strings.TrimSpace(note) != "" {
		text += "\n" + note
	}
	if app.editAIPlaylistSessionMessage(session, text, &tb.ReplyMarkup{}) {
		return
	}
	app.notifyAIPlaylistEditFailed(session, text)
}

func (app *BotApp) claimAIPlaylistRowUndo(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite || session.orderUndo == nil || session.completionText == "" {
		return pendingAIPlaylistSession{}, false
	}
	session.processing = true
	session.awaitingInput = false
	session.notice = ""
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) releaseAIPlaylistRowUndo(token, notice string) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	session, ok := app.aiPlaylistSessions[token]
	if !ok {
		return
	}
	session.processing = false
	if notice != "" {
		session.completionText += "\n\n" + notice
	}
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
}

// undoAIPlaylistOrder restores the track order recorded when the last reorder
// completed. It verifies the live playlist still matches the written order, so
// edits made after the sort are never silently discarded.
func (app *BotApp) undoAIPlaylistOrder(token string) {
	session, ok := app.getAIPlaylistSession(token)
	if !ok {
		return
	}
	defer app.finishAIPlaylistRun(session.chatID)
	undo := session.orderUndo
	if undo == nil {
		app.failAIPlaylistRowUndo(token, errors.New("没有可撤销的排序"), false)
		return
	}
	service, err := app.openAIPlaylistService()
	if err != nil {
		app.failAIPlaylistRowUndo(token, err, false)
		return
	}
	defer func() {
		if err := service.close(); err != nil && logger != nil {
			logger.Warn("AI playlist resume store close failed", zap.Error(err))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), aiPlaylistRunTimeout)
	defer cancel()
	result, planCreated, err := service.undoPlaylistOrder(ctx, *undo)
	if err != nil {
		app.failAIPlaylistRowUndo(token, err, planCreated)
		return
	}
	if service.catalog != nil {
		if targets, errSync := service.managementPlaylists(ctx); errSync == nil {
			session.playlists = targets
			if target, exists := findAIPlaylist(targets, session.target.ID); exists {
				session.target = target
			}
		}
	}
	session.orderUndo = nil
	session.notice = ""
	text := fmt.Sprintf("✅ 已撤销本次排序\n──────────────────\n🎵 歌单：%s\n结果：已恢复排序前的曲目顺序\n曲目：%d 首", aiPlaylistDisplayValue(result.Name, 80), result.Count)
	finished, ok := app.completeAIPlaylistMenu(session, result, text)
	if !ok {
		return
	}
	app.presentAIPlaylistSession(finished)
}

func (app *BotApp) failAIPlaylistRowUndo(token string, cause error, planCreated bool) {
	if cause != nil && logger != nil {
		logger.Warn("[Telegram] 撤销 AI 歌单排序失败", zap.Error(cause))
	}
	app.aiPlaylistSessionMu.Lock()
	session, ok := app.aiPlaylistSessions[token]
	if !ok {
		app.aiPlaylistSessionMu.Unlock()
		return
	}
	session.processing = false
	session.notice = ""
	if planCreated {
		session.orderUndo = nil
		session.pendingWrite = true
		session.completionText = ""
		session.notice = "❌ 撤销没有完成：" + aiPlaylistDisplayValue(cause.Error(), 160) + "\n发送 /ai_playlist 可继续完成恢复。"
	} else {
		session.completionText += "\n\n❌ 撤销失败：" + aiPlaylistDisplayValue(cause.Error(), 160)
	}
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	updated := cloneAIPlaylistSession(session)
	app.aiPlaylistSessionMu.Unlock()
	app.presentAIPlaylistSession(updated)
}

func forgetDeletedAIPlaylistState(ctx context.Context, store aiPlaylistResumeStore, playlistID string) error {
	if store == nil {
		return errors.New("AI playlist resume store is not initialized")
	}
	if err := store.Delete(ctx, playlistID); err != nil {
		return err
	}
	intents, err := store.ListIntents(ctx)
	if err != nil {
		return err
	}
	for _, intent := range intents {
		if intent.PlaylistID != playlistID {
			continue
		}
		if err := store.DeleteIntent(ctx, intent.OperationID); err != nil {
			return err
		}
	}
	return nil
}

func omitDeletedAIPlaylist(session pendingAIPlaylistSession, playlistID string) pendingAIPlaylistSession {
	session.playlists = omitAIPlaylistID(session.playlists, playlistID)
	session.resumePlaylists = omitAIPlaylistID(session.resumePlaylists, playlistID)
	if session.resumePlans != nil {
		delete(session.resumePlans, playlistID)
	}
	keptIntents := make([]aiPlaylistCreateIntent, 0, len(session.createIntents))
	for _, intent := range session.createIntents {
		if intent.PlaylistID == playlistID {
			continue
		}
		keptIntents = append(keptIntents, intent)
	}
	session.createIntents = keptIntents
	if session.totalPlaylists > 0 {
		session.totalPlaylists--
	}
	return session
}

func omitAIPlaylistID(playlists []aiPlaylist, playlistID string) []aiPlaylist {
	kept := make([]aiPlaylist, 0, len(playlists))
	for _, playlist := range playlists {
		if playlist.ID == playlistID {
			continue
		}
		kept = append(kept, playlist)
	}
	return kept
}

func aiPlaylistCanDelete(session pendingAIPlaylistSession) bool {
	if session.creating || session.target.ID == "" || !strings.HasPrefix(session.target.Name, "[AI]") {
		return false
	}
	return session.draft == nil || session.pendingWrite
}

func (app *BotApp) beginAIPlaylistCommit(c tb.Context, session pendingAIPlaylistSession) error {
	claimed, ok := app.claimAIPlaylistSession(session.token, session.request, session.excludedIDs)
	if !ok {
		return c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期或正在处理", ShowAlert: true})
	}
	if !app.beginAIPlaylistRun(claimed.chatID) {
		app.setAIPlaylistSessionProcessing(claimed.token, false)
		return c.Respond(&tb.CallbackResponse{Text: "另一项歌单维护正在运行，请稍后重试。"})
	}
	_ = c.Respond(&tb.CallbackResponse{Text: "正在保存歌单…"})
	if err := c.Edit("⏳ 正在保存歌单…", &tb.ReplyMarkup{}); err != nil {
		app.finishAIPlaylistRun(claimed.chatID)
		app.setAIPlaylistSessionProcessing(claimed.token, false)
		return err
	}
	go app.commitAIPlaylistDraft(claimed.token)
	return nil
}

func (app *BotApp) commitAIPlaylistDraft(token string) {
	session, ok := app.getAIPlaylistSession(token)
	if !ok {
		return
	}
	running := true
	defer func() {
		if running {
			app.finishAIPlaylistRun(session.chatID)
		}
	}()
	service, err := app.openAIPlaylistService()
	if err != nil {
		app.failAIPlaylistCommit(token, err)
		return
	}
	defer func() {
		if err := service.close(); err != nil {
			logger.Warn("AI playlist resume store close failed", zap.Error(err))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), aiPlaylistRunTimeout)
	defer cancel()
	var result aiPlaylistResult
	if (session.operation == playlistAppend || session.operation == playlistReorder || session.operation == playlistReplace) && !session.creating {
		result, err = app.commitManagedPlaylist(ctx, token, session, service)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, err, service.resumeStore)
			return
		}
	} else if session.creating {
		operationID := session.createIntentID
		if operationID == "" {
			operationID = session.token
		}
		intent, err := service.resumeStore.LoadIntent(ctx, operationID)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, fmt.Errorf("读取新建歌单续写状态失败: %w", err), service.resumeStore)
			return
		}
		if intent == nil {
			if session.draft == nil || session.newPlaylistName == "" {
				app.failAIPlaylistCommitWithStore(token, errors.New("没有找到已确认的新建歌单预览，请重新生成"), service.resumeStore)
				return
			}
			intent = &aiPlaylistCreateIntent{
				OperationID:  operationID,
				Name:         session.newPlaylistName,
				Description:  session.draft.Description,
				Marker:       "gymdl-ai-playlist-create:" + operationID,
				SongIDs:      aiPlaylistDraftIDs(*session.draft),
				Intro:        session.draft.Plan.Intro,
				UsedFallback: session.draft.UsedFallback,
			}
		}
		playlist, plan, err := service.finishAIPlaylistCreation(ctx, *intent, session.operation != "")
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, err, service.resumeStore)
			return
		}
		current, exists := findAIPlaylist([]aiPlaylist{playlist}, playlist.ID)
		if !exists {
			app.failAIPlaylistCommitWithStore(token, errors.New("创建歌单身份校验失败"), service.resumeStore)
			return
		}
		session.target = current
		if plan.Operation != "" {
			session.operation = plan.Operation
		}
		session.creating = false
		session.awaitingName = false
		if !session.managing {
			session.createIntentID = ""
		}
		session.pendingWrite = true
		if session.resumePlans == nil {
			session.resumePlans = make(map[string]aiPlaylistResumePlan)
		}
		session.resumePlans[current.ID] = plan
		app.updateAIPlaylistSession(session)
		result, err = service.processAIPlaylist(ctx, current, &plan, false)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, err, service.resumeStore)
			return
		}
		result.Created = true
	} else if session.pendingWrite {
		live, err := service.organizer.aiPlaylists(ctx)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, fmt.Errorf("复核续写歌单失败: %w", err), service.resumeStore)
			return
		}
		current, exists := findAIPlaylist(live, session.target.ID)
		if !exists {
			app.failAIPlaylistCommitWithStore(token, errors.New("续写歌单已不存在或名称不再以 [AI] 开头，请恢复歌单后重试"), service.resumeStore)
			return
		}
		resume, err := service.resumeStore.Load(ctx, session.target.ID)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, err, service.resumeStore)
			return
		}
		if resume == nil {
			app.failAIPlaylistCommitWithStore(token, errors.New("没有找到可续写的计划，请重新生成预览"), service.resumeStore)
			return
		}
		if strings.TrimSpace(resume.Description) != strings.TrimSpace(current.Description) {
			app.failAIPlaylistCommitWithStore(token, errors.New("歌单备注已变化，未执行旧计划；请恢复原备注后重试，或联系管理员清理续写计划"), service.resumeStore)
			return
		}
		if resume.Replace {
			result, err = service.replaceAIPlaylist(ctx, current, *resume)
		} else {
			result, err = service.processAIPlaylist(ctx, current, resume, false)
		}
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, err, service.resumeStore)
			return
		}
	} else {
		live, err := service.organizer.aiPlaylists(ctx)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, fmt.Errorf("复核 Navidrome 歌单失败: %w", err), service.resumeStore)
			return
		}
		current, exists := findAIPlaylist(live, session.target.ID)
		if !exists {
			app.failAIPlaylistCommitWithStore(token, errors.New("目标歌单已不存在，请重新发送 /ai_playlist"), service.resumeStore)
			return
		}
		if current.Description != session.target.Description {
			app.failAIPlaylistCommitWithStore(token, errors.New("目标歌单备注在预览后发生变化，请重新生成预览"), service.resumeStore)
			return
		}
		if session.draft == nil || len(session.draft.Plan.Playlist) == 0 {
			app.failAIPlaylistCommitWithStore(token, errors.New("预览里没有可写入的歌曲，请重新生成"), service.resumeStore)
			return
		}
		trackSnapshot, err := service.readAIPlaylistTracks(ctx, current)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, fmt.Errorf("复核目标歌单曲目失败: %w", err), service.resumeStore)
			return
		}
		if !samePlaylistTrackOrder(trackSnapshot.IDs, session.draft.ExistingSongIDs) {
			app.failAIPlaylistCommitWithStore(token, errors.New("歌单曲目在预览后发生变化，本次未替换；请重新生成预览"), service.resumeStore)
			return
		}
		ids := aiPlaylistDraftIDs(*session.draft)
		missing, err := service.organizer.missingSongIDs(ctx, ids)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, fmt.Errorf("复核候选歌曲失败: %w", err), service.resumeStore)
			return
		}
		if len(missing) > 0 {
			app.failAIPlaylistCommitWithStore(token, errors.New("部分候选歌曲已不在曲库中，请重新生成预览"), service.resumeStore)
			return
		}
		resume := aiPlaylistResumePlan{
			PlaylistID:      current.ID,
			Description:     current.Description,
			SongIDs:         ids,
			Intro:           session.draft.Plan.Intro,
			UsedFallback:    session.draft.UsedFallback,
			Replace:         true,
			OriginalSongIDs: append([]string(nil), session.draft.ExistingSongIDs...),
		}
		if err := service.resumeStore.Create(ctx, resume); err != nil {
			app.failAIPlaylistCommitWithStore(token, fmt.Errorf("保存续写计划失败，未修改歌单: %w", err), service.resumeStore)
			return
		}
		app.markAIPlaylistPendingWrite(token)
		result, err = service.replaceAIPlaylist(ctx, current, resume)
		if err != nil {
			app.failAIPlaylistCommitWithStore(token, err, service.resumeStore)
			return
		}
	}
	if session.managing && service.catalog != nil {
		if targets, errSync := service.managementPlaylists(ctx); errSync == nil {
			session.playlists = targets
			if target, exists := findAIPlaylist(targets, session.target.ID); exists {
				session.target = target
			}
		} else {
			logger.Warn("Playlist saved but catalog refresh failed")
			session.notice = "歌单已保存；整理目标同步暂未完成，可在 /playlist_desc 重试同步。"
		}
	}
	app.finishAIPlaylistRun(session.chatID)
	running = false
	operation := "已补入歌曲"
	if session.operation == playlistReorder {
		operation = "已调整播放顺序，保留全部曲目"
		if session.draft != nil && len(session.draft.ExistingSongIDs) > 0 {
			session.orderUndo = &aiPlaylistOrderUndo{
				PlaylistID:   session.target.ID,
				PlaylistName: session.target.Name,
				PreviousIDs:  append([]string(nil), session.draft.ExistingSongIDs...),
				AppliedIDs:   aiPlaylistDraftIDs(*session.draft),
			}
		}
	}
	if result.Replaced {
		operation = "已替换全部曲目"
	} else if result.Created {
		operation = "已创建并填充"
	}
	text := fmt.Sprintf("✅ 歌单操作完成\n──────────────────\n🎵 歌单：%s\n结果：%s\n%s：%d 首", aiPlaylistDisplayValue(result.Name, 80), operation, playlistResultCountLabel(session.operation), result.Count)
	if result.Preserved > 0 {
		text += fmt.Sprintf("\n保留原有曲目：%d 首", result.Preserved)
	}
	if result.Intro != "" {
		text += "\n\n" + aiPlaylistDisplayValue(result.Intro, 300)
	}
	if result.UsedFallback {
		text += "\n\n⚠️ 本次使用候选排序兜底完成编排。"
	}
	if session.notice != "" {
		text += "\n\n" + session.notice
	}
	if session.managing {
		finished, ok := app.completeAIPlaylistMenu(session, result, text)
		if ok {
			app.presentAIPlaylistSession(finished)
		}
		return
	}
	finished, ok := app.takeAIPlaylistSession(token)
	if !ok {
		return
	}
	if app.editAIPlaylistSessionMessage(finished, text, &tb.ReplyMarkup{}) {
		return
	}
	app.notifyAIPlaylistEditFailed(finished, "✅ 歌单已经写入。这条消息没能展开结果。重新发送 /ai_playlist 可以继续。")
}

func (app *BotApp) failAIPlaylistCommit(token string, cause error) {
	logger.Warn("[Telegram] AI 歌单写入失败", zap.Error(cause))
	session, ok := app.setAIPlaylistSessionProcessing(token, false)
	if !ok {
		return
	}
	session.notice = "❌ " + aiPlaylistDisplayValue(cause.Error(), 160)
	app.updateAIPlaylistSession(session)
	app.presentAIPlaylistSession(session)
}

func (app *BotApp) failAIPlaylistCommitWithStore(token string, cause error, store aiPlaylistResumeStore) {
	session, ok := app.setAIPlaylistSessionProcessing(token, false)
	if !ok {
		return
	}
	checkCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if session.creating && session.target.ID == "" && session.createIntentID != "" {
		intent, err := store.LoadIntent(checkCtx, session.createIntentID)
		if err != nil {
			logger.Warn("[Telegram] 无法确认 AI 歌单创建状态", zap.Error(err))
		} else if intent != nil {
			session.pendingWrite = true
		} else {
			session.createIntentID = ""
			session.pendingWrite = false
			session.creating = false
			session.newPlaylistName = ""
		}
	} else if session.creating && session.target.ID == "" {
		intent, err := store.LoadIntent(checkCtx, session.token)
		if err != nil {
			logger.Warn("[Telegram] 无法确认 AI 歌单创建状态", zap.Error(err))
		} else if intent != nil {
			session.createIntentID = session.token
			session.pendingWrite = true
		}
	}
	if plan, err := store.Load(checkCtx, session.target.ID); err == nil {
		if session.target.ID != "" {
			session.pendingWrite = plan != nil
			session.awaitingInput = plan == nil && session.draft == nil
		}
		if plan != nil {
			if session.resumePlans == nil {
				session.resumePlans = make(map[string]aiPlaylistResumePlan)
			}
			session.resumePlans[session.target.ID] = *plan
		}
	} else if session.target.ID != "" {
		logger.Warn("[Telegram] 无法确认 AI 歌单续写状态", zap.Error(err))
	}
	logger.Warn("[Telegram] AI 歌单写入失败", zap.Error(cause))
	session.notice = "❌ " + aiPlaylistDisplayValue(cause.Error(), 160)
	app.updateAIPlaylistSession(session)
	app.presentAIPlaylistSession(session)
}

func (app *BotApp) handleAIPlaylistText(c tb.Context) (bool, error) {
	if c.Chat() == nil || c.Sender() == nil {
		return false, nil
	}
	request := strings.TrimSpace(c.Text())
	if request == "" || strings.HasPrefix(request, "/") {
		return false, nil
	}
	session, ok := app.getAIPlaylistSessionByChat(c.Chat().ID)
	if !ok || c.Sender().ID != session.userID {
		return false, nil
	}
	// In AI mode, cards hold the conversation only while explicitly asking for
	// text. A menu, confirmation, preview, or background job is button-driven.
	wantsReviewText := session.review != nil && session.review.stage == playlistReviewTheme && session.review.editing
	wantsText := !session.processing && !session.confirmingDelete && !session.pendingWrite &&
		(session.awaitingName || session.awaitingInput || wantsReviewText)
	if !wantsText && app.aiEnabled(c) {
		return false, nil
	}
	if session.processing {
		return true, c.Send("AI 歌单正在处理中，请稍候。")
	}
	if session.review != nil {
		return true, app.handlePlaylistReviewText(c, session, request)
	}
	if session.confirmingDelete {
		return true, c.Send("先确认删除，或点返回。")
	}
	if session.pendingWrite {
		return true, c.Send("请先继续或取消上次的写入计划。")
	}
	if session.awaitingName {
		name, err := normalizeAIPlaylistName(request)
		if err != nil {
			app.showAIPlaylistNotice(session, "⚠️ 歌单名称无效："+err.Error()+"\n请重新发送名称，或点取消。")
			return true, nil
		}
		updated, ok := app.setAIPlaylistNewName(session.token, name)
		if !ok {
			return true, c.Send("AI 歌单会话已过期，请重新发送 /ai_playlist。")
		}
		app.editAIPlaylistSessionMessage(updated, formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))
		return true, nil
	}
	if !session.awaitingInput {
		hint := "先在上面的消息里点一张歌单，或点「＋ 新建歌单」。"
		if session.managing && session.target.ID != "" {
			hint = "请选择卡片上的操作：补充歌曲、重新生成、歌单体检或调整顺序。"
		}
		if session.draft != nil {
			hint = "请用上面的按钮确认、换一版，或改名。"
		}
		return true, c.Send(hint)
	}
	if session.awaitingSeed {
		return true, app.offerAIPlaylistSeedChoices(c, session, request)
	}
	if len([]rune(request)) > aiPlaylistRequestMaxRunes {
		app.showAIPlaylistNotice(session, "⚠️ 生成要求最多 500 个字符，请精简后再发送。")
		return true, nil
	}
	request = composeAIPlaylistFollowup(session, request)
	if len([]rune(request)) > aiPlaylistRequestMaxRunes {
		app.showAIPlaylistNotice(session, "⚠️ 本次生成要求合计最多 500 个字符，请精简后再发送。")
		return true, nil
	}
	claimed, ok := app.claimAIPlaylistSession(session.token, request, nil)
	if !ok {
		return true, c.Send("AI 歌单会话已过期或正在处理，请重新发送 /ai_playlist。")
	}
	if !app.beginAIPlaylistRun(claimed.chatID) {
		restored, _ := app.setAIPlaylistSessionProcessing(claimed.token, false)
		app.showAIPlaylistNotice(restored, "⏳ 另一项歌单维护正在运行，请稍后再发送要求。")
		return true, nil
	}
	if _, err := c.Bot().Edit(claimed.message, "🤖 正在检索曲库并编排候选…", &tb.ReplyMarkup{}); err != nil {
		app.finishAIPlaylistRun(claimed.chatID)
		app.setAIPlaylistSessionProcessing(claimed.token, false)
		return true, err
	}
	go app.generateAIPlaylistPreview(claimed.token)
	return true, nil
}

func (app *BotApp) showAIPlaylistNotice(session pendingAIPlaylistSession, notice string) {
	if session.token == "" {
		return
	}
	session.notice = notice
	app.updateAIPlaylistSession(session)
	app.editAIPlaylistSessionMessage(session, formatAIPlaylistSession(session), aiPlaylistSessionMarkup(session))
}

func normalizeAIPlaylistName(raw string) (string, error) {
	name := aiPlaylistDisplayValue(raw, 0)
	if !validPlaylistCreationName(name) {
		return "", errors.New("名称不能为空或为功能歌单，最多 100 个字符")
	}
	return name, nil
}

func (app *BotApp) registerAIPlaylistSession(session pendingAIPlaylistSession) bool {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	if _, exists := app.aiPlaylistSessionByChat[session.chatID]; exists {
		return false
	}
	app.aiPlaylistSessions[session.token] = cloneAIPlaylistSession(session)
	app.aiPlaylistSessionByChat[session.chatID] = session.token
	return true
}

func (app *BotApp) hasAIPlaylistSessionForChat(chatID int64) bool {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	_, exists := app.aiPlaylistSessionByChat[chatID]
	return exists
}

func (app *BotApp) getAIPlaylistSession(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	return cloneAIPlaylistSession(session), ok
}

// takeoverAIPlaylistCard re-renders the live menu on a new bottom card. The
// token is unchanged so the same callbacks keep working; a processing session
// is left alone so an in-flight write is not interrupted.
func (app *BotApp) takeoverAIPlaylistCard(c tb.Context, session pendingAIPlaylistSession) error {
	if session.processing {
		return c.Send("AI 歌单正在处理上一项操作，请稍后再试。")
	}
	old := session.message
	text, options := aiPlaylistSessionCard(session)
	message, err := c.Bot().Send(c.Chat(), text, options...)
	if err != nil {
		return err
	}
	app.aiPlaylistSessionMu.Lock()
	current, exists := app.aiPlaylistSessions[session.token]
	moved := exists && !current.processing && current.message == old && current.reviewRevision == session.reviewRevision
	if moved {
		current.message = message
		app.aiPlaylistSessions[session.token] = current
	}
	app.aiPlaylistSessionMu.Unlock()
	if !moved {
		app.retireMaintenanceCard(message, "歌单卡片已更新，请使用当前操作卡片。")
		return nil
	}
	app.retireMaintenanceCard(old, maintenanceMovedText("i"))
	return nil
}

func (app *BotApp) getAIPlaylistSessionByChat(chatID int64) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	token, ok := app.aiPlaylistSessionByChat[chatID]
	if !ok {
		return pendingAIPlaylistSession{}, false
	}
	session, ok := app.aiPlaylistSessions[token]
	return cloneAIPlaylistSession(session), ok
}

func (app *BotApp) selectAIPlaylistTarget(token string, playlist aiPlaylist) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.review != nil || session.target.ID != "" {
		return pendingAIPlaylistSession{}, false
	}
	for _, configured := range session.playlists {
		if configured.ID != playlist.ID {
			continue
		}
		session.target = configured
		session.operation = ""
		session.advanced = false
		session.themeMenu = false
		session.themePage = 0
		session.moreOrder = false
		session.managing = true
		session.awaitingInput = false
		session.awaitingSeed = false
		session.confirmingDelete = false
		session.orderUndo = nil
		session.notice = ""
		session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
		app.aiPlaylistSessions[token] = session
		return cloneAIPlaylistSession(session), true
	}
	return pendingAIPlaylistSession{}, false
}

func aiPlaylistOperationMenu(session pendingAIPlaylistSession) bool {
	return session.managing && session.target.ID != "" && session.operation == "" && session.completionText == "" &&
		!session.creating && !session.pendingWrite && session.draft == nil && session.review == nil
}

func (app *BotApp) setAIPlaylistOperation(token string, operation playlistOperation) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.confirmingDelete || !aiPlaylistOperationMenu(session) {
		return pendingAIPlaylistSession{}, false
	}
	switch operation {
	case playlistAppend, playlistReorder, playlistReplace:
	default:
		return pendingAIPlaylistSession{}, false
	}
	session.operation = operation
	session.advanced = false
	session.themeMenu = false
	session.themePage = 0
	session.moreOrder = false
	session.awaitingInput = true
	session.request = ""
	session.requestedCount = 0
	session.notice = ""
	if saved, exists := session.savedPreviews[operation]; exists {
		saved.restore(&session)
	}
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistAdvancedOperations(token string, show bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.confirmingDelete || !aiPlaylistOperationMenu(session) {
		return pendingAIPlaylistSession{}, false
	}
	session.advanced = show
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistThemeMenu(token string, show bool, page int) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	pageCount := (len(aiPlaylistPresets) + 3) / 4
	if !ok || session.processing || session.pendingWrite || session.draft != nil || session.awaitingSeed ||
		(!show && !session.themeMenu) || (show && (page < 0 || page >= pageCount)) {
		return pendingAIPlaylistSession{}, false
	}
	session.themeMenu = show
	session.themePage = page
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistOrderMenu(token string, show bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite || session.draft != nil ||
		session.operation != playlistReorder || (!show && !session.moreOrder) {
		return pendingAIPlaylistSession{}, false
	}
	session.moreOrder = show
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) returnAIPlaylistOperations(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || !session.managing || session.target.ID == "" || session.processing || session.pendingWrite || session.confirmingDelete || session.review != nil {
		return pendingAIPlaylistSession{}, false
	}
	if session.draft != nil {
		if session.savedPreviews == nil {
			session.savedPreviews = make(map[playlistOperation]aiPlaylistSavedPreview)
		}
		session.savedPreviews[session.operation] = saveAIPlaylistPreview(session)
	}
	session.completionText = ""
	session.orderUndo = nil
	session.operation = ""
	session.advanced = false
	session.themeMenu = false
	session.themePage = 0
	session.moreOrder = false
	session.request = ""
	session.requestedCount = 0
	session.draft = nil
	session.excludedIDs = nil
	session.awaitingInput = false
	session.awaitingSeed = false
	clearAIPlaylistSeedSearch(&session)
	session.previewDetails = false
	session.previewPage = 0
	session.previewMore = false
	session.notice = ""
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) beginAIPlaylistNameInput(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.review != nil || session.target.ID != "" || session.creating || session.pendingWrite {
		return pendingAIPlaylistSession{}, false
	}
	session.managing = true
	session.creating = true
	session.operation = playlistCreate
	session.awaitingName = true
	session.awaitingInput = false
	session.awaitingSeed = false
	session.confirmingDelete = false
	session.notice = ""
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistNewName(token, name string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || !session.creating || !session.awaitingName {
		return pendingAIPlaylistSession{}, false
	}
	session.newPlaylistName = name
	session.operation = playlistCreate
	session.awaitingName = false
	session.awaitingInput = session.draft == nil
	session.awaitingSeed = false
	session.confirmingDelete = false
	session.notice = ""
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) selectAIPlaylistCreateIntent(token string, intent aiPlaylistCreateIntent) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.review != nil || session.target.ID != "" || session.pendingWrite {
		return pendingAIPlaylistSession{}, false
	}
	for _, configured := range session.createIntents {
		if configured.OperationID != intent.OperationID {
			continue
		}
		session.managing = true
		session.creating = true
		session.operation = playlistCreate
		session.awaitingName = false
		session.awaitingInput = false
		session.confirmingDelete = false
		session.newPlaylistName = configured.Name
		session.createIntentID = configured.OperationID
		session.pendingWrite = true
		session.notice = ""
		session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
		app.aiPlaylistSessions[token] = session
		return cloneAIPlaylistSession(session), true
	}
	return pendingAIPlaylistSession{}, false
}

func (app *BotApp) selectAIPlaylistResume(token, playlistID string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.review != nil || session.pendingWrite {
		return pendingAIPlaylistSession{}, false
	}
	if _, exists := session.resumePlans[playlistID]; !exists {
		return pendingAIPlaylistSession{}, false
	}
	for _, playlist := range session.resumePlaylists {
		if playlist.ID == playlistID {
			session.target = playlist
			session.managing = true
			session.operation = session.resumePlans[playlistID].Operation
			session.pendingWrite = true
			session.confirmingDelete = false
			session.request = ""
			session.draft = nil
			session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
			app.aiPlaylistSessions[token] = session
			return cloneAIPlaylistSession(session), true
		}
	}
	return pendingAIPlaylistSession{}, false
}

func (app *BotApp) resetAIPlaylistTarget(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite || (session.target.ID == "" && !session.creating) {
		return pendingAIPlaylistSession{}, false
	}
	if session.creating {
		session.newPlaylistName = ""
		session.awaitingName = true
		session.awaitingInput = false
		session.awaitingSeed = false
		session.confirmingDelete = false
		session.draft = nil
		session.excludedIDs = nil
		session.notice = ""
		session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
		app.aiPlaylistSessions[token] = session
		return cloneAIPlaylistSession(session), true
	}
	session.target = aiPlaylist{}
	session.operation = ""
	session.advanced = false
	session.themeMenu = false
	session.themePage = 0
	session.moreOrder = false
	session.previewMore = false
	session.managing = false
	session.savedPreviews = nil
	session.completionText = ""
	session.request = ""
	session.requestedCount = 0
	clearAIPlaylistSeedSearch(&session)
	session.draft = nil
	session.excludedIDs = nil
	session.awaitingInput = false
	session.awaitingSeed = false
	session.confirmingDelete = false
	session.notice = ""
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) claimAIPlaylistSession(token, request string, excluded []string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.completionText != "" || aiPlaylistOperationMenu(session) || (session.target.ID == "" && session.operation != playlistSuggest && !(session.creating && session.newPlaylistName != "") && !(session.pendingWrite && session.createIntentID != "")) {
		return pendingAIPlaylistSession{}, false
	}
	session.processing = true
	session.previewDetails = false
	session.previewPage = 0
	session.previewMore = false
	session.awaitingInput = false
	session.awaitingSeed = false
	session.confirmingDelete = false
	clearAIPlaylistSeedSearch(&session)
	session.request = request
	session.excludedIDs = append([]string(nil), excluded...)
	session.notice = ""
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistAwaitingSeed(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite || session.draft != nil {
		return pendingAIPlaylistSession{}, false
	}
	if session.target.ID == "" && (!session.creating || session.newPlaylistName == "" || session.awaitingName) {
		return pendingAIPlaylistSession{}, false
	}
	session.awaitingSeed = true
	session.awaitingInput = true
	session.confirmingDelete = false
	clearAIPlaylistSeedSearch(&session)
	session.notice = aiPlaylistSeedNotice()
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistSeedChoices(token, request, notice string, choices []aiPlaylistSeedChoice, more bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.pendingWrite || session.draft != nil || !session.awaitingSeed {
		return pendingAIPlaylistSession{}, false
	}
	session.seedRequest = request
	session.seedChoices = append([]aiPlaylistSeedChoice(nil), choices...)
	session.seedMore = more
	session.seedPage = 0
	session.awaitingSeed = true
	session.awaitingInput = true
	session.processing = false
	session.notice = notice
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) clearAIPlaylistAwaitingSeed(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite || session.draft != nil || !session.awaitingSeed {
		return pendingAIPlaylistSession{}, false
	}
	session.awaitingSeed = false
	session.confirmingDelete = false
	clearAIPlaylistSeedSearch(&session)
	session.notice = ""
	session.awaitingInput = true
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistConfirmingDelete(token string, confirming bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || !aiPlaylistCanDelete(session) {
		return pendingAIPlaylistSession{}, false
	}
	if !confirming && !session.confirmingDelete {
		return pendingAIPlaylistSession{}, false
	}
	session.confirmingDelete = confirming
	session.awaitingSeed = false
	session.notice = ""
	session.awaitingInput = !confirming && !session.pendingWrite && session.draft == nil && !aiPlaylistOperationMenu(session)
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) claimAIPlaylistDelete(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || !session.confirmingDelete || !aiPlaylistCanDelete(session) {
		return pendingAIPlaylistSession{}, false
	}
	session.processing = true
	session.awaitingInput = false
	session.awaitingSeed = false
	session.notice = ""
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistAwaitingInput(token string, awaiting bool, notice string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite {
		return pendingAIPlaylistSession{}, false
	}
	session.awaitingInput = awaiting
	session.awaitingSeed = false
	session.confirmingDelete = false
	session.notice = notice
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistSessionProcessing(token string, processing bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok {
		return pendingAIPlaylistSession{}, false
	}
	session.processing = processing
	if !processing {
		session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
		if !session.confirmingDelete && session.target.ID != "" && session.draft == nil && !session.pendingWrite && !aiPlaylistOperationMenu(session) {
			session.awaitingInput = true
		}
	}
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) markAIPlaylistPendingWrite(token string) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	if session, ok := app.aiPlaylistSessions[token]; ok {
		session.pendingWrite = true
		app.aiPlaylistSessions[token] = session
	}
}

func (app *BotApp) updateAIPlaylistSession(session pendingAIPlaylistSession) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	if _, exists := app.aiPlaylistSessions[session.token]; exists {
		app.aiPlaylistSessions[session.token] = cloneAIPlaylistSession(session)
	}
}

func (app *BotApp) setAIPlaylistPreviewView(token string, details bool, page int) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite || session.draft == nil {
		return pendingAIPlaylistSession{}, false
	}
	{
		pageCount := max(1, (len(session.draft.Plan.Playlist)+aiPlaylistDetailPageSize-1)/aiPlaylistDetailPageSize)
		if page < 0 || page >= pageCount {
			return pendingAIPlaylistSession{}, false
		}
	}
	session.previewDetails = details
	session.previewMore = false
	session.previewPage = page
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistPreviewMore(token string, show bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite || session.draft == nil || session.previewDetails {
		return pendingAIPlaylistSession{}, false
	}
	session.previewMore = show
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) setAIPlaylistTargetPage(token string, page int) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || session.pendingWrite || session.target.ID != "" || session.creating || session.draft != nil {
		return pendingAIPlaylistSession{}, false
	}
	pageCount := (aiPlaylistMenuItemCount(session) + aiPlaylistTargetPageSize - 1) / aiPlaylistTargetPageSize
	if page < 0 || page >= pageCount {
		return pendingAIPlaylistSession{}, false
	}
	session.targetPage = page
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func aiPlaylistTargetPageRange(session pendingAIPlaylistSession) (page, start, end int) {
	count := aiPlaylistMenuItemCount(session)
	pages := max(1, (count+aiPlaylistTargetPageSize-1)/aiPlaylistTargetPageSize)
	page = min(max(0, session.targetPage), pages-1)
	start = page * aiPlaylistTargetPageSize
	return page, start, min(start+aiPlaylistTargetPageSize, count)
}

func aiPlaylistTargetVisible(session pendingAIPlaylistSession, index int, kind string) bool {
	combined := index
	switch kind {
	case "resume":
		combined += len(session.playlists)
	case "resume_create":
		combined += len(session.playlists) + len(session.resumePlaylists)
	}
	_, start, end := aiPlaylistTargetPageRange(session)
	return combined >= start && combined < end
}

func (app *BotApp) cancelAIPlaylistSession(token string) bool {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing {
		return false
	}
	delete(app.aiPlaylistSessions, token)
	if app.aiPlaylistSessionByChat[session.chatID] == token {
		delete(app.aiPlaylistSessionByChat, session.chatID)
	}
	return true
}

func (app *BotApp) takeAIPlaylistSession(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok {
		return pendingAIPlaylistSession{}, false
	}
	delete(app.aiPlaylistSessions, token)
	if app.aiPlaylistSessionByChat[session.chatID] == token {
		delete(app.aiPlaylistSessionByChat, session.chatID)
	}
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) ensureAIPlaylistSessionMapsLocked() {
	if app.aiPlaylistSessions == nil {
		app.aiPlaylistSessions = make(map[string]pendingAIPlaylistSession)
	}
	if app.aiPlaylistSessionByChat == nil {
		app.aiPlaylistSessionByChat = make(map[int64]string)
	}
}

func (app *BotApp) purgeAIPlaylistSessionsLocked(now time.Time) {
	for token, session := range app.aiPlaylistSessions {
		if !session.processing && !now.Before(session.expiresAt) {
			delete(app.aiPlaylistSessions, token)
			if app.aiPlaylistSessionByChat[session.chatID] == token {
				delete(app.aiPlaylistSessionByChat, session.chatID)
			}
		}
	}
}

func cloneAIPlaylistSession(session pendingAIPlaylistSession) pendingAIPlaylistSession {
	session.playlists = append([]aiPlaylist(nil), session.playlists...)
	session.resumePlaylists = append([]aiPlaylist(nil), session.resumePlaylists...)
	session.createIntents = append([]aiPlaylistCreateIntent(nil), session.createIntents...)
	for index := range session.createIntents {
		session.createIntents[index].SongIDs = append([]string(nil), session.createIntents[index].SongIDs...)
	}
	session.excludedIDs = append([]string(nil), session.excludedIDs...)
	session.seedChoices = append([]aiPlaylistSeedChoice(nil), session.seedChoices...)
	plans := session.resumePlans
	session.resumePlans = make(map[string]aiPlaylistResumePlan, len(plans))
	for id, plan := range plans {
		plan.SongIDs = append([]string(nil), plan.SongIDs...)
		plan.OriginalSongIDs = append([]string(nil), plan.OriginalSongIDs...)
		if plan.Metadata != nil {
			meta := *plan.Metadata
			meta.Rules = append(json.RawMessage(nil), meta.Rules...)
			plan.Metadata = &meta
		}
		session.resumePlans[id] = plan
	}
	session.draft = cloneAIPlaylistDraft(session.draft)
	if session.orderUndo != nil {
		undo := *session.orderUndo
		undo.PreviousIDs = append([]string(nil), undo.PreviousIDs...)
		undo.AppliedIDs = append([]string(nil), undo.AppliedIDs...)
		session.orderUndo = &undo
	}
	previews := session.savedPreviews
	session.savedPreviews = make(map[playlistOperation]aiPlaylistSavedPreview, len(previews))
	for operation, saved := range previews {
		saved.draft = cloneAIPlaylistDraft(saved.draft)
		saved.excludedIDs = append([]string(nil), saved.excludedIDs...)
		session.savedPreviews[operation] = saved
	}

	if session.review != nil {
		review := *session.review
		session.review = &review
	}
	return session
}

func (app *BotApp) showAIPlaylistSession(c tb.Context, session pendingAIPlaylistSession, toast string) error {
	if err := c.Edit(formatAIPlaylistSession(session), aiPlaylistSessionMarkup(session)); err != nil && !telegramMessageUnchanged(err) {
		return c.Respond(&tb.CallbackResponse{Text: "没能更新这张消息，请再点一次", ShowAlert: true})
	}
	return c.Respond(&tb.CallbackResponse{Text: toast})
}

func telegramMessageUnchanged(err error) bool {
	return err != nil && strings.Contains(err.Error(), "message is not modified")
}

func (app *BotApp) editAIPlaylistSessionMessage(session pendingAIPlaylistSession, text string, options ...any) bool {
	if session.message == nil || app.bot == nil {
		return true
	}
	_, err := app.bot.Edit(session.message, text, options...)
	if err == nil || telegramMessageUnchanged(err) {
		return true
	}
	logger.Warn("[Telegram] 更新 AI 歌单消息失败", zap.Error(err))
	return false
}

func (app *BotApp) editAIPlaylistSessionCard(session pendingAIPlaylistSession) bool {
	text, options := aiPlaylistSessionCard(session)
	return app.editAIPlaylistSessionMessage(session, text, options...)
}

// presentAIPlaylistSession 把当前会话画回原消息。编辑失败时放开会话，
// 避免卡片停在没有按钮的「正在检索」上，命令却还提示会话开着。
func (app *BotApp) presentAIPlaylistSession(session pendingAIPlaylistSession) {
	if app.editAIPlaylistSessionCard(session) {
		return
	}
	app.takeAIPlaylistSession(session.token)
	app.notifyAIPlaylistEditFailed(session, "这条消息没能更新。请重新发送 /ai_playlist。")
}

func (app *BotApp) notifyAIPlaylistEditFailed(session pendingAIPlaylistSession, note string) {
	if session.message != nil && app.editAIPlaylistSessionMessage(session, note, &tb.ReplyMarkup{}) {
		return
	}
	if app.bot == nil || session.chatID == 0 {
		return
	}
	if _, err := app.bot.Send(tb.ChatID(session.chatID), note); err != nil {
		logger.Warn("[Telegram] 发送 AI 歌单恢复提示失败", zap.Error(err))
	}
}

func aiPlaylistCallbackMatches(callback *tb.Callback, session pendingAIPlaylistSession) bool {
	return callback != nil && callback.Message != nil && session.message != nil &&
		callback.Message.ID == session.message.ID && callback.Message.Chat != nil && callback.Message.Chat.ID == session.chatID
}

func findAIPlaylist(playlists []aiPlaylist, id string) (aiPlaylist, bool) {
	for _, playlist := range playlists {
		if playlist.ID == id {
			return playlist, true
		}
	}
	return aiPlaylist{}, false
}

func findAIPlaylistPreset(id string) (aiPlaylistPreset, bool) {
	for _, preset := range aiPlaylistPresets {
		if preset.ID == id {
			return preset, true
		}
	}
	return aiPlaylistPreset{}, false
}

type aiPlaylistSeedChoice struct {
	Title  string
	Artist string
	Album  string
}

func clearAIPlaylistSeedSearch(session *pendingAIPlaylistSession) {
	session.seedRequest = ""
	session.seedChoices = nil
	session.seedMore = false
	session.seedPage = 0
}

func (app *BotApp) offerAIPlaylistSeedChoices(c tb.Context, session pendingAIPlaylistSession, request string) error {
	if len([]rune(request)) > aiPlaylistRequestMaxRunes {
		app.showAIPlaylistNotice(session, "⚠️ 生成要求最多 500 个字符，请精简后再发送。")
		return nil
	}
	composed := composeAIPlaylistFollowup(session, request)
	if len([]rune(composed)) > aiPlaylistRequestMaxRunes {
		app.showAIPlaylistNotice(session, "⚠️ 本次生成要求合计最多 500 个字符，请精简后再发送。")
		return nil
	}
	choices, more, err := app.searchAIPlaylistSeeds(aiPlaylistSeedSearchQuery(composed))
	notice := ""
	if err != nil {
		choices, more = nil, false
		notice = accompanimentLibraryError
	} else if len(choices) == 0 {
		notice = "曲库没有匹配的歌曲。试试补充歌名、歌手或专辑。"
	}
	updated, ok := app.rememberAIPlaylistSeedSearch(session.token, composed, notice, choices, more)
	if !ok {
		return c.Send("AI 歌单会话已过期，请重新发送 /ai_playlist。")
	}
	app.editAIPlaylistSessionMessage(updated, formatAIPlaylistSession(updated), aiPlaylistSessionMarkup(updated))
	return nil
}

func (app *BotApp) rememberAIPlaylistSeedSearch(token, request, notice string, choices []aiPlaylistSeedChoice, more bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.pendingWrite || session.draft != nil || !session.awaitingSeed {
		return pendingAIPlaylistSession{}, false
	}
	session.seedRequest = request
	session.seedChoices = append([]aiPlaylistSeedChoice(nil), choices...)
	session.seedMore = more
	session.seedPage = 0
	session.awaitingSeed = true
	session.awaitingInput = true
	session.notice = notice
	session.processing = false
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = session
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) beginAIPlaylistSeedLoading(c tb.Context, session pendingAIPlaylistSession) bool {
	app.aiPlaylistSessionMu.Lock()
	current, ok := app.aiPlaylistSessions[session.token]
	if !ok || !current.awaitingSeed || current.pendingWrite || current.draft != nil {
		app.aiPlaylistSessionMu.Unlock()
		_ = c.Respond(&tb.CallbackResponse{Text: "AI 歌单会话已过期", ShowAlert: true})
		return false
	}
	current.processing = true
	current.notice = "正在搜索可选的歌曲版本…"
	app.aiPlaylistSessions[session.token] = current
	app.aiPlaylistSessionMu.Unlock()
	if app.bot == nil {
		return true
	}
	if _, err := app.bot.Edit(session.message, "正在搜索可选的歌曲版本…", &tb.ReplyMarkup{}); err != nil {
		app.aiPlaylistSessionMu.Lock()
		current, exists := app.aiPlaylistSessions[session.token]
		if exists {
			current.processing = false
			current.notice = "歌曲候选暂时没有加载，点「刷新候选」重试。"
			app.aiPlaylistSessions[session.token] = current
		}
		app.aiPlaylistSessionMu.Unlock()
		return false
	}
	return true
}

func (app *BotApp) refreshAIPlaylistSeedChoices(c tb.Context, session pendingAIPlaylistSession) error {
	if !app.beginAIPlaylistSeedLoading(c, session) {
		return nil
	}
	_ = c.Respond(&tb.CallbackResponse{Text: "正在刷新候选…"})
	query := aiPlaylistSeedSearchQuery(session.seedRequest)
	go func() {
		choices, more, err := app.searchAIPlaylistSeeds(query)
		notice := ""
		if err != nil {
			choices, more = nil, false
			notice = accompanimentLibraryError
		} else if len(choices) == 0 {
			notice = "曲库没有匹配的歌曲。试试补充歌名、歌手或专辑。"
		}
		updated, ok := app.setAIPlaylistSeedChoices(session.token, session.seedRequest, notice, choices, more)
		if !ok {
			return
		}
		app.presentAIPlaylistSession(updated)
	}()
	return nil
}

func (app *BotApp) setAIPlaylistSeedPage(token string, page int) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	session, ok := app.aiPlaylistSessions[token]
	pageCount := max(1, (len(session.seedChoices)+aiPlaylistSeedPageSize-1)/aiPlaylistSeedPageSize)
	if !ok || session.processing || session.pendingWrite || !session.awaitingSeed || session.draft != nil ||
		page < 0 || page >= pageCount {
		return pendingAIPlaylistSession{}, false
	}
	session.seedPage = page
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) chooseAIPlaylistSeed(c tb.Context, session pendingAIPlaylistSession, args []string) error {
	if !session.awaitingSeed || session.draft != nil || session.pendingWrite || strings.TrimSpace(session.seedRequest) == "" {
		return c.Respond(&tb.CallbackResponse{Text: "请重新搜索曲库版本", ShowAlert: true})
	}
	request := session.seedRequest
	switch args[0] {
	case "seed_text":
		if len(args) != 2 {
			return c.Respond(&tb.CallbackResponse{Text: "请重新搜索曲库版本", ShowAlert: true})
		}
	case "seed_pick":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "请重新搜索曲库版本", ShowAlert: true})
		}
		index, err := strconv.Atoi(args[2])
		if err != nil || index < 0 || index >= len(session.seedChoices) {
			return c.Respond(&tb.CallbackResponse{Text: "请重新搜索曲库版本", ShowAlert: true})
		}
		request = aiPlaylistSeedPickRequest(session.seedChoices[index], session.seedRequest)
	default:
		return c.Respond(&tb.CallbackResponse{Text: "请重新搜索曲库版本", ShowAlert: true})
	}
	if len([]rune(request)) > aiPlaylistRequestMaxRunes {
		return c.Respond(&tb.CallbackResponse{Text: "生成要求最多 500 个字符", ShowAlert: true})
	}
	return app.beginAIPlaylistGeneration(c, session, request, nil)
}

func aiPlaylistSeedSearchQuery(composed string) string {
	seed, ok := splitPlaylistSeed(composed)
	if !ok {
		return strings.TrimSpace(composed)
	}
	query := strings.TrimSpace(seed.Title)
	if artist := strings.TrimSpace(seed.Artist); artist != "" {
		if query != "" {
			query += " " + artist
		} else {
			query = artist
		}
	}
	if query == "" {
		return ""
	}
	return query
}

func aiPlaylistSeedPickRequest(choice aiPlaylistSeedChoice, composed string) string {
	theme := ""
	if seed, ok := splitPlaylistSeed(composed); ok {
		theme = strings.TrimSpace(seed.Theme)
	}
	line := canonicalSeedLine(choice.Title, choice.Artist)
	if line == "" {
		return composed
	}
	if theme == "" {
		return line
	}
	return line + "\n" + theme
}

func aiPlaylistSeedChoiceLabel(choice aiPlaylistSeedChoice) string {
	label := strings.TrimSpace(choice.Title)
	if artist := strings.TrimSpace(choice.Artist); artist != "" {
		if label != "" {
			label += " · " + artist
		} else {
			label = artist
		}
	}
	if album := strings.TrimSpace(choice.Album); album != "" {
		if label != "" {
			label += " · " + album
		} else {
			label = album
		}
	}
	if label == "" {
		label = "未命名"
	}
	return aiPlaylistDisplayValue(label, 64)
}

func composeAIPlaylistFollowup(session pendingAIPlaylistSession, incoming string) string {
	incoming = strings.TrimSpace(incoming)
	if !session.awaitingSeed {
		if strings.TrimSpace(session.request) != "" {
			return mergeAIPlaylistRequest(session.request, incoming)
		}
		return incoming
	}
	if _, seeded := splitPlaylistSeed(incoming); !seeded {
		incoming = "像这首歌 " + incoming
	}
	previous := strings.TrimSpace(session.request)
	if previous == "" {
		return incoming
	}
	if seed, seeded := splitPlaylistSeed(previous); seeded && strings.TrimSpace(seed.Title) != "" {
		if seed.Theme != "" {
			return incoming + "\n" + seed.Theme
		}
		return incoming
	}
	return incoming + "\n" + previous
}

func mergeAIPlaylistRequest(previous, next string) string {
	previous, next = strings.TrimSpace(previous), strings.TrimSpace(next)
	if previous == "" {
		return next
	}
	if next == "" {
		return previous
	}
	return previous + "\n补充要求：" + next
}

func aiPlaylistDraftIDs(draft aiPlaylistDraft) []string {
	ids := make([]string, 0, len(draft.Plan.Playlist))
	for _, item := range draft.Plan.Playlist {
		if safeNavidromeID(item.ID) {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

func aiPlaylistSessionCard(session pendingAIPlaylistSession) (string, []any) {
	if session.review != nil {
		text, markup := formatPlaylistReview(session)
		return text, []any{markup, tb.ModeHTML, tb.NoPreview}
	}
	return formatAIPlaylistSession(session), []any{aiPlaylistSessionMarkup(session), tb.NoPreview}
}

func formatAIPlaylistSession(session pendingAIPlaylistSession) string {
	if session.completionText != "" {
		return session.completionText
	}
	var text strings.Builder
	if session.creating && session.pendingWrite {
		fmt.Fprintf(&text, "继续创建\n\n%s\n\n上次创建尚未完成。", aiPlaylistDisplayValue(session.newPlaylistName, 80))
		if session.notice != "" {
			text.WriteString("\n\n")
			text.WriteString(session.notice)
		}
		return text.String()
	}
	if session.creating && session.awaitingName {
		text.WriteString("新建歌单\n\n发送歌单名称。")
		if session.notice != "" {
			text.WriteString("\n\n")
			text.WriteString(session.notice)
		}
		return text.String()
	}
	if session.operation == playlistSuggest && session.draft == nil {
		text.WriteString("找歌\n\n想听什么？")
		writeAIPlaylistNotice(&text, session)
		return text.String()
	}
	if session.target.ID == "" && !session.creating && session.draft == nil {
		menuCount := aiPlaylistMenuItemCount(session)
		text.WriteString("🎵 歌单管理")
		lines := []string{"点下面选择歌单。"}
		if menuCount == 0 {
			lines = []string{"暂无歌单。"}
		}
		if len(session.resumePlaylists) > 0 {
			lines = append(lines, "有未完成的写入。")
		}
		if len(session.createIntents) > 0 {
			lines = append(lines, "有未完成的新建歌单。")
		}
		if notice := strings.TrimSpace(session.notice); notice != "" && !(session.awaitingSeed && notice == aiPlaylistSeedNotice()) {
			lines = append(lines, notice)
		}
		if len(lines) > 0 {
			text.WriteString("\n──────────────────\n")
			text.WriteString(strings.Join(lines, "\n"))
		}
		if pages := (menuCount + aiPlaylistTargetPageSize - 1) / aiPlaylistTargetPageSize; pages > 1 {
			page, _, _ := aiPlaylistTargetPageRange(session)
			fmt.Fprintf(&text, "\n\n第 %d / %d 页 · 共 %d 张歌单", page+1, pages, menuCount)
		}
		return text.String()
	}
	if session.confirmingDelete && aiPlaylistCanDelete(session) {
		text.WriteString("删除歌单")
		fmt.Fprintf(&text, "\n\n%s", aiPlaylistDisplayValue(session.target.Name, 80))
		if description := aiPlaylistDisplayValue(playlistTheme(session.target), 160); description != "" {
			fmt.Fprintf(&text, "\n%s", description)
		}
		text.WriteString("\n\n会从 Navidrome 删掉这张歌单。\n歌还在曲库里。")
		if session.pendingWrite {
			text.WriteString("\n未完成的写入也会丢掉。")
		}
		writeAIPlaylistNotice(&text, session)
		return text.String()
	}
	if session.creating && session.draft == nil {
		fmt.Fprintf(&text, "新建歌单\n\n%s", aiPlaylistDisplayValue(session.newPlaylistName, 80))
		writeAIPlaylistThemeLead(&text, session)
		writeAIPlaylistNotice(&text, session)
		return text.String()
	}
	if session.pendingWrite {
		fmt.Fprintf(&text, "继续写入\n\n%s", aiPlaylistDisplayValue(session.target.Name, 80))
		if plan, ok := session.resumePlans[session.target.ID]; ok && plan.Replace {
			text.WriteString("\n\n有未完成的替换计划。")
		} else {
			text.WriteString("\n\n上次写入尚未完成。")
		}
		if session.notice != "" {
			text.WriteString("\n\n")
			text.WriteString(session.notice)
		}
		return text.String()
	}
	if session.draft != nil {
		return formatAIPlaylistDraft(session)
	}
	if aiPlaylistOperationMenu(session) {
		fmt.Fprintf(&text, "🎵 歌单管理\n\n%s · %d 首", aiPlaylistDisplayValue(session.target.Name, 80), session.target.SongCount)
		if description := aiPlaylistDisplayValue(playlistTheme(session.target), 160); description != "" {
			fmt.Fprintf(&text, "\n%s", description)
		}
		if len(session.savedPreviews) > 0 {
			text.WriteString("\n有已暂存的预览。")
		}
		writeAIPlaylistNotice(&text, session)
		return text.String()
	}
	if session.managing && (session.operation == playlistAppend || session.operation == playlistReorder) {
		if session.operation == playlistAppend {
			fmt.Fprintf(&text, "歌单补充\n\n%s\n\n想补充什么歌？", aiPlaylistDisplayValue(session.target.Name, 80))
		} else {
			fmt.Fprintf(&text, "调整顺序\n\n%s\n\n发送排序要求，或选择下方的排序方式。", aiPlaylistDisplayValue(session.target.Name, 80))
		}
		writeAIPlaylistNotice(&text, session)
		return text.String()
	}
	if session.managing {
		text.WriteString("重新生成")
	} else {
		text.WriteString("生成歌单")
	}
	fmt.Fprintf(&text, "\n\n%s", aiPlaylistDisplayValue(session.target.Name, 80))
	if description := aiPlaylistDisplayValue(playlistTheme(session.target), 160); description != "" {
		fmt.Fprintf(&text, "\n%s", description)
	}
	writeAIPlaylistThemeLead(&text, session)
	if session.target.SongCount > 0 {
		fmt.Fprintf(&text, "\n将替换当前 %d 首。", session.target.SongCount)
	}
	writeAIPlaylistNotice(&text, session)
	return text.String()
}

func formatAIPlaylistDraft(session pendingAIPlaylistSession) string {
	pageSize := aiPlaylistPreviewLimit
	if session.previewDetails {
		pageSize = aiPlaylistDetailPageSize
	}
	session.previewPage = min(max(0, session.previewPage), max(0, (len(session.draft.Plan.Playlist)-1)/pageSize))
	var text strings.Builder
	text.WriteString(playlistPreviewTitle(session))
	playlistName := session.target.Name
	if session.creating {
		playlistName = session.newPlaylistName
	}
	if session.operation == playlistSuggest {
		playlistName = "曲库推荐"
	}
	fmt.Fprintf(&text, "\n\n%s", aiPlaylistDisplayValue(playlistName, 80))
	if request := aiPlaylistDisplayValue(session.request, 80); request != "" {
		fmt.Fprintf(&text, "\n要求：%s", request)
	}
	if session.previewDetails {
		formatAIPlaylistTrackDetails(&text, session)
		if intro := aiPlaylistDisplayValue(session.draft.Plan.Intro, 160); intro != "" && !strings.Contains(text.String(), intro) {
			text.WriteString("\n\n" + intro)
		}
		if session.notice != "" {
			text.WriteString("\n\n" + aiPlaylistDisplayValue(session.notice, 160))
		}
		if len(session.draft.Plan.Playlist) > 1 {
			return text.String()
		}
	} else {
		start := session.previewPage * aiPlaylistPreviewLimit
		end := min(start+aiPlaylistPreviewLimit, len(session.draft.Plan.Playlist))
		years := playlistOrderYears(session)
		for index := start; index < end; index++ {
			item := session.draft.Plan.Playlist[index]
			candidate := findAIPlaylistCandidate(session.draft.Candidates, item.ID)
			if session.operation == playlistReorder {
				fmt.Fprintf(&text, "\n%s", aiPlaylistReorderTrackLine(index, candidate, years[item.ID]))
			} else {
				fmt.Fprintf(&text, "\n%s", aiPlaylistCompactTrackLine(index, candidate))
			}
		}
	}
	if session.draft.UsedFallback {
		text.WriteString("\n\n已按相关度排序。")
	}
	if session.notice != "" {
		text.WriteString("\n\n")
		text.WriteString(session.notice)
	}
	text.WriteString(aiPlaylistPreviewFooter(session))
	return text.String()
}

func aiPlaylistCompactTrackLine(index int, candidate aiPlaylistCandidate) string {
	line := fmt.Sprintf("%d. %s", index+1, aiPlaylistDisplayValue(candidate.Title, 0))
	if artist := aiPlaylistDisplayValue(candidate.Artist, 0); artist != "" {
		line += " · " + artist
	}
	return aiPlaylistDisplayValue(line, aiPlaylistTrackLineRunes)
}

// playlistOrderYears maps track IDs to release years for the reorder preview.
// Year is not part of aiPlaylistCandidate, so it comes from the management
// snapshot captured when the preview was generated.
func playlistOrderYears(session pendingAIPlaylistSession) map[string]int {
	years := make(map[string]int)
	if session.draft == nil || session.draft.Management == nil {
		return years
	}
	for _, track := range session.draft.Management.Tracks.Tracks {
		if track.Year > 0 {
			years[track.ID] = track.Year
		}
	}
	return years
}

func aiPlaylistReorderTrackLine(index int, candidate aiPlaylistCandidate, year int) string {
	line := fmt.Sprintf("%d. %s", index+1, aiPlaylistDisplayValue(candidate.Title, 0))
	if artist := aiPlaylistDisplayValue(candidate.Artist, 0); artist != "" {
		line += " · " + artist
	}
	if year > 0 {
		line += " · " + strconv.Itoa(year)
	}
	return aiPlaylistDisplayValue(line, aiPlaylistReorderTrackLineRunes)
}

func formatAIPlaylistTrackDetails(text *strings.Builder, session pendingAIPlaylistSession) {
	total := len(session.draft.Plan.Playlist)
	pageCount := (total + aiPlaylistDetailPageSize - 1) / aiPlaylistDetailPageSize
	page := min(session.previewPage, max(pageCount-1, 0))
	if description := aiPlaylistDisplayValue(session.draft.Description, 160); description != "" {
		fmt.Fprintf(text, "\n主题：%s", description)
	}
	if intro := aiPlaylistDisplayValue(session.draft.Plan.Intro, 160); intro != "" {
		text.WriteString("\n\n")
		text.WriteString(intro)
	}
	fmt.Fprintf(text, "\n\n曲目详情 · 第 %d / %d 页 · 共 %d 首", page+1, max(pageCount, 1), total)
	start := page * aiPlaylistDetailPageSize
	end := min(start+aiPlaylistDetailPageSize, total)
	years := playlistOrderYears(session)
	for index := start; index < end; index++ {
		item := session.draft.Plan.Playlist[index]
		candidate := findAIPlaylistCandidate(session.draft.Candidates, item.ID)
		fmt.Fprintf(text, "\n\n%d. %s", index+1, aiPlaylistDisplayValue(candidate.Title, 120))
		if artist := aiPlaylistDisplayValue(candidate.Artist, 120); artist != "" {
			if session.operation == playlistReorder {
				if year := years[item.ID]; year > 0 {
					artist += " · " + strconv.Itoa(year)
				}
			}
			fmt.Fprintf(text, "\n%s", artist)
		}
		if reason := aiPlaylistDisplayValue(item.Reason, 40); reason != "" {
			fmt.Fprintf(text, "\n%s", reason)
		}
	}
}

func writeAIPlaylistThemeLead(text *strings.Builder, session pendingAIPlaylistSession) {
	if session.awaitingSeed {
		if len(session.seedChoices) > 0 {
			text.WriteString("\n\n选择歌曲版本。")
			if session.seedMore {
				text.WriteString("\n结果较多，可补充歌手、专辑或版本。")
			}
		} else {
			text.WriteString("\n\n")
			text.WriteString(aiPlaylistSeedNotice())
		}
		return
	}
	text.WriteString("\n\n发送主题，或选择下方的主题。")
}

func writeAIPlaylistNotice(text *strings.Builder, session pendingAIPlaylistSession) {
	notice := strings.TrimSpace(session.notice)
	if notice == "" || (session.awaitingSeed && notice == aiPlaylistSeedNotice()) {
		return
	}
	text.WriteString("\n\n")
	text.WriteString(notice)
}

func aiPlaylistSessionMarkup(session pendingAIPlaylistSession) *tb.ReplyMarkup {
	if session.completionText != "" {
		return aiPlaylistCompletionMarkup(session)
	}
	markup := &tb.ReplyMarkup{}
	rows := make([]tb.Row, 0, 8)
	if session.operation == playlistSuggest && session.draft == nil {
		markup.Inline(markup.Row(markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token)))
		return markup
	}
	if session.creating && (session.awaitingName || session.newPlaylistName == "") {
		rows = append(rows, markup.Row(markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token)))
		markup.Inline(rows...)
		return markup
	}
	if session.creating && session.pendingWrite {
		rows = append(rows, markup.Row(
			markup.Data("↻ 继续创建", aiPlaylistCallbackUnique, "confirm", session.token),
			markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token),
		))
		markup.Inline(rows...)
		return markup
	}
	if session.target.ID == "" && !session.creating && session.draft == nil {
		menuCount := aiPlaylistMenuItemCount(session)
		pageCount := (menuCount + aiPlaylistTargetPageSize - 1) / aiPlaylistTargetPageSize
		page, start, end := aiPlaylistTargetPageRange(session)
		rows = appendAIPlaylistTargetRows(markup, rows, session, start, end)
		var navigation tb.Row
		if page > 0 {
			navigation = append(navigation, markup.Data("◀ 上一页", aiPlaylistCallbackUnique, "target_page", session.token, strconv.Itoa(page-1)))
		}
		if page+1 < pageCount {
			navigation = append(navigation, markup.Data("下一页 ▶", aiPlaylistCallbackUnique, "target_page", session.token, strconv.Itoa(page+1)))
		}
		if len(navigation) > 0 {
			rows = append(rows, navigation)
		}
		rows = append(rows, markup.Row(
			markup.Data("＋ 新建歌单", aiPlaylistCallbackUnique, "new", session.token),
			markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token),
		))
		markup.Inline(rows...)
		return markup
	}
	if session.confirmingDelete && aiPlaylistCanDelete(session) {
		rows = append(rows, markup.Row(
			markup.Data("确认删除", aiPlaylistCallbackUnique, "delete_yes", session.token),
			markup.Data("返回", aiPlaylistCallbackUnique, "delete_no", session.token),
		))
		markup.Inline(rows...)
		return markup
	}
	if session.pendingWrite {
		continueLabel := "↻ 继续写入"
		if plan, ok := session.resumePlans[session.target.ID]; ok && plan.Replace {
			continueLabel = "↻ 继续替换"
		}
		rows = append(rows, markup.Row(
			markup.Data(continueLabel, aiPlaylistCallbackUnique, "confirm", session.token),
			markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token),
		))
		if aiPlaylistCanDelete(session) {
			rows = append(rows, markup.Row(markup.Data("删除歌单", aiPlaylistCallbackUnique, "delete", session.token)))
		}
		markup.Inline(rows...)
		return markup
	}
	if session.draft != nil {
		return playlistPreviewMarkup(session)
	}

	if session.creating {
		rows = appendAIPlaylistThemeRows(markup, rows, session, "更换名称")
		markup.Inline(rows...)
		return markup
	}
	if aiPlaylistOperationMenu(session) {
		rows = append(rows,
			markup.Row(markup.Data("歌单补充", aiPlaylistCallbackUnique, "operation", session.token, string(playlistAppend)), markup.Data("重新生成", aiPlaylistCallbackUnique, "operation", session.token, string(playlistReplace))),
			markup.Row(markup.Data("歌单体检", aiPlaylistCallbackUnique, "r_open", session.token), markup.Data("调整顺序", aiPlaylistCallbackUnique, "operation", session.token, string(playlistReorder))),
		)
		last := tb.Row{}
		if aiPlaylistCanDelete(session) {
			last = append(last, markup.Data("删除歌单", aiPlaylistCallbackUnique, "delete", session.token))
		}
		last = append(last, markup.Data("返回歌单列表", aiPlaylistCallbackUnique, "change", session.token))
		rows = append(rows, last)
		markup.Inline(rows...)
		return markup
	}
	if session.managing && (session.operation == playlistAppend || session.operation == playlistReorder) {
		if session.operation == playlistReorder {
			for _, preset := range aiPlaylistOrderPresets {
				rows = append(rows, markup.Row(markup.Data(preset.Label, aiPlaylistCallbackUnique, "order", session.token, preset.ID)))
			}
			rows = append(rows, markup.Row(markup.Data("返回歌单菜单", aiPlaylistCallbackUnique, "operations", session.token)))
		}
		if session.operation == playlistAppend && playlistTheme(session.target) != "" {
			rows = append(rows, markup.Row(markup.Data("按歌单主题补充", aiPlaylistCallbackUnique, "base", session.token)))
		}
		if session.operation == playlistAppend {
			rows = append(rows, markup.Row(markup.Data("返回歌单菜单", aiPlaylistCallbackUnique, "operations", session.token), markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token)))
		}
		markup.Inline(rows...)
		return markup
	}
	rows = appendAIPlaylistThemeRows(markup, rows, session, "更换歌单")
	markup.Inline(rows...)
	return markup
}

func aiPlaylistMenuItemCount(session pendingAIPlaylistSession) int {
	return len(session.playlists) + len(session.resumePlaylists) + len(session.createIntents)
}

func appendAIPlaylistTargetRows(markup *tb.ReplyMarkup, rows []tb.Row, session pendingAIPlaylistSession, start, end int) []tb.Row {
	index := 0
	for i, playlist := range session.playlists {
		if index >= start && index < end {
			rows = append(rows, markup.Row(markup.Data(aiPlaylistTargetButtonLabel(playlist), aiPlaylistCallbackUnique, "select", session.token, strconv.Itoa(i))))
		}
		index++
	}
	for i, playlist := range session.resumePlaylists {
		if index >= start && index < end {
			rows = append(rows, markup.Row(markup.Data("↻ 继续「"+aiPlaylistButtonLabel(aiPlaylistVisibleName(playlist.Name))+"」", aiPlaylistCallbackUnique, "resume", session.token, strconv.Itoa(i))))
		}
		index++
	}
	for i, intent := range session.createIntents {
		if index >= start && index < end {
			rows = append(rows, markup.Row(markup.Data("↻ 继续创建「"+aiPlaylistButtonLabel(aiPlaylistVisibleName(intent.Name))+"」", aiPlaylistCallbackUnique, "resume_create", session.token, strconv.Itoa(i))))
		}
		index++
	}
	return rows
}

func appendAIPlaylistThemeRows(markup *tb.ReplyMarkup, rows []tb.Row, session pendingAIPlaylistSession, changeLabel string) []tb.Row {
	changeAction := "change"
	if session.managing && !session.creating {
		changeLabel, changeAction = "返回歌单菜单", "operations"
	}
	if !session.awaitingSeed {
		if session.themeMenu {
			pageCount := (len(aiPlaylistPresets) + 3) / 4
			page := min(max(0, session.themePage), pageCount-1)
			start, end := page*4, min(page*4+4, len(aiPlaylistPresets))
			for index := start; index < end; index++ {
				preset := aiPlaylistPresets[index]
				rows = append(rows, markup.Row(markup.Data(preset.Label, aiPlaylistCallbackUnique, "preset", session.token, preset.ID)))
			}
			nextPage := (page + 1) % pageCount
			label := "更多主题"
			if nextPage == 0 {
				label = "回到主题 1"
			}
			rows = append(rows, markup.Row(markup.Data(label, aiPlaylistCallbackUnique, "theme_page", session.token, strconv.Itoa(nextPage))))
			rows = append(rows, markup.Row(markup.Data("返回", aiPlaylistCallbackUnique, "theme_back", session.token)))
			return rows
		}
		rows = append(rows, markup.Row(
			markup.Data("主题模板", aiPlaylistCallbackUnique, "theme_menu", session.token),
			markup.Data("像这首歌", aiPlaylistCallbackUnique, "seed", session.token),
		))
		if !session.creating && playlistTheme(session.target) != "" {
			rows = append(rows, markup.Row(markup.Data("按歌单描述", aiPlaylistCallbackUnique, "base", session.token), markup.Data(changeLabel, aiPlaylistCallbackUnique, changeAction, session.token)))
		} else {
			rows = append(rows, markup.Row(markup.Data(changeLabel, aiPlaylistCallbackUnique, changeAction, session.token), markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token)))
		}
		return rows
	}
	start := min(max(0, session.seedPage*aiPlaylistSeedPageSize), len(session.seedChoices))
	end := min(start+aiPlaylistSeedPageSize, len(session.seedChoices))
	for index := start; index < end; index++ {
		choice := session.seedChoices[index]
		rows = append(rows, markup.Row(markup.Data(aiPlaylistSeedChoiceLabel(choice), aiPlaylistCallbackUnique, "seed_pick", session.token, strconv.Itoa(index))))
	}
	if len(session.seedChoices) > aiPlaylistSeedPageSize {
		var navigation tb.Row
		if start > 0 {
			navigation = append(navigation, markup.Data("◀ 上一页", aiPlaylistCallbackUnique, "seed_page", session.token, strconv.Itoa(session.seedPage-1)))
		}
		if end < len(session.seedChoices) {
			navigation = append(navigation, markup.Data("下一页 ▶", aiPlaylistCallbackUnique, "seed_page", session.token, strconv.Itoa(session.seedPage+1)))
		}
		rows = append(rows, navigation)
	}
	rows = append(rows, markup.Row(markup.Data("刷新候选", aiPlaylistCallbackUnique, "seed_refresh", session.token)))
	if strings.TrimSpace(session.seedRequest) != "" {
		rows = append(rows, markup.Row(markup.Data("仍按这段文字继续", aiPlaylistCallbackUnique, "seed_text", session.token)))
	}
	rows = append(rows, markup.Row(markup.Data("返回主题", aiPlaylistCallbackUnique, "themes", session.token)))
	rows = append(rows, markup.Row(
		markup.Data(changeLabel, aiPlaylistCallbackUnique, changeAction, session.token),
		markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token),
	))
	return rows
}

func findAIPlaylistCandidate(candidates []aiPlaylistCandidate, id string) aiPlaylistCandidate {
	for _, candidate := range candidates {
		if candidate.ID == id {
			return candidate
		}
	}
	return aiPlaylistCandidate{Title: "未知歌曲", Artist: "未知艺人"}
}

func aiPlaylistDisplayValue(value string, limit int) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(value))
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if limit > 0 && len(runes) > limit {
		value = string(runes[:limit-1]) + "…"
	}
	return value
}

func aiPlaylistPreviewFooter(session pendingAIPlaylistSession) string {
	total := len(session.draft.Plan.Playlist)
	pages := max(1, (total+aiPlaylistPreviewLimit-1)/aiPlaylistPreviewLimit)
	text := fmt.Sprintf("\n\n第 %d / %d 页 · 共 %d 首", session.previewPage+1, pages, total)
	switch {
	case session.operation == playlistSuggest:
		text += "\n可以继续调整，或保存为歌单。"
	case session.operation == playlistAppend:
		text += fmt.Sprintf("\n确认后补入 %d 首，原有 %d 首及顺序保留。", total, len(session.draft.ExistingSongIDs))
	case session.operation == playlistReorder:
		text += "\n确认后仅调整顺序，保留全部曲目。"
	case session.creating:
		text += fmt.Sprintf("\n确认后创建歌单并写入 %d 首。", total)
	default:
		text += fmt.Sprintf("\n确认后替换当前 %d 首，写入 %d 首。", len(session.draft.ExistingSongIDs), total)
	}
	return text
}

func aiPlaylistVisibleName(name string) string {
	name = strings.TrimSpace(name)
	if len(name) >= 4 && strings.EqualFold(name[:4], "[AI]") {
		name = strings.TrimSpace(name[4:])
	}
	if name == "" {
		return "未命名"
	}
	return name
}

func aiPlaylistButtonLabel(value string) string {
	return aiPlaylistDisplayValue(value, 18)
}

func aiPlaylistTargetButtonLabel(playlist aiPlaylist) string {
	return fmt.Sprintf("%s · %d 首", aiPlaylistButtonLabel(aiPlaylistVisibleName(playlist.Name)), playlist.SongCount)
}
