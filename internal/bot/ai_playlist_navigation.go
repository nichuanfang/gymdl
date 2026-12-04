package bot

import (
	"encoding/json"
	"fmt"
	"time"

	tb "gopkg.in/telebot.v4"
)

var aiPlaylistOrderPresets = []aiPlaylistPreset{
	{ID: "artist", Label: "按艺人排序", Text: "按艺人排序"},
	{ID: "year", Label: "年份从早到晚", Text: "按年份从早到晚排序"},
	{ID: "flow", Label: "听感由舒缓到有活力", Text: "按听感由舒缓到有活力排序"},
}

// aiPlaylistOrderUndo keeps the track order before the last reorder so the
// completion card can offer a single-step undo.
type aiPlaylistOrderUndo struct {
	PlaylistID   string
	PlaylistName string
	PreviousIDs  []string
	AppliedIDs   []string
}

type aiPlaylistSavedPreview struct {
	draft          *aiPlaylistDraft
	request        string
	requestedCount int
	excludedIDs    []string
	previewDetails bool
	previewPage    int
}

func saveAIPlaylistPreview(session pendingAIPlaylistSession) aiPlaylistSavedPreview {
	return aiPlaylistSavedPreview{
		draft: cloneAIPlaylistDraft(session.draft), request: session.request,
		requestedCount: session.requestedCount, excludedIDs: append([]string(nil), session.excludedIDs...),
		previewDetails: session.previewDetails, previewPage: session.previewPage,
	}
}

func (saved aiPlaylistSavedPreview) restore(session *pendingAIPlaylistSession) {
	session.draft = cloneAIPlaylistDraft(saved.draft)
	session.request, session.requestedCount = saved.request, saved.requestedCount
	session.excludedIDs = append([]string(nil), saved.excludedIDs...)
	session.previewDetails, session.previewPage = saved.previewDetails, saved.previewPage
	session.awaitingInput = false
}

// aiPlaylistAcceptsTheme reports whether the current operation can take a
// theme preset or a seed song. Creating a playlist counts as a theme pick even
// though it is managed from the same menu.
func aiPlaylistAcceptsTheme(session pendingAIPlaylistSession) bool {
	if !session.managing {
		return true
	}
	return session.operation == playlistReplace || session.operation == playlistCreate
}

func cloneAIPlaylistDraft(original *aiPlaylistDraft) *aiPlaylistDraft {
	if original == nil {
		return nil
	}
	draft := *original
	draft.Candidates = append([]aiPlaylistCandidate(nil), draft.Candidates...)
	draft.Plan.Playlist = append([]aiPlaylistPlanItem(nil), draft.Plan.Playlist...)
	draft.ExistingSongIDs = append([]string(nil), draft.ExistingSongIDs...)
	if draft.Management != nil {
		snapshot := *draft.Management
		snapshot.Meta.Rules = append(json.RawMessage(nil), snapshot.Meta.Rules...)
		snapshot.Tracks.Tracks = append([]playlistReviewTrack(nil), snapshot.Tracks.Tracks...)
		draft.Management = &snapshot
	}
	return &draft
}

func aiPlaylistPreviewBaseURL(app *BotApp) string {
	if app.cfg != nil && app.cfg.PlaylistOrganizer != nil {
		return app.cfg.PlaylistOrganizer.WebAppURL
	}
	return ""
}

func aiPlaylistSongURL(session pendingAIPlaylistSession, song aiPlaylistCandidate) string {
	return librarySongPreviewURL(unplaylistSong{ID: song.ID, Title: song.Title, Artist: song.Artist}, session.previewBaseURL)
}

func aiPlaylistCompletionMarkup(session pendingAIPlaylistSession) *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	rows := []tb.Row{markup.Row(markup.Data("继续管理此歌单", aiPlaylistCallbackUnique, "operations", session.token))}
	if session.orderUndo != nil {
		rows = append(rows, markup.Row(markup.Data("↩ 撤销本次排序", aiPlaylistCallbackUnique, "undo_order", session.token)))
	}
	rows = append(rows,
		markup.Row(markup.Data("返回歌单列表", aiPlaylistCallbackUnique, "change", session.token)),
		markup.Row(markup.Data("结束管理", aiPlaylistCallbackUnique, "cancel", session.token)),
	)
	markup.Inline(rows...)
	return markup
}

func (app *BotApp) completeAIPlaylistMenu(previous pendingAIPlaylistSession, result aiPlaylistResult, text string) (pendingAIPlaylistSession, bool) {
	app.aiPlaylistSessionMu.Lock()
	defer app.aiPlaylistSessionMu.Unlock()
	current, ok := app.aiPlaylistSessions[previous.token]
	if !ok || !current.processing || current.message != previous.message {
		return pendingAIPlaylistSession{}, false
	}
	current.target = previous.target
	current.playlists = append([]aiPlaylist(nil), previous.playlists...)
	current.target.Name = result.Name
	current.target.SongCount = result.Count + result.Preserved
	current.operation = ""
	current.managing = true
	current.processing, current.pendingWrite = false, false
	current.creating, current.awaitingName, current.awaitingInput, current.awaitingSeed = false, false, false, false
	current.newPlaylistName, current.createIntentID = "", ""
	current.request, current.notice = "", ""
	current.draft, current.savedPreviews, current.excludedIDs = nil, nil, nil
	current.completionText = text
	current.orderUndo = previous.orderUndo
	clearAIPlaylistSeedSearch(&current)
	delete(current.resumePlans, current.target.ID)
	found := false
	for index := range current.playlists {
		if current.playlists[index].ID == current.target.ID {
			current.playlists[index] = current.target
			found = true
			break
		}
	}
	if !found {
		current.playlists = append(current.playlists, current.target)
	}
	current.resumePlaylists = omitAIPlaylistID(current.resumePlaylists, current.target.ID)
	intents := current.createIntents[:0]
	for _, intent := range current.createIntents {
		if intent.PlaylistID != current.target.ID && intent.OperationID != previous.token && intent.OperationID != previous.createIntentID {
			intents = append(intents, intent)
		}
	}
	current.createIntents = intents
	current.expiresAt = time.Now().Add(aiPlaylistSessionTTL)
	app.aiPlaylistSessions[current.token] = cloneAIPlaylistSession(current)
	return cloneAIPlaylistSession(current), true
}

func playlistReviewEndText(review *playlistReviewSession) string {
	text := fmt.Sprintf("已结束歌单体检。\n已移出 %d 首 · 已加入 %d 首。", review.removed, review.added)
	if review.removed+review.added > 0 {
		text += "\n已确认的修改已保留；其余建议未应用。"
	} else {
		text += "\n未修改歌单。"
	}
	return text
}

func playlistResultCountLabel(operation playlistOperation) string {
	switch operation {
	case playlistReorder:
		return "曲目"
	case playlistAppend:
		return "新增曲目"
	default:
		return "生成曲目"
	}
}
