package bot

import (
	"fmt"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/netease"
	tb "gopkg.in/telebot.v4"
)

// assignmentReview is one acceptance card. It uses the production card renderer
// and buttons, but its callbacks never read or write the library.
type assignmentReview struct {
	token      string
	userID     int64
	chatID     int64
	messageID  int
	kind       string
	songIndex  int
	assignment pendingPlaylistAssignment
}

type assignmentReviewSpecimen struct {
	label      string
	token      string
	kind       string
	plain      string
	assignment pendingPlaylistAssignment
}

func (app *BotApp) CardReviewCommand(c tb.Context) error {
	if c.Chat() == nil || c.Chat().Type != tb.ChatPrivate || c.Sender() == nil {
		return c.Send("请在与机器人的私聊中验收。")
	}
	go app.sendAssignmentReview(c.Chat().ID, c.Sender().ID)
	return c.Send("开始发送整理歌单验收卡。这些按钮只改你聊天里的验收卡，不会修改曲库。")
}

func (app *BotApp) sendAssignmentReview(chatID, userID int64) {
	if app == nil || app.bot == nil {
		return
	}
	specimens := assignmentReviewSpecimens(app.assignmentReviewWebAppBase())
	for index, specimen := range specimens {
		label := fmt.Sprintf("验收 · 整理歌单 · %d/%d %s", index+1, len(specimens), specimen.label)
		_, _ = app.bot.Send(&tb.Chat{ID: chatID}, label)
		text, markup, preview := specimen.card()
		message, err := sendDiscoveryText(app.bot, chatID, text, markup, true, preview)
		if err != nil {
			_, _ = app.bot.Send(&tb.Chat{ID: chatID}, "这张验收卡没有发出去，后面的先停一下。")
			return
		}
		if specimen.token != "" && message != nil {
			app.storeAssignmentReview(assignmentReview{
				token: specimen.token, userID: userID, chatID: chatID, messageID: message.ID,
				kind: specimen.kind, assignment: specimen.assignment,
			})
		}
		time.Sleep(400 * time.Millisecond)
	}
}

func (specimen assignmentReviewSpecimen) card() (string, *tb.ReplyMarkup, string) {
	if specimen.plain != "" {
		return specimen.plain, &tb.ReplyMarkup{}, ""
	}
	return formatPlaylistAssignment(specimen.assignment), playlistAssignmentMarkup(specimen.assignment), playlistAssignmentCardPreviewURL(specimen.assignment)
}

func (app *BotApp) assignmentReviewWebAppBase() string {
	if app == nil || app.cfg == nil || app.cfg.PlaylistOrganizer == nil {
		return ""
	}
	return app.cfg.PlaylistOrganizer.WebAppURL
}

func reviewDemoSong(title string) unplaylistSong {
	cover := "https://p2.music.126.net/ZGffiDQZrGj5s_hnR1CNbg==/109951165566379710.jpg?param=500y500"
	return unplaylistSong{
		ID: "review-song", Title: title, Artist: "验收艺人", Album: "验收专辑", Year: 2004,
		Comment: netease.SongPageURL("186016", cover), RemainingCount: 4,
	}
}

func assignmentReviewSpecimens(webAppBase string) []assignmentReviewSpecimen {
	playlists := []config.PlaylistInfo{{Name: "验收甲"}, {Name: "验收乙"}}
	song := reviewDemoSong("验收歌曲")
	next := reviewDemoSong("下一首验收歌曲")
	choose := pendingPlaylistAssignment{
		token: "arv-choose", song: song, playlists: playlists, playlistAssist: true,
		webAppBaseURL: webAppBase, progressTotal: 4, handledSongIDs: map[string]struct{}{},
	}
	choose = reviewChooser(choose, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	confirm := choose
	confirm.token = "arv-confirm"
	confirm.selectionToken = ""
	confirm.webAppButtonURL = ""
	confirm.selectionComplete = true
	confirm.selectedPlaylists = []string{"验收甲"}
	readFailed := pendingPlaylistAssignment{
		token: "arv-read", retryNext: true, progressTotal: 4,
		statusNote: "❌ 读取待整理歌曲失败，请重试。",
	}
	writeFailed := confirm
	writeFailed.token = "arv-write"
	writeFailed.addedAny = true
	writeFailed.statusNote = "❌ 歌单更新或核验失败。确认可安全重试，不会重复添加。"
	auto := pendingPlaylistAssignment{
		token: "arv-auto", song: song, playlists: playlists, playlistAssist: true, autoAssign: true,
		aiSuggestedPlaylists: []string{"验收甲"}, progressTotal: 4, addedCount: 1,
	}
	manual := auto
	manual.token = "arv-manual"
	manual.aiSuggestedPlaylists = nil
	manual.webAppBaseURL = choose.webAppBaseURL
	manual = reviewChooser(manual, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	skipped := choose
	skipped.token = "arv-skip"
	skipped.song = next
	skipped.processedCount = 1
	skipped = reviewChooser(skipped, "cccccccccccccccccccccccccccccccc")
	moved := reviewChooser(choose, "dddddddddddddddddddddddddddddddd")
	moved.token = "arv-moved"
	return []assignmentReviewSpecimen{
		{label: "首次读取", plain: formatPlaylistAssignment(pendingPlaylistAssignment{progressTotal: 4})},
		{label: "AI 建议加载", token: "arv-loading", kind: "loading", assignment: pendingPlaylistAssignment{token: "arv-loading", song: song, playlistAssist: true, aiSuggestionLoading: true, progressTotal: 4}},
		{label: "重新整理", token: "arv-redo", kind: "redo", assignment: pendingPlaylistAssignment{token: "arv-redo", song: song, playlistAssist: true, aiSuggestionLoading: true, aiSuggestionManual: true, progressTotal: 4}},
		{label: "手动选歌单", token: "arv-choose", kind: "choose", assignment: choose},
		{label: "确认与重新选择", token: "arv-confirm", kind: "confirm", assignment: confirm},
		{label: "归档进度", plain: "⏳ 正在核对歌曲并更新所选歌单…"},
		{label: "跳过本首后的下一首", token: "arv-skip", kind: "skip", assignment: skipped},
		{label: "自动整理进度", token: "arv-auto", kind: "auto", assignment: auto},
		{label: "自动整理改为手动", token: "arv-manual", kind: "manual", assignment: manual},
		{label: "读取失败与重试", token: "arv-read", kind: "read", assignment: readFailed},
		{label: "写入失败与重试", token: "arv-write", kind: "write", assignment: writeFailed},
		{label: "无待处理", plain: playlistAssignmentSummary(pendingPlaylistAssignment{}, true)},
		{label: "整理完成", plain: playlistAssignmentSummary(pendingPlaylistAssignment{processedCount: 2, addedCount: 1, skippedCount: 1}, true)},
		{label: "主动结束", plain: playlistAssignmentSummary(pendingPlaylistAssignment{processedCount: 1, addedCount: 1}, false)},
		{label: "会话过期", plain: "⏱️ 整理会话已过期，请重新发送 /assign_playlist。"},
		{label: "旧卡已停用", plain: maintenanceMovedText("a")},
		{label: "重发后的最新卡片", token: "arv-moved", kind: "moved", assignment: moved},
	}
}

func reviewChooser(assignment pendingPlaylistAssignment, selectionToken string) pendingPlaylistAssignment {
	assignment.selectionToken = selectionToken
	assignment.webAppButtonURL = ""
	if assignment.webAppBaseURL == "" {
		return assignment
	}
	page, err := playlistAssignmentWebAppURL(assignment.webAppBaseURL, assignment, selectionToken)
	if err == nil {
		assignment.webAppButtonURL = page
	}
	return assignment
}

func (app *BotApp) storeAssignmentReview(review assignmentReview) {
	app.assignmentReviewMu.Lock()
	defer app.assignmentReviewMu.Unlock()
	if app.assignmentReviews == nil {
		app.assignmentReviews = map[string]assignmentReview{}
	}
	app.assignmentReviews[review.token] = review
}

func (app *BotApp) handleAssignmentReviewCallback(c tb.Context, action, token string, args []string) error {
	if c.Sender() == nil || c.Message() == nil {
		return c.Respond(&tb.CallbackResponse{Text: "验收按钮无效", ShowAlert: true})
	}
	app.assignmentReviewMu.Lock()
	review, ok := app.assignmentReviews[token]
	app.assignmentReviewMu.Unlock()
	if !ok || review.userID != c.Sender().ID || c.Message().ID != review.messageID {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已停用，请用聊天底部的最新卡片。", ShowAlert: true})
	}
	next := review.assignment
	var text string
	var markup *tb.ReplyMarkup
	var preview string
	switch action {
	case "more", "more_back":
		_ = c.Respond()
		next.actionsMore = action == "more"
		text, markup, preview = formatPlaylistAssignment(next), playlistAssignmentMarkup(next), playlistAssignmentCardPreviewURL(next)
		review.assignment = next
	case "add":
		_ = c.Respond(&tb.CallbackResponse{Text: "已确认，正在归档…"})
		_ = editDiscoveryText(c.Bot(), c.Message(), "⏳ 正在核对歌曲并更新所选歌单…", &tb.ReplyMarkup{}, true, "")
		time.Sleep(700 * time.Millisecond)
		done := next
		done.processedCount++
		done.addedCount++
		done.selectionComplete = false
		done.selectedPlaylists = nil
		done.song = reviewDemoSong("下一首验收歌曲")
		text, markup, preview = formatPlaylistAssignment(done), playlistAssignmentMarkup(done), playlistAssignmentCardPreviewURL(done)
		review.assignment = done
	case "reselect", "redo":
		_ = c.Respond()
		if action == "redo" {
			_ = editDiscoveryText(c.Bot(), c.Message(), formatPlaylistAssignment(pendingPlaylistAssignment{song: next.song, playlistAssist: true, aiSuggestionLoading: true, aiSuggestionManual: true, progressTotal: next.progressTotal}), &tb.ReplyMarkup{}, true, "")
			time.Sleep(700 * time.Millisecond)
		}
		next.selectionComplete = false
		next.selectedPlaylists = nil
		next.statusNote = ""
		next.addedAny = false
		text, markup, preview = formatPlaylistAssignment(next), playlistAssignmentMarkup(next), playlistAssignmentCardPreviewURL(next)
		review.assignment = next
	case "skip", "next":
		_ = c.Respond(&tb.CallbackResponse{Text: "已跳过当前歌曲"})
		next.song = reviewDemoSong("跳过后的歌曲")
		next.retryNext = false
		next.statusNote = ""
		next.skippedCount++
		text, markup, preview = formatPlaylistAssignment(next), playlistAssignmentMarkup(next), playlistAssignmentCardPreviewURL(next)
		review.assignment = next
	case "auto":
		_ = c.Respond()
		enable := len(args) < 3 || args[2] != "off"
		next.autoAssign = enable
		if enable {
			next.aiSuggestedPlaylists = []string{"验收甲"}
			next.selectionComplete = false
		}
		text, markup, preview = formatPlaylistAssignment(next), playlistAssignmentMarkup(next), playlistAssignmentCardPreviewURL(next)
		review.assignment = next
	case "stop":
		_ = c.Respond()
		text = playlistAssignmentSummary(next, false)
		markup = &tb.ReplyMarkup{}
	default:
		return c.Respond(&tb.CallbackResponse{Text: "未知整理操作", ShowAlert: true})
	}
	app.storeAssignmentReview(review)
	return editDiscoveryText(c.Bot(), c.Message(), text, markup, true, preview)
}

func (app *BotApp) acceptAssignmentReviewSelection(selectionToken string, selected []string, initData string) (bool, error) {
	if app == nil || selectionToken == "" {
		return false, nil
	}
	app.assignmentReviewMu.Lock()
	var found assignmentReview
	var ok bool
	for _, review := range app.assignmentReviews {
		if review.assignment.selectionToken == selectionToken {
			found, ok = review, true
			break
		}
	}
	app.assignmentReviewMu.Unlock()
	if !ok {
		return false, nil
	}
	if app.cfg == nil || app.cfg.Telegram == nil {
		return true, fmt.Errorf("Telegram 配置不可用")
	}
	if err := validateTelegramWebAppInitData(initData, app.cfg.Telegram.BotToken, found.userID, time.Now()); err != nil {
		return true, err
	}
	names, err := normalizePlaylistSelection(selected, found.assignment.playlists)
	if err != nil {
		return true, err
	}
	found.assignment.selectionComplete = true
	found.assignment.selectedPlaylists = names
	found.assignment.statusNote = ""
	app.storeAssignmentReview(found)
	if found.messageID != 0 && app.bot != nil {
		message := &tb.Message{ID: found.messageID, Chat: &tb.Chat{ID: found.chatID}}
		_ = editDiscoveryText(app.bot, message, formatPlaylistAssignment(found.assignment), playlistAssignmentMarkup(found.assignment), true, playlistAssignmentCardPreviewURL(found.assignment))
	}
	return true, nil
}
