package bot

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAIPlaylistSelectionKeepsOneSongFlowAndExcludesHandledSongs(t *testing.T) {
	app := &BotApp{}
	session := pendingAIPlaylistSession{
		token:          "selection-token",
		operation:      playlistCreate,
		selectionMode:  true,
		selectionIndex: 0,
		expiresAt:      time.Now().Add(time.Minute),
		draft: &aiPlaylistDraft{
			Plan:       aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "a", Reason: "开场"}, {ID: "b", Reason: "推进"}}},
			Candidates: []aiPlaylistCandidate{{ID: "a", Title: "第一首", Artist: "甲"}, {ID: "b", Title: "第二首", Artist: "乙"}},
		},
	}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("failed to register selection session")
	}
	updated, exhausted, ok := app.applyAIPlaylistSelection(session.token, "select_add", 0)
	if !ok || exhausted || !slices.Equal(updated.selectedIDs, []string{"a"}) {
		t.Fatalf("add result = ok:%t exhausted:%t selected:%v", ok, exhausted, updated.selectedIDs)
	}
	updated, exhausted, ok = app.applyAIPlaylistSelection(session.token, "select_skip", 1)
	if !ok || !exhausted || !slices.Equal(updated.skippedIDs, []string{"b"}) {
		t.Fatalf("skip result = ok:%t exhausted:%t skipped:%v", ok, exhausted, updated.skippedIDs)
	}
	if !slices.Equal(updated.excludedIDs, []string{"a", "b"}) {
		t.Fatalf("excluded IDs = %v, want both handled songs", updated.excludedIDs)
	}
	if _, _, ok := app.applyAIPlaylistSelection(session.token, "select_add", 0); ok {
		t.Fatal("accepted a stale button")
	}
}

func TestAIPlaylistSelectionCarriesPicksAcrossBatchesAndFinishesOnlyThosePicks(t *testing.T) {
	app := &BotApp{}
	token := "batch-token"
	session := pendingAIPlaylistSession{
		token:         token,
		operation:     playlistCreate,
		selectionMode: true,
		expiresAt:     time.Now().Add(time.Minute),
		draft:         &aiPlaylistDraft{Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "a"}}}, Candidates: []aiPlaylistCandidate{{ID: "a", Title: "第一首"}}},
	}
	if !app.registerAIPlaylistSession(session) {
		t.Fatal("failed to register selection session")
	}
	if _, exhausted, ok := app.applyAIPlaylistSelection(token, "select_add", 0); !ok || !exhausted {
		t.Fatal("first batch was not fully handled")
	}
	current, _ := app.getAIPlaylistSession(token)
	current.draft = &aiPlaylistDraft{Plan: aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "b"}}}, Candidates: []aiPlaylistCandidate{{ID: "b", Title: "第二首"}}}
	current.selectionIndex = 0
	app.updateAIPlaylistSession(current)
	if _, exhausted, ok := app.applyAIPlaylistSelection(token, "select_add", 0); !ok || !exhausted {
		t.Fatal("second batch was not fully handled")
	}
	finished, ok := app.finishAIPlaylistSelection(token)
	if !ok || len(finished.draft.Plan.Playlist) != 2 {
		t.Fatalf("finished playlist = %#v", finished.draft.Plan.Playlist)
	}
	if got := []string{finished.draft.Plan.Playlist[0].ID, finished.draft.Plan.Playlist[1].ID}; !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("finished IDs = %v", got)
	}
	if finished.selectionMode {
		t.Fatal("selection mode remained active after finish")
	}
}

func TestAIPlaylistSelectionKeyboardIsSingleSongMobileFlow(t *testing.T) {
	session := pendingAIPlaylistSession{
		token:         "keyboard-token",
		operation:     playlistSuggest,
		selectionMode: true,
		draft: &aiPlaylistDraft{
			Plan:       aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "a", Reason: "适合开场"}}},
			Candidates: []aiPlaylistCandidate{{ID: "a", Title: "第一首", Artist: "甲", Album: "专辑"}},
		},
	}
	markup := aiPlaylistSessionMarkup(session)
	if got := aiPlaylistButtonLabels(markup); !slices.Equal(got, []string{"加入", "跳过", "已选 0 首", "完成选歌", "取消"}) {
		t.Fatalf("selection buttons = %v", got)
	}
	text := formatAIPlaylistSession(session)
	for _, want := range []string{"逐首选歌", "第一首", "甲", "适合开场", "已选 0 首 · 已跳过 0 首"} {
		if !strings.Contains(text, want) {
			t.Errorf("selection text %q does not contain %q", text, want)
		}
	}
}
