package bot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tb "gopkg.in/telebot.v4"
)

func formatAIPlaylistSelection(session pendingAIPlaylistSession) string {
	var text strings.Builder
	if session.selectionReview {
		text.WriteString("已选歌曲")
		if len(session.selectedIDs) == 0 {
			text.WriteString("\n\n还没有加入歌曲。")
		} else {
			for index, id := range session.selectedIDs {
				candidate := findAIPlaylistCandidate(session.draft.Candidates, id)
				if index < len(session.selectedSongs) {
					candidate = session.selectedSongs[index]
				}
				fmt.Fprintf(&text, "\n%d. %s", index+1, aiPlaylistDisplayValue(candidate.Title, 80))
				if artist := aiPlaylistDisplayValue(candidate.Artist, 80); artist != "" {
					text.WriteString(" · ")
					text.WriteString(artist)
				}
			}
		}
		text.WriteString("\n\n点歌曲可移除，或返回继续选歌。")
		return text.String()
	}
	text.WriteString("逐首选歌")
	item, candidate, _, ok := aiPlaylistSelectionCandidate(session)
	if ok {
		text.WriteString("\n\n")
		text.WriteString(aiPlaylistDisplayValue(candidate.Title, 100))
		if artist := aiPlaylistDisplayValue(candidate.Artist, 100); artist != "" {
			text.WriteString("\n")
			text.WriteString(artist)
		}
		if album := aiPlaylistDisplayValue(candidate.Album, 100); album != "" {
			text.WriteString(" · ")
			text.WriteString(album)
		}
		if reason := aiPlaylistDisplayValue(item.Reason, 180); reason != "" {
			text.WriteString("\n\n")
			text.WriteString(reason)
		}
	} else {
		text.WriteString("\n\n暂无更多匹配歌曲。")
	}
	fmt.Fprintf(&text, "\n\n已选 %d 首 · 已跳过 %d 首", len(session.selectedIDs), len(session.skippedIDs))
	if session.notice != "" {
		text.WriteString("\n\n")
		text.WriteString(aiPlaylistDisplayValue(session.notice, 180))
	}
	return text.String()
}

func containsPlaylistID(ids []string, id string) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func selectionCurrentIndex(session pendingAIPlaylistSession) int {
	if session.draft == nil {
		return -1
	}
	for index := max(0, session.selectionIndex); index < len(session.draft.Plan.Playlist); index++ {
		id := session.draft.Plan.Playlist[index].ID
		if !containsPlaylistID(session.selectedIDs, id) && !containsPlaylistID(session.skippedIDs, id) {
			return index
		}
	}
	return -1
}

func (app *BotApp) applyAIPlaylistSelection(token, action string, index int, batches ...uint64) (pendingAIPlaylistSession, bool, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	app.ensureAIPlaylistSessionMapsLocked()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || !session.selectionMode || session.draft == nil {
		return pendingAIPlaylistSession{}, false, false
	}
	if len(batches) > 0 && session.selectionBatch != batches[0] {
		return pendingAIPlaylistSession{}, false, false
	}
	current := selectionCurrentIndex(session)
	if current < 0 || current != index || index >= len(session.draft.Plan.Playlist) {
		return pendingAIPlaylistSession{}, false, false
	}
	id := session.draft.Plan.Playlist[index].ID
	switch action {
	case "select_add":
		session.selectedIDs = append(session.selectedIDs, id)
		session.selectedItems = append(session.selectedItems, session.draft.Plan.Playlist[index])
		session.selectedSongs = append(session.selectedSongs, findAIPlaylistCandidate(session.draft.Candidates, id))
	case "select_skip":
		session.skippedIDs = append(session.skippedIDs, id)
	default:
		return pendingAIPlaylistSession{}, false, false
	}
	session.selectionIndex = index + 1
	if !containsPlaylistID(session.excludedIDs, id) {
		session.excludedIDs = append(session.excludedIDs, id)
	}
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	current = selectionCurrentIndex(session)
	exhausted := current < 0
	if !exhausted {
		session.selectionIndex = current
	}
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), exhausted, true
}

func (app *BotApp) setAIPlaylistSelectionReview(token string, review bool) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || !session.selectionMode || session.draft == nil {
		return pendingAIPlaylistSession{}, false
	}
	session.selectionReview = review
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) removeAIPlaylistSelection(token string, index int) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || !session.selectionMode || !session.selectionReview || index < 0 || index >= len(session.selectedIDs) {
		return pendingAIPlaylistSession{}, false
	}
	session.selectedIDs = append(session.selectedIDs[:index], session.selectedIDs[index+1:]...)
	if index < len(session.selectedItems) {
		session.selectedItems = append(session.selectedItems[:index], session.selectedItems[index+1:]...)
	}
	if index < len(session.selectedSongs) {
		session.selectedSongs = append(session.selectedSongs[:index], session.selectedSongs[index+1:]...)
	}
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func (app *BotApp) finishAIPlaylistSelection(token string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	session, ok := app.aiPlaylistSessions[token]
	if !ok || session.processing || !session.selectionMode || len(session.selectedIDs) == 0 || session.draft == nil {
		return pendingAIPlaylistSession{}, false
	}
	filtered := append([]aiPlaylistPlanItem(nil), session.selectedItems...)
	if len(filtered) == 0 {
		selected := make(map[string]struct{}, len(session.selectedIDs))
		for _, id := range session.selectedIDs {
			selected[id] = struct{}{}
		}
		for _, item := range session.draft.Plan.Playlist {
			if _, keep := selected[item.ID]; keep {
				filtered = append(filtered, item)
			}
		}
	}
	if len(filtered) == 0 {
		return pendingAIPlaylistSession{}, false
	}
	session.draft.Plan.Playlist = filtered
	if len(session.selectedSongs) > 0 {
		session.draft.Candidates = append([]aiPlaylistCandidate(nil), session.selectedSongs...)
	}
	session.selectionMode = false
	session.selectionReview = false
	session.selectionIndex = 0
	session.skippedIDs = nil
	session.notice = "已保留你加入的 " + strconv.Itoa(len(filtered)) + " 首歌。"
	session.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[token] = cloneAIPlaylistSession(session)
	return cloneAIPlaylistSession(session), true
}

func aiPlaylistSelectionEnabled(session pendingAIPlaylistSession) bool {
	return session.draft != nil && session.selectionMode && session.operation != playlistReorder
}

func aiPlaylistSelectionCandidate(session pendingAIPlaylistSession) (aiPlaylistPlanItem, aiPlaylistCandidate, int, bool) {
	index := selectionCurrentIndex(session)
	if index < 0 || session.draft == nil || index >= len(session.draft.Plan.Playlist) {
		return aiPlaylistPlanItem{}, aiPlaylistCandidate{}, -1, false
	}
	item := session.draft.Plan.Playlist[index]
	return item, findAIPlaylistCandidate(session.draft.Candidates, item.ID), index, true
}

func aiPlaylistSelectionMarkup(markup *tb.ReplyMarkup, session pendingAIPlaylistSession) *tb.ReplyMarkup {
	rows := make([]tb.Row, 0, len(session.selectedIDs)+3)
	if session.selectionReview {
		for index, id := range session.selectedIDs {
			candidate := findAIPlaylistCandidate(session.draft.Candidates, id)
			if index < len(session.selectedSongs) {
				candidate = session.selectedSongs[index]
			}
			rows = append(rows, markup.Row(markup.Data("移除 · "+aiPlaylistDisplayValue(candidate.Title, 24), aiPlaylistCallbackUnique, "selection_remove", session.token, strconv.Itoa(index), strconv.Itoa(len(session.selectedIDs)))))
		}
		rows = append(rows, markup.Row(markup.Data("返回当前候选", aiPlaylistCallbackUnique, "selection_back", session.token)))
		markup.Inline(rows...)
		return markup
	}
	item, candidate, index, ok := aiPlaylistSelectionCandidate(session)
	if ok {
		_ = item
		rows = append(rows,
			markup.Row(markup.Data("加入", aiPlaylistCallbackUnique, "select_add", session.token, strconv.FormatUint(session.selectionBatch, 10), strconv.Itoa(index)), markup.Data("跳过", aiPlaylistCallbackUnique, "select_skip", session.token, strconv.FormatUint(session.selectionBatch, 10), strconv.Itoa(index))),
		)
	}
	rows = append(rows,
		markup.Row(markup.Data("已选 "+strconv.Itoa(len(session.selectedIDs))+" 首", aiPlaylistCallbackUnique, "selection_review", session.token), markup.Data("完成选歌", aiPlaylistCallbackUnique, "selection_finish", session.token)),
		markup.Row(markup.Data("取消", aiPlaylistCallbackUnique, "cancel", session.token)),
	)
	_ = candidate
	markup.Inline(rows...)
	return markup
}
