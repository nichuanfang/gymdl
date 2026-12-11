package bot

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
	"github.com/nichuanfang/gymdl/utils"
	"go.uber.org/zap"
	tb "gopkg.in/telebot.v4"
)

type playlistReviewStage int

const (
	playlistReviewList playlistReviewStage = iota
	playlistReviewTheme
	playlistReviewResults
	playlistReviewDone
)

type playlistReviewSession struct {
	live       bool
	stage      playlistReviewStage
	playlists  []playlistcatalog.Playlist
	target     playlistcatalog.Playlist
	snapshot   playlistReviewSnapshot
	theme      string
	editing    bool
	page       int
	addTab     bool
	report     playlistReviewReport
	removeNext int
	addNext    int
	removed    int
	added      int
	notice     string
}

const playlistReviewListPageSize = 8

func (app *BotApp) handlePlaylistReviewCallback(c tb.Context, session pendingAIPlaylistSession, args []string) error {
	review := session.review
	if args[0] == "r_open" && len(args) == 2 && aiPlaylistOperationMenu(session) && !session.confirmingDelete {
		review = &playlistReviewSession{
			stage: playlistReviewTheme, live: true,
			target: playlistcatalog.Playlist{ID: session.target.ID, Name: session.target.Name, Desc: playlistTheme(session.target)},
		}
		return app.runPlaylistReviewCallback(c, session, review, "正在读取歌单主题和曲目…", app.loadPlaylistReviewTarget)
	}
	if args[0] == "r_open" && len(args) == 2 && review == nil && session.target.ID == "" && !session.creating {
		review = &playlistReviewSession{stage: playlistReviewList}
		return app.runPlaylistReviewCallback(c, session, review, "正在读取普通歌单…", app.loadPlaylistReviewList)
	}
	if review == nil || len(args) < 3 || len(args) > 4 || args[2] != strconv.FormatUint(session.reviewRevision, 36) {
		return c.Respond(&tb.CallbackResponse{Text: "卡片已更新，请使用当前按钮。"})
	}
	var index int
	if len(args) == 4 {
		var err error
		index, err = strconv.Atoi(args[3])
		if err != nil || index < 0 {
			return c.Respond(&tb.CallbackResponse{Text: "无效的选项"})
		}
	}
	switch args[0] {
	case "r_cancel":
		if len(args) == 3 && app.cancelPlaylistReview(session) {
			_ = c.Respond(&tb.CallbackResponse{Text: "已结束检查"})
			text := "已结束普通歌单检查。"
			if session.managing {
				text = playlistReviewEndText(review)
			}
			return c.Edit(text, &tb.ReplyMarkup{})
		}
	case "r_home":
		if len(args) == 3 {
			return app.showPlaylistReview(c, session, nil, "已返回")
		}
	case "r_ls":
		if len(args) == 3 && !session.managing {
			return app.runPlaylistReviewCallback(c, session, &playlistReviewSession{}, "正在读取普通歌单…", app.loadPlaylistReviewList)
		}
	case "r_pick":
		if len(args) == 4 && review.stage == playlistReviewList && index < len(review.playlists) && index/playlistReviewListPageSize == review.page {
			next := &playlistReviewSession{stage: playlistReviewTheme, target: review.playlists[index]}
			return app.runPlaylistReviewCallback(c, session, next, "正在读取歌单主题和曲目…", app.loadPlaylistReviewTarget)
		}
	case "r_theme":
		if len(args) == 3 && review.stage == playlistReviewTheme && strings.TrimSpace(review.target.Desc) == "" {
			review.editing = true
			review.notice = ""
			return app.showPlaylistReview(c, session, review, "请填写主题")
		}
	case "r_scan":
		if len(args) == 3 && review.stage == playlistReviewTheme && review.theme != "" && !review.editing {
			progress := "正在检查现有曲目并检索补歌…"
			if session.managing {
				progress = "正在体检现有曲目…"
			}
			return app.runPlaylistReviewCallback(c, session, review, progress, app.generatePlaylistReview)
		}
	case "r_redo":
		if len(args) == 3 && review.target.ID != "" && review.stage != playlistReviewList {
			next := &playlistReviewSession{stage: playlistReviewTheme, target: review.target, live: review.live}
			if strings.TrimSpace(next.target.Desc) == "" {
				next.theme = review.theme
			}
			return app.runPlaylistReviewCallback(c, session, next, "正在重新读取歌单…", app.loadPlaylistReviewTarget)
		}
	case "r_remove", "r_add":
		if len(args) == 3 && review.stage == playlistReviewResults {
			addTab := args[0] == "r_add"
			if addTab && review.addNext < len(review.report.add) || !addTab && review.removeNext < len(review.report.remove) {
				review.addTab = addTab
				review.notice = ""
				return app.showPlaylistReview(c, session, review, "已切换")
			}
		}
	case "r_page":
		if len(args) == 4 && review.stage == playlistReviewList && index < review.listPages() {
			review.page = index
			return app.showPlaylistReview(c, session, review, "已翻页")
		}
	case "r_skip":
		if _, ok := review.currentSuggestion(); len(args) == 3 && review.stage == playlistReviewResults && ok {
			review.advance()
			return app.showPlaylistReview(c, session, review, "已跳过")
		}
	case "r_apply":
		if _, ok := review.currentSuggestion(); len(args) == 3 && review.stage == playlistReviewResults && !review.snapshot.readOnly() && ok {
			return app.runPlaylistReviewCallback(c, session, review, "正在更新歌单…", app.commitPlaylistReview)
		}
	}
	return c.Respond(&tb.CallbackResponse{Text: "当前步骤无法执行此操作。"})
}

func (app *BotApp) cancelPlaylistReview(previous pendingAIPlaylistSession) bool {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	current, ok := app.aiPlaylistSessions[previous.token]
	if !ok || current.processing || current.message != previous.message || current.reviewRevision != previous.reviewRevision {
		return false
	}
	delete(app.aiPlaylistSessions, previous.token)
	delete(app.aiPlaylistSessionByChat, current.chatID)
	return true
}

func (app *BotApp) updatePlaylistReview(previous pendingAIPlaylistSession, review *playlistReviewSession, processing bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.purgeAIPlaylistSessionsLocked(time.Now())
	current, ok := app.aiPlaylistSessions[previous.token]
	if !ok || current.processing != previous.processing || current.reviewRevision != previous.reviewRevision ||
		current.review == nil && (current.creating || current.target.ID != "" &&
			!(current.managing && review != nil && review.live && review.target.ID == current.target.ID)) ||
		current.message != previous.message {
		return pendingAIPlaylistSession{}, false
	}
	if review == nil && current.managing && current.review != nil {
		current.operation = ""
		current.awaitingInput = false
		current.notice = ""
		if current.review.removed+current.review.added > 0 {
			current.savedPreviews = nil
			current.target.SongCount = len(current.review.snapshot.Tracks)
			for index := range current.playlists {
				if current.playlists[index].ID == current.target.ID {
					current.playlists[index] = current.target
				}
			}
		}
	}
	current.review = review
	current.reviewRevision++
	current.processing = processing
	current.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[current.token] = cloneAIPlaylistSession(current)
	return current, true
}

func (app *BotApp) showPlaylistReview(c tb.Context, session pendingAIPlaylistSession, review *playlistReviewSession, toast string) error {
	updated, ok := app.updatePlaylistReview(session, review, false)
	if !ok {
		return c.Respond(&tb.CallbackResponse{Text: "卡片已更新，请使用当前按钮。"})
	}
	if strings.TrimSpace(toast) == "" {
		toast = "已更新"
	}
	_ = c.Respond(&tb.CallbackResponse{Text: toast})
	return app.renderPlaylistReview(c, updated)
}

func (app *BotApp) renderPlaylistReview(c tb.Context, session pendingAIPlaylistSession) error {
	text, options := aiPlaylistSessionCard(session)
	err := c.Edit(text, options...)
	if err != nil && !telegramMessageUnchanged(err) {
		return c.Send("卡片暂时无法更新，重新发送 /ai_playlist 可继续。")
	}
	return nil
}

func (app *BotApp) handlePlaylistReviewText(c tb.Context, session pendingAIPlaylistSession, request string) error {
	review := session.review
	if review.stage != playlistReviewTheme || !review.editing {
		return c.Send("请用歌单检查卡片上的按钮继续。")
	}
	if len([]rune(request)) > 200 {
		return c.Send("主题最多 200 字，请精简后再发送。")
	}
	review.theme = request
	review.editing = false
	review.notice = ""
	updated, ok := app.updatePlaylistReview(session, review, false)
	if !ok {
		return c.Send("卡片已更新，请使用当前歌单检查卡片。")
	}
	if !app.editAIPlaylistSessionCard(updated) {
		return c.Send("卡片暂时无法更新，重新发送 /ai_playlist 可继续。")
	}
	return nil
}

func (app *BotApp) runPlaylistReviewCallback(c tb.Context, session pendingAIPlaylistSession, review *playlistReviewSession, progress string, work func(context.Context, *playlistReviewSession)) error {
	claimed, ok := app.updatePlaylistReview(session, review, true)
	if !ok {
		return c.Respond(&tb.CallbackResponse{Text: "卡片已更新，请使用当前按钮。"})
	}
	if !app.beginAIPlaylistRun(claimed.chatID) {
		restored, ok := app.updatePlaylistReview(claimed, session.review, false)
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "另一项歌单维护正在运行。"})
		}
		_ = app.renderPlaylistReview(c, restored)
		return c.Respond(&tb.CallbackResponse{Text: "另一项歌单维护正在运行，请稍后再试。"})
	}
	_ = c.Respond(&tb.CallbackResponse{Text: progress})
	if err := c.Edit(progress, &tb.ReplyMarkup{}); err != nil && !telegramMessageUnchanged(err) {
		app.finishAIPlaylistRun(claimed.chatID)
		_, _ = app.updatePlaylistReview(claimed, session.review, false)
		return c.Send("卡片暂时无法更新，重新发送 /ai_playlist 可继续。")
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), aiPlaylistRunTimeout)
		work(ctx, review)
		cancel()
		app.finishAIPlaylistRun(claimed.chatID)
		updated, ok := app.updatePlaylistReview(claimed, review, false)
		if ok && !app.editAIPlaylistSessionCard(updated) {
			note := "卡片暂时无法更新，重新发送 /ai_playlist 可继续。"
			if updated.review.stage == playlistReviewDone {
				note = updated.review.notice + "\n" + note
			}
			app.notifyAIPlaylistEditFailed(updated, note)
		}
	}()
	return nil
}

func (app *BotApp) loadPlaylistReviewList(ctx context.Context, review *playlistReviewSession) {
	if app.playlistCatalog == nil {
		review.notice = "歌单库暂不可用，请稍后重试。"
		return
	}
	synced, err := app.playlistCatalog.Synced(ctx)
	if err != nil {
		review.notice = "读取歌单同步状态失败，请稍后重试。"
		return
	}
	if !synced {
		review.notice = "请先在 /playlist_desc 同步歌单。"
		return
	}
	review.playlists, err = app.playlistCatalog.Active(ctx)
	if err != nil {
		review.notice = "读取普通歌单失败，请稍后重试。"
	} else if len(review.playlists) == 0 {
		review.notice = "当前没有可检查的普通歌单。"
	}
}

func (app *BotApp) currentPlaylistReviewTarget(ctx context.Context, id string, live ...bool) (playlistcatalog.Playlist, bool, error) {
	target, _, exists, err := app.currentPlaylistReviewTargetWithMetadata(ctx, id, len(live) > 0 && live[0])
	return target, exists, err
}

func (app *BotApp) currentPlaylistReviewTargetWithMetadata(ctx context.Context, id string, live bool) (playlistcatalog.Playlist, *navidromeAPIPlaylist, bool, error) {
	if live {
		service, err := newPlaylistOrganizerService(app.cfg.PlaylistOrganizer)
		if err != nil {
			return playlistcatalog.Playlist{}, nil, false, err
		}
		meta, err := service.getNavidromePlaylistByID(ctx, id)
		if err != nil {
			return playlistcatalog.Playlist{}, nil, false, err
		}
		targets := []aiPlaylist{aiPlaylistFromAPI(meta)}
		if err := applyPlaylistThemes(ctx, app.playlistCatalog, targets); err != nil {
			return playlistcatalog.Playlist{}, nil, false, err
		}
		return playlistcatalog.Playlist{ID: meta.ID, Name: meta.Name, Desc: playlistTheme(targets[0])}, &meta, manageablePlaylistName(meta.Name), nil
	}
	rows, err := app.playlistCatalog.Active(ctx)
	if err != nil {
		return playlistcatalog.Playlist{}, nil, false, err
	}
	for _, row := range rows {
		if row.ID == id {
			return row, nil, true, nil
		}
	}
	return playlistcatalog.Playlist{}, nil, false, nil
}

func (app *BotApp) loadPlaylistReviewTarget(ctx context.Context, review *playlistReviewSession) {
	target, meta, exists, err := app.currentPlaylistReviewTargetWithMetadata(ctx, review.target.ID, review.live)
	if err != nil || !exists {
		review.stage = playlistReviewDone
		review.notice = "歌单已不可用，请同步歌单后重试。"
		return
	}
	review.target = target
	service, err := app.openAIPlaylistService()
	if err != nil {
		review.stage = playlistReviewDone
		review.notice = "AI 歌单服务暂不可用，请稍后重试。"
		return
	}
	defer service.close()
	if meta != nil {
		review.snapshot, err = service.organizer.readPlaylistReviewSnapshotWithMetadata(ctx, target, *meta, true)
	} else {
		review.snapshot, err = service.organizer.readPlaylistReviewSnapshot(ctx, target)
	}
	if err != nil {
		review.stage = playlistReviewDone
		review.notice = "读取歌单失败，请确认 Navidrome 中的歌单后重试。"
		return
	}
	if review.live && review.theme != "" {
		// An explicit user request takes precedence over the stored comment.
	} else if theme := strings.TrimSpace(target.Desc); theme != "" {
		review.theme = theme
	} else if review.theme == "" {
		review.theme, err = service.inferPlaylistReviewTheme(ctx, target.Name, review.snapshot)
		if err != nil {
			review.notice = "暂时无法推断主题。"
		}
		review.editing = review.theme == ""
	}
}

func (app *BotApp) generatePlaylistReview(ctx context.Context, review *playlistReviewSession) {
	service, err := app.openAIPlaylistService()
	if err != nil {
		review.notice = "AI 歌单服务暂不可用，请稍后重试。"
		return
	}
	defer service.close()
	if review.live {
		review.report = service.checkPlaylistReview(ctx, review.theme, review.snapshot)
		review.stage = playlistReviewResults
		review.addTab = false
		review.notice = ""
		return
	}
	type recommendations struct {
		songs []playlistReviewSuggestion
		err   error
	}
	results := make(chan recommendations, 1)
	go func() {
		songs, err := service.recommendPlaylistReview(ctx, review.theme, review.snapshot)
		results <- recommendations{songs, err}
	}()
	report := service.checkPlaylistReview(ctx, review.theme, review.snapshot)
	add := <-results
	report.add, report.addFailed = add.songs, add.err != nil
	review.stage = playlistReviewResults
	review.report = report
	review.addTab = len(report.remove) == 0
	review.notice = ""
}

func (app *BotApp) commitPlaylistReview(ctx context.Context, review *playlistReviewSession) {
	song, ok := review.currentSuggestion()
	if !ok {
		return
	}
	target, exists, err := app.currentPlaylistReviewTarget(ctx, review.target.ID, review.live)
	if err != nil {
		review.notice = "读取歌单描述失败，请稍后重试。"
		return
	}
	if !exists || target.Name != review.target.Name || target.Desc != review.target.Desc {
		review.stage = playlistReviewDone
		review.notice = "歌单或描述在预览后发生变化，请重新预览。"
		return
	}
	organizer, err := newPlaylistOrganizerService(app.cfg.PlaylistOrganizer)
	if err != nil {
		review.notice = "Navidrome 暂不可用，请稍后重试。"
		return
	}
	var remove, add []playlistReviewSuggestion
	if review.addTab {
		add = []playlistReviewSuggestion{song}
	} else {
		remove = []playlistReviewSuggestion{song}
	}
	change := buildPlaylistReviewChange(review.snapshot, remove, add)
	verified, status, err := organizer.applyPlaylistReview(ctx, target, change)
	if err != nil && logger != nil {
		logger.Warn("Apply playlist review", zap.String("playlist_id", target.ID), zap.Int("status", int(status)))
	}
	switch status {
	case playlistReviewApplied:
		review.snapshot = verified
		applied := "✓ 已加入上一首"
		if review.addTab {
			review.added++
		} else {
			review.removed++
			applied = "✓ 已移出上一首"
		}
		review.advance()
		if review.stage == playlistReviewResults {
			review.notice = applied
		}
	case playlistReviewChanged:
		review.stage = playlistReviewDone
		review.notice = err.Error() + "。"
	case playlistReviewRetry:
		review.notice = "暂时无法核对歌单或曲目，请稍后重试。"
	case playlistReviewUnverified:
		review.stage = playlistReviewDone
		review.notice = "暂时无法确认写入结果。请重新预览当前歌单后再决定是否调整。"
	}
}

func (review *playlistReviewSession) suggestions() ([]playlistReviewSuggestion, int) {
	if review.addTab {
		return review.report.add, review.addNext
	}
	return review.report.remove, review.removeNext
}

func (review *playlistReviewSession) currentSuggestion() (playlistReviewSuggestion, bool) {
	songs, next := review.suggestions()
	if next >= len(songs) {
		return playlistReviewSuggestion{}, false
	}
	return songs[next], true
}

func (review *playlistReviewSession) advance() {
	if review.addTab {
		review.addNext++
	} else {
		review.removeNext++
	}
	review.notice = ""
	if _, ok := review.currentSuggestion(); ok {
		return
	}
	review.addTab = !review.addTab
	if _, ok := review.currentSuggestion(); !ok {
		review.stage = playlistReviewDone
		review.notice = "建议已全部处理。"
	}
}

func (review *playlistReviewSession) listPages() int {
	return (len(review.playlists) + playlistReviewListPageSize - 1) / playlistReviewListPageSize
}

func formatPlaylistReview(session pendingAIPlaylistSession) (string, *tb.ReplyMarkup) {
	review := session.review
	markup := &tb.ReplyMarkup{}
	button := func(label, action string, args ...string) tb.Btn {
		data := append([]string{action, session.token, strconv.FormatUint(session.reviewRevision, 36)}, args...)
		return markup.Data(label, aiPlaylistCallbackUnique, data...)
	}
	var text strings.Builder
	var rows []tb.Row
	heading := "检查普通歌单"
	if review.target.ID != "" {
		heading = aiPlaylistDisplayValue(review.target.Name, 65)
	}
	if session.managing {
		heading = "歌单体检 · " + heading
	}
	fmt.Fprintf(&text, "🎵 <b>%s</b>", utils.EscapeHTML(heading))
	switch review.stage {
	case playlistReviewList:
		if len(review.playlists) > 0 {
			fmt.Fprintf(&text, "\n选择要检查的歌单 · 共 %d 张", len(review.playlists))
		}
	case playlistReviewTheme:
		fmt.Fprintf(&text, "\n检查主题 · %d 首", len(review.snapshot.Tracks))
	case playlistReviewDone:
		text.WriteString("\n歌单检查结果")
	}
	if review.stage == playlistReviewDone && review.removeNext+review.addNext > 0 {
		fmt.Fprintf(&text, "\n已移出 %d 首 · 已加入 %d 首", review.removed, review.added)
	}
	if review.notice != "" {
		fmt.Fprintf(&text, "\n\n%s", utils.EscapeHTML(review.notice))
	}
	if review.stage != playlistReviewDone {
		if review.snapshot.managed {
			text.WriteString("\n🔒 Navidrome 管理 · 仅供预览")
		} else if review.snapshot.incomplete {
			text.WriteString("\n🔒 曲目读取不完整 · 仅供预览")
		}
	}
	switch review.stage {
	case playlistReviewList:
		start := review.page * playlistReviewListPageSize
		for i := start; i < min(start+playlistReviewListPageSize, len(review.playlists)); i++ {
			rows = append(rows, markup.Row(button(playlistDescButtonLabel(review.playlists[i]), "r_pick", strconv.Itoa(i))))
		}
		if len(review.playlists) == 0 {
			rows = append(rows, markup.Row(button("刷新列表", "r_ls")))
		}
	case playlistReviewTheme:
		if review.theme != "" {
			label := "建议主题"
			if review.target.Desc != "" {
				label = "歌单描述"
			}
			fmt.Fprintf(&text, "\n\n<b>%s</b>\n<blockquote>%s</blockquote>", label, utils.EscapeHTML(aiPlaylistDisplayValue(review.theme, 200)))
		}
		if review.editing {
			text.WriteString("\n\n发送检查主题。")
		} else {
			label := "开始检查"
			if review.target.Desc == "" {
				label = "按这个主题检查"
			}
			row := markup.Row(button("▶ "+label, "r_scan"))
			if review.target.Desc == "" {
				row = append(row, button("改主题", "r_theme"))
			}
			rows = append(rows, row)
		}
	case playlistReviewResults:
		report := review.report
		if song, ok := review.currentSuggestion(); ok {
			songs, next := review.suggestions()
			label, apply, skip := "建议移出", "移出歌单", "保留"
			if review.addTab {
				label, apply, skip = "建议加入", "加入歌单", "跳过"
			}
			fmt.Fprintf(&text, "\n\n%s · %d/%d\n%s\n<blockquote>%s</blockquote>", label, next+1, len(songs), playlistReviewTrackLabel(song), utils.EscapeHTML(song.reason))
			if session.managing {
				if link := aiPlaylistSongURL(session, aiPlaylistCandidate{ID: song.ID, Title: song.Title, Artist: song.Artist}); link != "" {
					rows = append(rows, markup.Row(markup.URL("试听这首歌", link)))
				}
			}
			if review.snapshot.readOnly() {
				rows = append(rows, markup.Row(button("继续 →", "r_skip")))
			} else {
				rows = append(rows, markup.Row(button(apply, "r_apply"), button(skip, "r_skip")))
			}
			if remaining := len(report.add) - review.addNext; !review.addTab && remaining > 0 {
				rows = append(rows, markup.Row(button(fmt.Sprintf("查看待加入 · %d", remaining), "r_add")))
			}
			if remaining := len(report.remove) - review.removeNext; review.addTab && remaining > 0 {
				rows = append(rows, markup.Row(button(fmt.Sprintf("查看待移出 · %d", remaining), "r_remove")))
			}
		} else {
			fmt.Fprintf(&text, "\n\n已检查 %d / %d 首\n这次没有建议。", report.checked, len(review.snapshot.Tracks))
		}
	}
	if review.stage == playlistReviewResults || review.stage == playlistReviewDone {
		if report := review.report; report.checkFailed || report.addFailed || report.insufficient > 0 {
			text.WriteByte('\n')
			if report.checkFailed {
				fmt.Fprintf(&text, "\n%d 首暂未完成检查", report.unreviewed)
			}
			if report.insufficient > 0 {
				fmt.Fprintf(&text, "\n%d 首资料不足", report.insufficient)
			}
			if report.addFailed {
				text.WriteString("\n补歌检索暂不可用。")
			}
		}
	}
	if pages := review.listPages(); review.stage == playlistReviewList && pages > 1 {
		fmt.Fprintf(&text, "\n\n第 %d / %d 页", review.page+1, pages)
		var row tb.Row
		if review.page > 0 {
			row = append(row, button("← 上一页", "r_page", strconv.Itoa(review.page-1)))
		}
		if review.page+1 < pages {
			row = append(row, button("下一页 →", "r_page", strconv.Itoa(review.page+1)))
		}
		rows = append(rows, row)
	}
	if session.managing {
		row := markup.Row(button("返回歌单菜单", "r_home"))
		if review.stage == playlistReviewResults || review.stage == playlistReviewDone {
			row = append(row, button("↻ 重新体检", "r_redo"))
		}
		rows = append(rows, row, markup.Row(button("结束体检", "r_cancel")))
		markup.Inline(rows...)
		return text.String(), markup
	}
	switch review.stage {
	case playlistReviewList:
		rows = append(rows, markup.Row(button("返回 AI 歌单", "r_home"), button("取消", "r_cancel")))
	default:
		row := markup.Row(button("‹ 歌单列表", "r_ls"))
		if review.stage == playlistReviewResults || review.stage == playlistReviewDone {
			row = append(row, button("↻ 重新检查", "r_redo"))
		}
		rows = append(rows, row)
	}
	markup.Inline(rows...)
	return text.String(), markup
}

func playlistReviewTrackLabel(song playlistReviewSuggestion) string {
	title := "<b>" + utils.EscapeHTML(displaySongValue(aiPlaylistDisplayValue(song.Title, 45))) + "</b>"
	if artist := aiPlaylistDisplayValue(song.Artist, 30); artist != "" {
		title += " · " + utils.EscapeHTML(artist)
	}
	return title
}
