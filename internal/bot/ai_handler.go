package bot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/core/linkparser"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/bot/dispatch"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

const (
	aiCandidateCallbackUnique = "ai_candidate"
	aiModeSettingCallback     = "ai_mode"
)

var (
	errMusicDedupeUnavailable         = errors.New("查重数据库不可用")
	errCandidateNotDownloadable       = errors.New("候选链接无法作为音乐下载")
	errDuplicateConfirmationPending   = errors.New("等待用户确认可能重复的歌曲")
	errMusicDownloadAlreadyProcessing = errors.New("歌曲已有下载或确认任务正在处理")
	errCandidateDownloadFailed        = errors.New("候选歌曲未成功入库")
)

var aiCandidateEndpoint = tb.InlineButton{Unique: aiCandidateCallbackUnique}
var aiModeSettingEndpoint = tb.InlineButton{Unique: aiModeSettingCallback}

func (app *BotApp) initAI() {
	cfg := app.cfg.AI
	if cfg == nil || !cfg.Enable {
		return
	}
	store, err := aichat.OpenStore("data/gymdl.sqlite3")
	if err != nil {
		utils.WarnWithFormat("[AI] 会话存储初始化失败，AI 模式不可用: %v", err)
		return
	}
	app.aiStore = store
	app.aiSkills = aichat.NewSkillRegistry(cfg.SkillsDirs, cfg.EnabledSkills)
	app.aiMCP = aichat.NewMCPClients(cfg.MCPServers)
	app.loadAIMCPTools(context.Background())
	// The bot may run without the Web server, but provider searches read the
	// web runtime config; publish it so QQ/Netease credentials are available.
	web.EnsureAgentRuntime(app.cfg)
}

func (app *BotApp) loadAIMCPTools(ctx context.Context) []aichat.Tool {
	app.aiMCPMu.Lock()
	if app.aiMCPRefreshing {
		cached := append([]aichat.Tool(nil), app.aiMCPTools...)
		app.aiMCPMu.Unlock()
		return cached
	}
	app.aiMCPRefreshing = true
	app.aiMCPMu.Unlock()
	return app.discoverAIMCPTools(ctx)
}

func (app *BotApp) discoverAIMCPTools(ctx context.Context) []aichat.Tool {
	// Do not hold the cache lock during discovery: other chats can keep using
	// healthy tools while one failed endpoint is retried.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tools, failures := aichat.LoadMCPToolsWithErrors(ctx, app.aiMCP)
	app.aiMCPMu.Lock()
	defer app.aiMCPMu.Unlock()
	app.aiMCPRefreshing = false
	app.aiMCPRetryAt = time.Time{}
	if len(failures) > 0 {
		app.aiMCPRetryAt = time.Now().Add(30 * time.Second)
		tools = aichat.MergeTools(tools, app.aiMCPTools)
	}
	app.aiMCPTools = tools
	if len(failures) > 0 && ctx.Err() == nil {
		utils.WarnWithFormat("[AI] %d 个 MCP 服务加载失败，冷却后将在后续对话中重试", len(failures))
	}
	return append([]aichat.Tool(nil), tools...)
}

func (app *BotApp) currentAIMCPTools() []aichat.Tool {
	return app.currentAIMCPToolsContext(context.Background())
}

func (app *BotApp) currentAIMCPToolsContext(ctx context.Context) []aichat.Tool {
	app.aiMCPMu.Lock()
	retry := !app.aiMCPRefreshing && !app.aiMCPRetryAt.IsZero() && !time.Now().Before(app.aiMCPRetryAt)
	if retry {
		app.aiMCPRefreshing = true
	}
	cached := append([]aichat.Tool(nil), app.aiMCPTools...)
	app.aiMCPMu.Unlock()
	if retry {
		return app.discoverAIMCPTools(ctx)
	}
	return cached
}

// aiTurnLock is used by callers that need an uncancellable, ordered barrier.
func (app *BotApp) aiTurnLock(chatID int64) func() {
	_, ready, unlock, _ := app.enqueueAITurn(context.Background(), 0, chatID, false)
	<-ready
	return unlock
}

// enqueueAITurn grants a chat's turn to waiters in arrival order. Clear queues
// its barrier and cancels that user's outstanding turns under the same lock,
// so later messages cannot slip into the old conversation.
func (app *BotApp) enqueueAITurn(parent context.Context, userID, chatID int64, clear bool) (context.Context, <-chan struct{}, func(), bool) {
	ctx, cancel := context.WithCancel(parent)
	waiter := &aiTurnWaiter{ready: make(chan struct{}), cancel: cancel, userID: userID}
	app.aiTurnMu.Lock()
	if app.aiTurnLocks == nil {
		app.aiTurnLocks = make(map[int64]*aiTurnLockEntry)
	}
	entry, ok := app.aiTurnLocks[chatID]
	if !ok {
		entry = &aiTurnLockEntry{}
		app.aiTurnLocks[chatID] = entry
	}
	if clear {
		for _, pending := range entry.queue {
			if pending.userID == userID {
				pending.cancel()
			}
		}
	}
	queued := len(entry.queue) > 0
	entry.queue = append(entry.queue, waiter)
	entry.refs++
	if !queued {
		close(waiter.ready)
	}
	app.aiTurnMu.Unlock()
	var unlockOnce sync.Once
	unlock := func() {
		unlockOnce.Do(func() {
			cancel()
			app.aiTurnMu.Lock()
			defer app.aiTurnMu.Unlock()
			for i, pending := range entry.queue {
				if pending != waiter {
					continue
				}
				entry.queue = append(entry.queue[:i], entry.queue[i+1:]...)
				if i == 0 && len(entry.queue) > 0 {
					close(entry.queue[0].ready)
				}
				break
			}
			entry.refs--
			if entry.refs == 0 && app.aiTurnLocks[chatID] == entry {
				delete(app.aiTurnLocks, chatID)
			}
		})
	}
	return ctx, waiter.ready, unlock, queued
}

func (app *BotApp) aiAvailable() bool {
	return app.aiStore != nil && app.cfg != nil && app.cfg.AI != nil && app.cfg.AI.Enable
}

// aiEnabled resolves the current chat mode, falling back to the configured
// default until the user switches explicitly.
func (app *BotApp) aiEnabled(c tb.Context) bool {
	if !app.aiAvailable() {
		return false
	}
	userID, chatID := aiScope(c)
	enabled, found, err := app.aiStore.ModeState(userID, chatID)
	if err != nil {
		// A storage failure is not the same as a chat that has never picked a
		// mode. In particular, do not turn an SQLite read error into an
		// unexpected model request when AI is the configured default.
		return false
	}
	if found {
		return enabled
	}
	// ai.default_mode is documented as "private chat enters AI mode by
	// default". Applying it to groups turned every whitelisted group message
	// into a paid LLM turn plus multi-provider search.
	if !isPrivateChat(c) {
		return false
	}
	return app.cfg.AI.DefaultMode
}

func isPrivateChat(c tb.Context) bool {
	chat := c.Chat()
	return chat != nil && chat.Type == tb.ChatPrivate
}

func aiScope(c tb.Context) (int64, int64) {
	var userID, chatID int64
	if c.Sender() != nil {
		userID = c.Sender().ID
	}
	if c.Chat() != nil {
		chatID = c.Chat().ID
	}
	return userID, chatID
}

func (app *BotApp) runAITurn(c tb.Context, text string) error {
	return app.runQueuedAITurn(c, func(ctx context.Context, msg *tb.Message) error {
		return app.runAITurnLocked(ctx, c, msg, text, nil)
	})
}

func (app *BotApp) runQueuedAITurn(c tb.Context, work func(context.Context, *tb.Message) error) error {
	if !app.aiAvailable() {
		return c.Send("AI 模式未启用，请先在配置中开启 ai.enable。")
	}
	userID, chatID := aiScope(c)
	ctx, ready, unlock, queued := app.enqueueAITurn(context.Background(), userID, chatID, false)
	defer unlock()
	text := "🤖 " + aichat.UnderstandingProgress
	if queued {
		text = "⏳ 已排队，等待上一条回答。发送 /clear 可取消并清空对话。"
	}
	msg, err := c.Bot().Send(c.Chat(), text)
	if err != nil {
		return err
	}
	select {
	case <-ready:
	case <-ctx.Done():
		return deliverAIReply(c, msg, "已取消本轮 AI 请求。", nil, "")
	}
	if ctx.Err() != nil {
		return deliverAIReply(c, msg, "已取消本轮 AI 请求。", nil, "")
	}
	if queued {
		_, _ = c.Bot().Edit(msg, "🤖 "+aichat.UnderstandingProgress)
	}
	return work(ctx, msg)
}

func (app *BotApp) runAITurnLocked(parent context.Context, c tb.Context, msg *tb.Message, text string, previous []aichat.Candidate) error {
	userID, chatID := aiScope(c)
	collector := aichat.NewCollector()
	builtins := app.aiTools()
	var skills aichat.SkillLister
	if app.aiSkills != nil {
		skills = app.aiSkills
		builtins = append(builtins, app.aiSkills.Tool())
	}
	tools := aichat.MergeTools(builtins, app.currentAIMCPToolsContext(parent))
	engine, err := aichat.NewEngine(app.cfg.AI, app.aiStore, aichat.HistorySource{
		DSN: app.cfg.AI.HistoryDSN, Table: app.cfg.AI.HistoryTable, WindowDay: app.cfg.AI.HistoryWindowDays,
	}, skills, tools, app.ownedChecker)
	if err != nil {
		return deliverAIReply(c, msg, friendlyAIError(err), nil, "")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			_ = deliverAIReply(c, msg, "❌ AI 处理异常，请稍后重试。", nil, "")
		}
	}()
	// Provider errors can contain private request details.
	fail := func(cause error) error {
		if errors.Is(parent.Err(), context.Canceled) {
			return deliverAIReply(c, msg, "已取消本轮 AI 请求。", nil, "")
		}
		note := friendlyAIError(cause)
		utils.WarnWithFormat("[AI] 会话失败 chat=%d: %s", chatID, note)
		return deliverAIReply(c, msg, "❌ "+note, nil, "")
	}

	// Progress edits are throttled: Telegram rate-limits message edits, and a
	// tool-heavy turn can emit several stages in a row.
	lastStage := aichat.UnderstandingProgress
	var lastProgress time.Time
	progress := func(stage string) {
		if stage == lastStage || time.Since(lastProgress) < 1200*time.Millisecond {
			return
		}
		lastProgress = time.Now()
		if _, err := c.Bot().Edit(msg, "🤖 "+stage); err == nil {
			lastStage = stage
		}
	}
	ctx := aichat.WithProgress(aichat.WithCollector(parent, collector), progress)
	ctx = withAITelegram(ctx, c)
	ctx = withAIPlaylistUserRequest(ctx, text)
	out, err := engine.Respond(ctx, aichat.TurnInput{UserID: userID, ChatID: chatID, Text: text, PreviousCandidates: previous})
	if err != nil {
		return fail(err)
	}
	if parent.Err() != nil {
		return fail(parent.Err())
	}
	if status, ok := app.aiPlaylistTurnStatus(collector); ok {
		out.Reply, out.KeepReply = status, true
	}
	cardText, cardMarkup := candidateSongCard(out.Candidates, 0, true)
	if cardMarkup == nil || out.KeepReply {
		reply := aichat.Render(out, app.cfg.AI.DefaultMode, true)
		for _, chunk := range aichat.SplitMessage(reply) {
			if err := deliverAIReply(c, msg, chunk, nil, ""); err != nil {
				return err
			}
			msg = nil
		}
	}
	if cardMarkup != nil {
		preview := app.aiCandidatePreviewURL(firstVisibleCandidate(out.Candidates))
		if err := deliverAIReply(c, msg, cardText, cardMarkup, preview); err != nil {
			return err
		}
	}
	app.sendAIFollowUp(c, collector)
	return nil
}

func deliverAIReply(c tb.Context, placeholder *tb.Message, text string, markup *tb.ReplyMarkup, preview string) error {
	if placeholder != nil && editDiscoveryText(c.Bot(), placeholder, text, markup, true, preview) == nil {
		return nil
	}
	if _, err := sendDiscoveryText(c.Bot(), c.Chat().ID, text, markup, true, preview); err != nil {
		if placeholder != nil {
			_, _ = c.Bot().Edit(placeholder, "❌ 回复发送失败，请重试。", tb.NoPreview)
		}
		return err
	}
	if placeholder != nil {
		_ = c.Bot().Delete(placeholder)
	}
	return nil
}

func (app *BotApp) sendAIFollowUp(c tb.Context, collector *aichat.Collector) {
	note, followMarkup := app.aiFollowUpCard(collector)
	if followMarkup == nil || c.Chat() == nil {
		return
	}
	if _, sendErr := c.Bot().Send(c.Chat(), note, followMarkup); sendErr != nil {
		utils.WarnWithFormat("[AI] 发送确认按钮失败: %v", sendErr)
	}
}

// friendlyAIError keeps provider internals out of the chat while still telling
// the user what to do next.
func friendlyAIError(cause error) string {
	text := cause.Error()
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(text, "401"), strings.Contains(text, "403"):
		return "AI 服务鉴权失败，请检查 ai.api_key 配置。"
	case strings.Contains(text, "429"):
		return "AI 服务限流了，稍后再试。"
	case strings.Contains(text, "超时"), strings.Contains(lower, "deadline exceeded"), strings.Contains(lower, "timeout"):
		return "AI 服务响应超时，请稍后重试。"
	case strings.Contains(text, "配置不完整"):
		return "AI 配置不完整，请先在配置中填好 model 和 api_key。"
	case strings.Contains(lower, "context budget"):
		return "这次内容或工具定义过长，请缩短问题、减少挂载工具，或用 /clear 清空上下文后重试。"
	case strings.Contains(lower, "context length"), strings.Contains(lower, "maximum context"), strings.Contains(lower, "too many tokens"), strings.Contains(lower, "token limit"):
		return "这次对话太长了，用 /clear 清空上下文后再试。"
	}
	return "AI 这次没能完成回答，请稍后再试或换个说法。"
}

// candidateSongCard is one grounded hit. items are already in recommendation
// order. allowBatch is false for an older card so its buttons cannot download
// a newer answer. A short Note, when present, is the only prose on the card.
func candidateSongCard(items []aichat.Candidate, index int, allowBatch bool) (string, *tb.ReplyMarkup) {
	return candidateSongCardWithMore(items, index, allowBatch, false)
}

func candidateSongCardWithMore(items []aichat.Candidate, index int, allowBatch, more bool) (string, *tb.ReplyMarkup) {
	items = visibleAICandidates(items)
	if len(items) == 0 {
		return "", nil
	}
	if index < 0 || index >= len(items) {
		index = 0
	}
	item := items[index]
	var text strings.Builder
	title := item.Name
	if strings.TrimSpace(item.Title) != "" {
		title = item.Title
	}
	text.WriteString("🎵 <b>AI 找歌</b>")
	if len(items) > 1 {
		fmt.Fprintf(&text, " · %d/%d", index+1, len(items))
	}
	text.WriteString("\n──────────────────\n")
	text.WriteString(discoveryListenTitle(aiPlaylistDisplayValue(title, 48), item.URL) + "\n")
	var identity []string
	if artist := strings.TrimSpace(item.Artist); artist != "" {
		identity = append(identity, utils.EscapeHTML(aiPlaylistDisplayValue(artist, 24)))
	}
	if album := strings.TrimSpace(item.Album); album != "" {
		identity = append(identity, utils.EscapeHTML(aiPlaylistDisplayValue(album, 24)))
	}
	if len(identity) > 0 {
		text.WriteString(strings.Join(identity, " · "))
		text.WriteByte('\n')
	}
	var flags []string
	if platform := strings.TrimSpace(item.Platform); platform != "" {
		flags = append(flags, aichat.PlatformLabel(platform))
	}
	if item.Duration > 0 {
		flags = append(flags, fmt.Sprintf("%d:%02d", item.Duration/60, item.Duration%60))
	}
	if item.IsVIP {
		flags = append(flags, "VIP")
	}
	if item.Owned {
		flags = append(flags, "已入库")
	}
	if len(flags) > 0 {
		text.WriteString(utils.EscapeHTML(strings.Join(flags, " · ")))
		text.WriteByte('\n')
	}
	if note := strings.TrimSpace(item.Note); note != "" {
		fmt.Fprintf(&text, "\n%s\n", utils.EscapeHTML(aiPlaylistDisplayValue(note, 60)))
	}
	markup := &tb.ReplyMarkup{}
	downloadable := 0
	batchID := item.BatchID
	sameBatch := batchID != ""
	for _, cand := range items {
		if cand.BatchID != batchID {
			sameBatch = false
		}
		if !cand.Owned {
			downloadable++
		}
	}
	batchActions := allowBatch && sameBatch
	var primary tb.Row
	if !item.Owned {
		primary = append(primary, markup.Data("下载", aiCandidateCallbackUnique, "download", item.Token))
	}
	var pager tb.Row
	if batchID != "" && index > 0 {
		pager = append(pager, markup.Data("← 上一首", aiCandidateCallbackUnique, "page", batchID, strconv.Itoa(index-1)))
	}
	if batchID != "" && index+1 < len(items) {
		pager = append(pager, markup.Data("下一首 →", aiCandidateCallbackUnique, "page", batchID, strconv.Itoa(index+1)))
	}
	// One song has nothing to page, so the refresh action sits beside download.
	refreshOnPrimary := batchActions && len(items) == 1
	if refreshOnPrimary {
		primary = append(primary, markup.Data("换一批", aiCandidateCallbackUnique, "more", batchID))
	}
	var rows []tb.Row
	if len(primary) > 0 {
		rows = append(rows, primary)
	}
	if len(pager) > 0 {
		rows = append(rows, pager)
	}
	if more && batchActions {
		rows = nil
		if !item.Owned {
			rows = append(rows, markup.Row(markup.Data("下载这首", aiCandidateCallbackUnique, "download", item.Token)))
		}
		if downloadable > 1 {
			rows = append(rows, markup.Row(markup.Data(fmt.Sprintf("下载这批 %d 首", downloadable), aiCandidateCallbackUnique, "batch", batchID, "0")))
		}
		rows = append(rows, markup.Row(markup.Data("返回歌曲", aiCandidateCallbackUnique, "back_actions", batchID, strconv.Itoa(index))))
	} else if batchActions && !refreshOnPrimary {
		secondary := tb.Row{markup.Data("换一批", aiCandidateCallbackUnique, "more", batchID)}
		if downloadable > 1 {
			secondary = append(secondary, markup.Data("更多", aiCandidateCallbackUnique, "more_actions", batchID, strconv.Itoa(index)))
		}
		rows = append(rows, secondary)
	}

	if len(rows) > 0 {
		markup.Inline(rows...)
	}
	return strings.TrimRight(text.String(), "\n"), markup
}

func visibleAICandidates(items []aichat.Candidate) []aichat.Candidate {
	out := make([]aichat.Candidate, 0, len(items))
	for _, item := range items {
		if item.Token == "" || strings.TrimSpace(item.URL) == "" || (strings.TrimSpace(item.Name) == "" && strings.TrimSpace(item.Title) == "") {
			continue
		}
		out = append(out, item)
	}
	return out
}

func candidatesForBatch(items []aichat.Candidate, batchID string) []aichat.Candidate {
	if batchID == "" {
		return nil
	}
	current := make([]aichat.Candidate, 0, len(items))
	for _, item := range items {
		if item.BatchID == batchID {
			current = append(current, item)
		}
	}
	return current
}

// candidateModelOrder restores the order the model wrote. The store lists a
// batch newest-row first.
func candidateModelOrder(items []aichat.Candidate) []aichat.Candidate {
	ordered := append([]aichat.Candidate(nil), items...)
	for i, j := 0, len(ordered)-1; i < j; i, j = i+1, j-1 {
		ordered[i], ordered[j] = ordered[j], ordered[i]
	}
	return ordered
}

func (app *BotApp) HandleAICandidateCallback(c tb.Context) error {
	if !app.aiAvailable() {
		return c.Respond(&tb.CallbackResponse{Text: "AI 推荐已不可用，请重新发送 /ai。", ShowAlert: true})
	}
	args := c.Args()
	if len(args) < 2 {
		return c.Respond(&tb.CallbackResponse{Text: "操作信息无效", ShowAlert: true})
	}
	action, token := args[0], args[1]
	userID, chatID := aiScope(c)
	if action == "page" || action == "more_actions" || action == "back_actions" {
		if len(args) != 3 {
			return app.expireCandidateMarkup(c)
		}
		index, convErr := strconv.Atoi(args[2])
		if convErr != nil || index < 0 || index > 100 {
			return c.Respond(&tb.CallbackResponse{Text: "页码无效", ShowAlert: true})
		}
		items, err := app.aiStore.Candidates(userID, chatID)
		if err != nil {
			return app.expireCandidateMarkup(c)
		}
		batch := candidatesForBatch(items, token)
		if len(batch) == 0 {
			return app.expireCandidateMarkup(c)
		}
		app.refreshAICandidateOwnership(userID, chatID, batch)
		latest := len(items) > 0 && items[0].BatchID == token
		visible := visibleAICandidates(candidateModelOrder(batch))
		if index >= len(visible) {
			return c.Respond(&tb.CallbackResponse{Text: "页码无效", ShowAlert: true})
		}
		text, markup := candidateSongCardWithMore(visible, index, latest, action == "more_actions")
		if markup == nil {
			return app.expireCandidateMarkup(c)
		}
		if err = c.Respond(); err != nil {
			return err
		}
		return editDiscoveryText(c.Bot(), c.Message(), text, markup, true, app.aiCandidatePreviewURL(visible[index]))
	}
	if action == "more" {
		if len(args) != 2 || token == "" {
			return app.expireCandidateMarkup(c)
		}
		_ = c.Respond()
		return app.runQueuedAITurn(c, func(ctx context.Context, msg *tb.Message) error {
			items, err := app.aiStore.Candidates(userID, chatID)
			if err != nil || len(items) == 0 {
				return deliverAIReply(c, msg, "这批推荐已过期，请重新提问。", nil, "")
			}
			previous, valid := latestCandidatesForBatch(items, token)
			if !valid {
				return deliverAIReply(c, msg, "这批推荐已不是最新一批，请从最新推荐消息继续。", nil, "")
			}
			return app.runAITurnLocked(ctx, c, msg, "换一批，风格保持一致，换一些没推荐过的歌。", candidateModelOrder(previous))
		})
	}
	if action == "batch" {
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "这批下载按钮已失效，请从最新推荐中重新操作。", ShowAlert: true})
		}
		return app.startAIBatchDownload(c, token, args[2])
	}
	candidate, err := app.aiStore.Candidate(token, userID, chatID)
	if err != nil || candidate == nil {
		return app.expireCandidateMarkup(c)
	}
	if !candidate.ExpiresAt.IsZero() && time.Now().After(candidate.ExpiresAt) {
		return app.expireCandidateMarkup(c)
	}
	switch action {
	case "preview":
		_ = c.Respond()
		return c.Send(candidate.URL)
	case "download":
		items := []aichat.Candidate{*candidate}
		app.refreshAICandidateOwnership(userID, chatID, items)
		candidate = &items[0]
		if candidate.Owned {
			return c.Respond(&tb.CallbackResponse{Text: "这首已经入库了", ShowAlert: true})
		}
		_ = c.Respond(&tb.CallbackResponse{Text: "开始下载…"})
		err := app.startAIDownload(c, candidate)
		if music.IsQQShareLinkError(err) || errors.Is(err, errDuplicateConfirmationPending) ||
			errors.Is(err, errMusicDownloadAlreadyProcessing) ||
			errors.Is(err, errMusicDedupeUnavailable) ||
			errors.Is(err, errCandidateNotDownloadable) ||
			errors.Is(err, errCandidateDownloadFailed) {
			return nil // 用户可见的确认/处理中提示已经发出
		}
		return err
	default:
		return c.Respond(&tb.CallbackResponse{Text: "未知操作", ShowAlert: true})
	}
}

// expireCandidateMarkup rewrites the keyboard so stale buttons stop inviting
// clicks, instead of leaving a button that only ever shows an alert.
func (app *BotApp) expireCandidateMarkup(c tb.Context) error {
	err := c.Respond(&tb.CallbackResponse{Text: "这批推荐已过期或不属于你，请重新提问。", ShowAlert: true})
	// A scoped lookup cannot distinguish expiry from another group member's
	// card. Leave the shared message intact.
	if !isPrivateChat(c) {
		return err
	}
	markup := &tb.ReplyMarkup{}
	text := "⌛ 这批推荐已过期，按钮失效了。请发送 /ai 并补充新的需求。"
	if c.Message() != nil && c.Bot() != nil {
		return editDiscoveryText(c.Bot(), c.Message(), text, markup, true, "")
	}
	return c.Edit(text, tb.ModeHTML, markup, tb.NoPreview)
}

func firstVisibleCandidate(items []aichat.Candidate) aichat.Candidate {
	visible := visibleAICandidates(items)
	if len(visible) == 0 {
		return aichat.Candidate{}
	}
	return visible[0]
}

// aiCandidatePreviewURL points Telegram at the same cover page used by
// discovery cards. An empty result disables the preview so a platform homepage
// cannot replace the album art.
func (app *BotApp) aiCandidatePreviewURL(item aichat.Candidate) string {
	if app == nil || app.cfg == nil || app.cfg.PlaylistOrganizer == nil {
		return ""
	}
	return candidatePreviewURL(item, app.cfg.PlaylistOrganizer.WebAppURL)
}

func candidatePreviewURL(item aichat.Candidate, webAppURL string) string {
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = strings.TrimSpace(item.Name)
	}
	return discoveryTrackPreviewURL(discovery.Track{
		Platform: item.Platform,
		ID:       item.SongID,
		CoverURL: item.CoverURL,
		Title:    title,
		Artist:   item.Artist,
		Album:    item.Album,
		Duration: item.Duration,
	}, webAppURL, true)
}

// startAIBatchDownload queues downloads for several candidates. limit<=0 means
// every candidate of the latest answer. Downloads run sequentially in the
// background: each one reuses the pasted-link path (metadata preflight,
// duplicate confirmation, recording), and this box only has 2 vCPU, so firing
// them in parallel would thrash. The callback returns immediately instead of
// holding the handler open for the whole batch.
func (app *BotApp) startAIBatchDownload(c tb.Context, batchID, limitArg string) error {
	if !app.aiAvailable() {
		return c.Respond(&tb.CallbackResponse{Text: "AI 模式未启用", ShowAlert: true})
	}
	userID, chatID := aiScope(c)
	items, err := app.aiStore.Candidates(userID, chatID)
	if err != nil || len(items) == 0 {
		return c.Respond(&tb.CallbackResponse{Text: "没有可下载的候选，请重新提问", ShowAlert: true})
	}
	// Only the latest answer is a valid batch target: older turns' candidates
	// are still clickable individually but mixing them would download a set the
	// user never saw together.
	current, validBatch := latestCandidatesForBatch(items, batchID)
	if !validBatch {
		return c.Respond(&tb.CallbackResponse{Text: "这批推荐已过期，请从最新推荐中重新操作。", ShowAlert: true})
	}
	limit := len(current)
	n, convErr := strconv.Atoi(limitArg)
	if convErr != nil || n < 0 {
		return c.Respond(&tb.CallbackResponse{Text: "这批下载按钮无效，请从最新推荐中重新操作。", ShowAlert: true})
	}
	if n > 0 && n < limit {
		limit = n
	}
	// Candidates come back newest-first. Slice only after restoring card order.
	batch := visibleAICandidates(candidateModelOrder(current))
	batch = batch[:min(limit, len(batch))]
	app.refreshAICandidateOwnership(userID, chatID, batch)
	queued := 0
	for _, item := range batch {
		if item.Owned {
			continue
		}
		queued++
	}
	if queued == 0 {
		return c.Respond(&tb.CallbackResponse{Text: "这些歌都已经入库了", ShowAlert: true})
	}
	// One batch per chat at a time: two overlapping batches would fight over
	// the same reservation keys and produce confusing duplicate prompts.
	app.aiTurnMu.Lock()
	if app.aiBatchRunning == nil {
		app.aiBatchRunning = make(map[int64]struct{})
	}
	if _, running := app.aiBatchRunning[chatID]; running {
		app.aiTurnMu.Unlock()
		return c.Respond(&tb.CallbackResponse{Text: "上一批还在下载，请稍等", ShowAlert: true})
	}
	app.aiBatchRunning[chatID] = struct{}{}
	app.aiTurnMu.Unlock()
	_ = c.Respond(&tb.CallbackResponse{Text: fmt.Sprintf("开始下载 %d 首…", queued)})
	status, err := c.Bot().Send(c.Chat(), fmt.Sprintf("📦 已加入下载队列：%d 首，正在依次处理…", queued))
	if err != nil {
		app.aiTurnMu.Lock()
		delete(app.aiBatchRunning, chatID)
		app.aiTurnMu.Unlock()
		return err
	}
	go app.runAIBatch(c, status, batch)
	return nil
}

func latestCandidatesForBatch(items []aichat.Candidate, batchID string) ([]aichat.Candidate, bool) {
	if len(items) == 0 || batchID == "" || items[0].BatchID != batchID {
		return nil, false
	}
	current := make([]aichat.Candidate, 0, len(items))
	for _, item := range items {
		if item.BatchID == batchID {
			current = append(current, item)
		}
	}
	return current, len(current) > 0
}

// runAIBatch downloads candidates one by one. The queue message tracks overall
// progress; each track keeps its own result message and playback actions.
func (app *BotApp) runAIBatch(c tb.Context, status *tb.Message, batch []aichat.Candidate) {
	_, chatID := aiScope(c)
	succeeded, alreadyOwned, alreadyProcessing, awaitingConfirmation, failed := 0, 0, 0, 0, 0
	processed := 0
	for _, item := range batch {
		if item.Owned {
			alreadyOwned++
			processed++
			continue
		}
		processed++
		_, _ = c.Bot().Edit(status, fmt.Sprintf("📦 正在处理《%s》\n进度：%d/%d", utils.EscapeHTML(utils.TruncateString(item.Name, 80)), processed, len(batch)), tb.ModeHTML)
		err := app.downloadCandidate(c, item)
		switch {
		case errors.Is(err, errDuplicateConfirmationPending):
			awaitingConfirmation++
		case errors.Is(err, errMusicDownloadAlreadyProcessing):
			alreadyProcessing++
		case err != nil:
			failed++
		default:
			succeeded++
		}
	}
	summary := fmt.Sprintf("📦 批量处理完成：成功入库 %d 首", succeeded)
	if alreadyOwned > 0 {
		summary += fmt.Sprintf("，已入库跳过 %d 首", alreadyOwned)
	}
	if alreadyProcessing > 0 {
		summary += fmt.Sprintf("，已有任务跳过 %d 首", alreadyProcessing)
	}
	if awaitingConfirmation > 0 {
		summary += fmt.Sprintf("，待确认重复项 %d 首", awaitingConfirmation)
	}
	if failed > 0 {
		summary += fmt.Sprintf("，失败 %d 首", failed)
	}
	_, _ = c.Bot().Edit(status, summary)
	app.aiTurnMu.Lock()
	delete(app.aiBatchRunning, chatID)
	app.aiTurnMu.Unlock()
}

// downloadCandidate runs one candidate through the shared download path. It is
// the same code the single-button flow uses, so duplicate checks cannot drift.
func (app *BotApp) downloadCandidate(c tb.Context, candidate aichat.Candidate) error {
	return app.downloadMusicCandidate(c, candidate, config.WithLiveTaskOverrides(app.cfg))
}

func (app *BotApp) downloadMusicCandidate(c tb.Context, candidate aichat.Candidate, taskConfig *config.Config) error {
	msg, err := c.Bot().Send(c.Chat(), fmt.Sprintf("⬇️ 开始下载《%s》", candidate.Name))
	if err != nil {
		return err
	}
	if app.musicDedupe == nil {
		_, _ = c.Bot().Edit(msg, "❌ 查重数据库不可用，已取消下载。")
		return errMusicDedupeUnavailable
	}
	link, executor := linkparser.ParseLinkWithConfig(taskConfig, candidate.URL)
	processor, ok := executor.(music.Processor)
	if link == "" || !ok {
		_, _ = c.Bot().Edit(msg, "❌ 这个候选链接当前无法作为音乐下载。")
		return errCandidateNotDownloadable
	}
	processor.Init(taskConfig)
	downloaded := false
	session := &dispatch.Session{
		Text:           candidate.URL,
		Context:        c,
		User:           c.Sender(),
		Bot:            c.Bot(),
		Msg:            msg,
		Link:           link,
		Start:          time.Now(),
		Cfg:            taskConfig,
		CandidateToken: candidate.Token,
		OnMusicDownloaded: func(songs []*music.SongInfo) {
			downloaded = len(songs) > 0
		},
		CreateMusicActionMarkup: app.musicActionMarkup,
		SetMusicActionMessages:  app.setMusicActionMessages,
	}
	if err := app.handleMusicWithDuplicateCheck(session, processor); err != nil {
		return err
	}
	if !downloaded {
		return errCandidateDownloadFailed
	}
	return nil
}

func (app *BotApp) startAIDownload(c tb.Context, candidate *aichat.Candidate) error {
	// Reuse the same duplicate check, confirmation and recording path as a
	// pasted link so the "已入库" badge can never disagree with real downloads.
	return app.downloadCandidate(c, *candidate)
}
