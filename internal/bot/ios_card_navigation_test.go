package bot

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/internal/discovery"
	tb "gopkg.in/telebot.v4"
)

func compactCardKeyboard(t *testing.T, call checkCall) *tb.ReplyMarkup {
	t.Helper()
	var markup tb.ReplyMarkup
	if err := json.Unmarshal([]byte(call.markup), &markup); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, row := range markup.InlineKeyboard {
		if len(row) == 0 || len(row) > 2 {
			t.Fatalf("keyboard row should have one or two buttons: %v", buttonRowTexts(&markup))
		}
		count += len(row)
		for _, button := range row {
			if button.WebApp == nil && button.InlineQueryChat == "" && (len(button.Data) == 0 || len(button.Data) > 64) {
				t.Fatalf("invalid callback length for %s: %d", button.Text, len(button.Data))
			}
		}
	}
	if count > 4 {
		t.Fatalf("compact menu has %d buttons: %v", count, buttonRowTexts(&markup))
	}
	return &markup
}

func cardNavigationButton(t *testing.T, markup *tb.ReplyMarkup, label string) string {
	t.Helper()
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if button.Text == label {
				return button.Data
			}
		}
	}
	t.Fatalf("missing %s in %v", label, buttonRowTexts(markup))
	return ""
}

func TestTastePreferenceMenusThroughTelebot(t *testing.T) {
	api, calls := checkTestBot(t)
	app := checkTestApp(t, api)
	store, err := discovery.Open(filepath.Join(t.TempDir(), "taste.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app.discovery = &discovery.Service{Store: store}
	api.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
	card, err := store.SaveCard(t.Context(), discovery.Card{
		Kind: discovery.TasteCardKind, Managed: true, User: 7, Chat: 7, MessageID: 42, View: "settings",
		Tracks: []discovery.Track{{Platform: "qq", ID: "song", Title: "Song & Title", Artist: "Artist"}},
		Taste:  &discovery.TasteCard{Request: discovery.TasteRequest{Platform: "qq", SeedArtist: "Artist"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.paintSongCard(t.Context(), api, card); err != nil {
		t.Fatal(err)
	}
	current := checkWait(t, calls, "editMessageText", nil)
	for _, label := range []string{
		"听歌场景", "更多场景", "更多场景", "回到场景 1", "返回偏好设置",
		"音乐平台", "返回偏好设置", "更多偏好", "返回偏好设置", "返回歌曲卡片",
	} {
		markup := compactCardKeyboard(t, current)
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "cb", Data: cardNavigationButton(t, markup, label), Sender: &tb.User{ID: 7},
			Message: &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}}})
		checkWait(t, calls, "answerCallbackQuery", nil)
		current = checkWait(t, calls, "editMessageText", nil)
		if current.messageID != "42" || !strings.Contains(current.text, "Song &amp; Title") {
			t.Fatalf("menu navigation lost the original song card: %+v", current)
		}
	}
	saved, err := store.Card(t.Context(), card.Token, 7, 7)
	if err != nil || saved.View != "" || saved.Page != 0 || saved.Taste.Request.SeedArtist != "Artist" {
		t.Fatalf("menu navigation changed the request: %+v %v", saved, err)
	}
	if jobs, err := store.Jobs(t.Context(), 7, false); err != nil || len(jobs) != 0 {
		t.Fatalf("menu navigation created jobs: %v %v", jobs, err)
	}
}

func TestRecommendationRecoveryMenusThroughTelebot(t *testing.T) {
	for _, kind := range []string{"recommend", discovery.TasteCardKind} {
		for _, state := range []string{discovery.Failed, discovery.NeedsConfirmation} {
			t.Run(kind+"/"+state, func(t *testing.T) {
				api, calls := checkTestBot(t)
				app := checkTestApp(t, api)
				store, err := discovery.Open(filepath.Join(t.TempDir(), "recovery.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				app.discovery = &discovery.Service{Store: store}
				api.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
				track := discovery.Track{Platform: "netease", ID: "song", Title: "Song", Artist: "Artist"}
				jobID, err := store.Enqueue(t.Context(), 7, 7, track)
				if err != nil {
					t.Fatal(err)
				}
				job, err := store.Job(t.Context(), jobID)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.Finish(t.Context(), job, state, "需要核对的原因", "", 0); err != nil {
					t.Fatal(err)
				}
				track.IngestID = jobID
				card := discovery.Card{Kind: kind, Managed: true, User: 7, Chat: 7, MessageID: 42, Tracks: []discovery.Track{track}}
				if kind == discovery.TasteCardKind {
					card.Taste = &discovery.TasteCard{Request: discovery.TasteRequest{Platform: "netease"}}
				}
				card, err = store.SaveCard(t.Context(), card)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = app.syncSongCard(t.Context(), &card)
				if err := app.paintSongCard(t.Context(), api, card); err != nil {
					t.Fatal(err)
				}
				current := checkWait(t, calls, "editMessageText", nil)
				click := func(label string) {
					t.Helper()
					markup := compactCardKeyboard(t, current)
					api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "cb", Data: cardNavigationButton(t, markup, label), Sender: &tb.User{ID: 7},
						Message: &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}}})
					checkWait(t, calls, "answerCallbackQuery", nil)
					current = checkWait(t, calls, "editMessageText", nil)
				}
				click("更多操作")
				markup := compactCardKeyboard(t, current)
				if buttonTexts(markup)["更多操作"] || buttonTexts(markup)["重试"] {
					t.Fatal("secondary menu repeated the main keyboard")
				}
				if state == discovery.NeedsConfirmation {
					click("查看详情")
					if !strings.Contains(current.text, "需要核对的原因") {
						t.Fatal("confirmation details were not shown")
					}
					click("收起详情")
					if strings.Contains(current.text, "需要核对的原因") {
						t.Fatal("confirmation details did not collapse")
					}
					click("不再处理")
				} else {
					cardNavigationButton(t, markup, "换平台")
					click("返回歌曲卡片")
					click("更多操作")
					click("不再处理")
				}
				job, err = store.Job(t.Context(), jobID)
				if err != nil || job.State != discovery.Ignored {
					t.Fatalf("dismiss did not update the job: %+v %v", job, err)
				}
				saved, err := store.Card(t.Context(), card.Token, 7, 7)
				if err != nil || saved.View != "" {
					t.Fatalf("recovery should return to the song card: %+v %v", saved, err)
				}
			})
		}
	}
}

func TestFavoriteBatchRecoveryThroughTelebot(t *testing.T) {
	for _, state := range []string{discovery.Failed, discovery.NeedsConfirmation} {
		t.Run(state, func(t *testing.T) {
			api, calls := checkTestBot(t)
			app := checkTestApp(t, api)
			store, err := discovery.Open(filepath.Join(t.TempDir(), "favorite.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			app.discovery = &discovery.Service{Store: store}
			api.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
			track := discovery.Track{Platform: "qq", ID: "song", Title: "Song", Artist: "Artist"}
			jobID, err := store.Enqueue(t.Context(), 7, 7, track)
			if err != nil {
				t.Fatal(err)
			}
			job, err := store.Job(t.Context(), jobID)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Finish(t.Context(), job, state, "请核对这个版本", "", 0); err != nil {
				t.Fatal(err)
			}
			track.IngestID = jobID
			card, err := store.SaveCard(t.Context(), discovery.Card{
				Kind: discovery.FavoriteBatchKind, Managed: true, User: 7, Chat: 7, MessageID: 42,
				Tracks: []discovery.Track{track},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = app.syncSongCard(t.Context(), &card)
			if err := app.paintSongCard(t.Context(), api, card); err != nil {
				t.Fatal(err)
			}
			current := checkWait(t, calls, "editMessageText", nil)
			markup := compactCardKeyboard(t, current)
			if buttonTexts(markup)["收藏同步"] {
				t.Fatal("favorite notice card should not repeat the favorites sync button")
			}
			click := func(label string) {
				t.Helper()
				markup := compactCardKeyboard(t, current)
				api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "cb", Data: cardNavigationButton(t, markup, label), Sender: &tb.User{ID: 7},
					Message: &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}}})
				checkWait(t, calls, "answerCallbackQuery", nil)
				current = checkWait(t, calls, "editMessageText", nil)
			}
			click("更多操作")
			if !strings.Contains(current.text, "Song") {
				t.Fatal("more actions lost the favorite being reviewed")
			}
			if state == discovery.Failed {
				click("查看详情")
				if !strings.Contains(current.text, "请核对这个版本") {
					t.Fatal("failed favorite did not show its details")
				}
				click("收起详情")
				click("不再处理")
				job, err = store.Job(t.Context(), jobID)
				if err != nil || job.State != discovery.Ignored {
					t.Fatalf("failed favorite was not dismissed: %+v %v", job, err)
				}
			} else {
				click("查看详情")
				if !strings.Contains(current.text, "请核对这个版本") {
					t.Fatal("confirmation details were not shown")
				}
				click("收起详情")
				click("确认入库")
				job, err = store.Job(t.Context(), jobID)
				if err != nil || !job.Track.Approved {
					t.Fatalf("favorite was not approved: %+v %v", job, err)
				}
			}
		})
	}
}

func TestPlaylistAssignmentOverflowThroughTelebot(t *testing.T) {
	api, calls := checkTestBot(t)
	app := checkTestApp(t, api)
	api.Handle(&playlistAssignmentCallbackEndpoint, app.HandlePlaylistAssignmentCallback)
	message := &tb.Message{ID: 42, Chat: &tb.Chat{ID: 7, Type: tb.ChatPrivate}}
	assignment := pendingPlaylistAssignment{
		token: strings.Repeat("a", 32), userID: 7, chatID: 7, message: message, playlistAssist: true,
		song: unplaylistSong{ID: "song", Title: "Song"}, selectedPlaylists: []string{"华语"}, selectionComplete: true,
		expiresAt: time.Now().Add(time.Minute),
	}
	if !app.registerPlaylistAssignment(assignment) {
		t.Fatal("register assignment")
	}
	if err := app.editPlaylistAssignmentCard(message, assignment); err != nil {
		t.Fatal(err)
	}
	current := checkWait(t, calls, "editMessageText", nil)
	for _, label := range []string{"更多操作", "返回整理", "更多操作", "返回整理"} {
		markup := compactCardKeyboard(t, current)
		api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "cb", Data: cardNavigationButton(t, markup, label), Sender: &tb.User{ID: 7}, Message: message}})
		checkWait(t, calls, "answerCallbackQuery", nil)
		current = checkWait(t, calls, "editMessageText", nil)
		if !strings.Contains(current.text, "Song") || current.messageID != "42" {
			t.Fatalf("overflow navigation lost the assignment: %+v", current)
		}
	}
	stored, ok := app.getPlaylistAssignment(assignment.token)
	if !ok || stored.actionsMore || fmt.Sprint(stored.selectedPlaylists) != "[华语]" || !stored.selectionComplete {
		t.Fatalf("overflow navigation changed the selection: %+v", stored)
	}
	more := cardNavigationButton(t, compactCardKeyboard(t, current), "更多操作")
	for _, callback := range []*tb.Callback{
		{ID: "other-user", Data: more, Sender: &tb.User{ID: 8}, Message: message},
		{ID: "old-message", Data: more, Sender: &tb.User{ID: 7}, Message: &tb.Message{ID: 41, Chat: message.Chat}},
	} {
		api.ProcessUpdate(tb.Update{Callback: callback})
		checkWait(t, calls, "answerCallbackQuery", nil)
		stored, _ = app.getPlaylistAssignment(assignment.token)
		if stored.actionsMore {
			t.Fatal("an unrelated callback opened the menu")
		}
	}
	if _, ok := app.beginPlaylistAssignment(assignment.token); !ok {
		t.Fatal("begin processing")
	}
	api.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "busy", Data: more, Sender: &tb.User{ID: 7}, Message: message}})
	checkWait(t, calls, "answerCallbackQuery", nil)
	stored, _ = app.getPlaylistAssignment(assignment.token)
	if stored.actionsMore || !stored.processing {
		t.Fatal("a busy callback changed the assignment")
	}
	assignment.playlistAssist = false
	if buttonTexts(playlistAssignmentMarkup(assignment))["更多操作"] {
		t.Fatal("four actions should remain directly available")
	}
}
