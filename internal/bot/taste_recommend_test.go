package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/discovery"
	tb "gopkg.in/telebot.v4"
)

type emptyTasteLibrary struct{}

func (emptyTasteLibrary) Contains(context.Context, discovery.Track) (bool, error) { return false, nil }

func TestRecommendationSettingsSelectedOptions(t *testing.T) {
	for _, tt := range []struct {
		name     string
		request  discovery.TasteRequest
		selected []string
	}{
		{"automatic", discovery.TasteRequest{Platform: "qq", AutoPlatform: true}, []string{"✓ 按口味", "✓ 自动选择（网易云 / QQ）"}},
		{"undrawn", discovery.TasteRequest{Platform: discovery.TasteBoth}, []string{"✓ 按口味", "✓ 自动选择（网易云 / QQ）"}},
		{"scene", discovery.TasteRequest{Platform: "netease", Filter: discovery.TasteFilter{Scene: "放松"}}, []string{"✓ 放松", "✓ 网易云"}},
		{"genre", discovery.TasteRequest{Platform: "qq", Filter: discovery.TasteFilter{Genre: "爵士"}}, []string{"✓ QQ 音乐"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			card := discovery.Card{Token: "card", Taste: &discovery.TasteCard{Request: tt.request}}
			card.Taste.Request.SeedArtist = "Artist"
			var selected []string
			for _, view := range []string{"settings_scenes_0", "settings_scenes_1", "settings_scenes_2", "settings_platforms"} {
				card.View = view
				markup := tasteSettingsMarkup(card)
				for _, row := range buttonRowTexts(markup) {
					for _, label := range row {
						if strings.HasPrefix(label, "✓ ") {
							selected = append(selected, label)
						}
					}
				}
			}
			if fmt.Sprint(selected) != fmt.Sprint(tt.selected) {
				t.Fatalf("selected options = %v, want %v", selected, tt.selected)
			}
			card.View = "settings_preferences"
			if labels := buttonTexts(tasteSettingsMarkup(card)); !labels["像曲库这首"] || !labels["按我的口味"] {
				t.Fatal("settings lost seed actions")
			}
		})
	}
	for _, auto := range []bool{false, true} {
		for _, platform := range []string{"netease", "qq", "youtube"} {
			card := discovery.Card{Token: "card", AutoPlatform: auto, FindPlatform: platform, Tracks: []discovery.Track{{Platform: platform}}}
			markup := rediscoverSettingsMarkup(card)
			labels := buttonTexts(markup)
			for label := range buttonTexts(rediscoverPlatformMoreMarkup(card)) {
				labels[label] = true
			}
			for value, label := range map[string]string{"netease": "网易云", "qq": "QQ 音乐", "youtube": "YouTube", "both": discoveryAutoPlatformLabel} {
				want := (auto && value == "both") || (!auto && value == platform)
				if labels["✓ "+label] != want {
					t.Fatalf("rediscover platform=%s auto=%t marked %s incorrectly", platform, auto, label)
				}
			}
			if labels := buttonTexts(markup); !labels["返回歌曲卡片"] && !labels["更多平台"] {
				t.Fatalf("settings footer lost its navigation action: %v", buttonRowTexts(markup))
			}
		}
	}
}

func TestPersonalizedRecommendationThroughTelebot(t *testing.T) {
	original := tasteAutoPlatform
	tasteAutoPlatform = func() string {
		tasteAutoPlatform = func() string { return "qq" }
		return "netease"
	}
	t.Cleanup(func() { tasteAutoPlatform = original })
	ctx := t.Context()
	store, err := discovery.Open(filepath.Join(t.TempDir(), "taste.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	type update struct {
		method string
		data   map[string]string
	}
	requests := make(chan update, 48)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := filepath.Base(r.URL.Path)
		var raw map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Errorf("decode %s: %v", method, err)
		}
		params := make(map[string]string, len(raw))
		for key, value := range raw {
			var text string
			if json.Unmarshal(value, &text) == nil {
				params[key] = text
			} else if key == "link_preview_options" {
				params[key] = string(value)
			}
		}
		requests <- update{method, params}
		w.Header().Set("Content-Type", "application/json")
		if method == "answerCallbackQuery" {
			fmt.Fprint(w, `{"ok":true,"result":true}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":1,"type":"private"}}}`)
	}))
	defer server.Close()
	var searched sync.Mutex
	platformsSeen := map[string]int{}
	bot, err := tb.NewBot(tb.Settings{Offline: true, Synchronous: true, Token: "1:test", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	app := &BotApp{bot: bot, cfg: &config.Config{
		Telegram:          &config.TelegramConfig{AllowedUsers: []string{"1", "2"}},
		PlaylistOrganizer: &config.PlaylistOrganizerConfig{WebAppURL: "https://webapp.example.com"},
	},
		discovery: &discovery.Service{
			Store: store, Library: emptyTasteLibrary{}, SlowNetease: true,
			History: func(context.Context) ([]discovery.Track, error) {
				return []discovery.Track{{Title: "听过的歌", Artist: "常听艺人", Plays: 20}}, nil
			},
			Taste: &discovery.TasteSources{
				HistoryOwner: 1,
				Similar:      func(context.Context, string) ([]string, error) { return []string{"相近艺人"}, nil },
				Search: func(_ context.Context, platform, artist string) ([]discovery.Track, error) {
					searched.Lock()
					platformsSeen[platform]++
					searched.Unlock()
					var tracks []discovery.Track
					for i := 1; i <= 4; i++ {
						id := fmt.Sprint(i)
						if artist == "相近艺人" {
							id = "1" + id
						}
						link := "https://music.163.com/song?id=" + id
						if platform == "qq" {
							link = "https://y.qq.com/n/ryqq/songDetail/" + id
						}
						tracks = append(tracks, discovery.Track{Platform: platform, ID: id, Title: "曲目" + id, Artist: artist, URL: link, Verified: true})
					}
					return tracks, nil
				},
				TrackTags: func(context.Context, discovery.Track) ([]string, error) {
					return []string{"jazz", "Cantonese", "calm"}, nil
				},
			},
		},
	}
	bot.Handle("/recommend", app.RecommendCommand)
	bot.Handle(&discoveryEndpoint, app.HandleDiscoveryCallback)
	chat := &tb.Chat{ID: 1, Type: tb.ChatPrivate}
	songMessage := &tb.Message{ID: 42, Chat: chat}
	click := func(user int64, data string) {
		t.Helper()
		if data == "" || len(data) > 64 {
			t.Fatalf("bad Telegram callback: %q", data)
		}
		bot.ProcessUpdate(tb.Update{Callback: &tb.Callback{ID: "cb", Sender: &tb.User{ID: user}, Data: data, Message: songMessage}})
	}
	next := func(method, field, want string) map[string]string {
		t.Helper()
		timer := time.NewTimer(6 * time.Second)
		defer timer.Stop()
		for {
			select {
			case request := <-requests:
				if request.method == method && strings.Contains(request.data[field], want) {
					if strings.HasPrefix(method, "edit") && request.data["message_id"] != "42" {
						t.Fatalf("edited a different message: %v", request.data)
					}
					return request.data
				}
				if request.method == "editMessageText" && strings.Contains(request.data["text"], "正在从音乐平台找适合你的歌") {
					t.Fatal("换一首 should keep the current song instead of showing search progress")
				}
			case <-timer.C:
				t.Fatalf("missing %s with %s containing %q", method, field, want)
				return nil
			}
		}
	}
	waitReady := func() {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if app.tasteCommandMu.TryLock() {
				app.tasteCommandMu.Unlock()
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("recommendation did not finish")
	}
	button := func(data map[string]string, label string) string {
		t.Helper()
		var markup tb.ReplyMarkup
		if err := json.Unmarshal([]byte(data["reply_markup"]), &markup); err != nil {
			t.Fatal(err)
		}
		for _, row := range markup.InlineKeyboard {
			for _, btn := range row {
				if strings.TrimPrefix(btn.Text, "✓ ") == label {
					return btn.Data
				}
			}
		}
		t.Fatalf("missing %s: %s", label, data["reply_markup"])
		return ""
	}
	buttonRows := func(data map[string]string) [][]string {
		t.Helper()
		var markup tb.ReplyMarkup
		if err := json.Unmarshal([]byte(data["reply_markup"]), &markup); err != nil {
			t.Fatal(err)
		}
		rows := make([][]string, len(markup.InlineKeyboard))
		for i, row := range markup.InlineKeyboard {
			for _, btn := range row {
				rows[i] = append(rows[i], btn.Text)
			}
		}
		return rows
	}
	openTasteSettings := func(data map[string]string) map[string]string {
		t.Helper()
		click(1, button(data, "更多操作"))
		actions := next("editMessageText", "text", "猜你喜欢")
		click(1, button(actions, "偏好设置"))
		return next("editMessageText", "text", "猜你喜欢")
	}
	bot.ProcessUpdate(tb.Update{Message: &tb.Message{ID: 7, Chat: chat, Sender: &tb.User{ID: 1}, Text: "/recommend 粤语爵士"}})
	next("sendMessage", "text", "找适合你的歌")
	first := next("editMessageText", "text", "猜你喜欢 ·")
	previewMID := func(data map[string]string) string {
		t.Helper()
		var options struct {
			URL      string `json:"url"`
			Disabled bool   `json:"is_disabled"`
		}
		if err := json.Unmarshal([]byte(data["link_preview_options"]), &options); err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(options.URL)
		if err != nil || options.Disabled || parsed.Path != "/api/discovery/music-preview" ||
			parsed.Query().Has("cover") || !strings.Contains(data["text"], "曲目"+parsed.Query().Get("mid")) {
			t.Fatalf("preview should describe the current song without a cover: %+v", data)
		}
		return parsed.Query().Get("mid")
	}
	firstMID := previewMID(first)
	source := "https://y.qq.com/n/ryqq/songDetail/1"
	if !strings.Contains(first["text"], "QQ 音乐") {
		t.Fatalf("automatic recommendation did not fall back to QQ: %v", first)
	}
	if !strings.Contains(first["text"], `href="`+discoveryListenURL(source)+`"`) {
		t.Fatalf("first card lost its listen link: %v", first)
	}
	if strings.Contains(first["text"], "粤语 · 爵士") || strings.Contains(first["text"], "风格相近") {
		t.Fatalf("recommendation card should omit its explanation: %v", first)
	}

	// The filter is consumed by the search path above, while the card should
	// stay focused on song metadata instead of repeating the recommendation
	// explanation. The settings card below verifies the active filter state.
	searched.Lock()
	seen := len(platformsSeen)
	firstSearches := platformsSeen["qq"]
	searched.Unlock()
	if seen != 1 {
		t.Fatalf("unspecified recommendation searched %d platforms, want 1", seen)
	}
	waitReady()
	if jobs, err := store.Jobs(ctx, 1, false); err != nil || len(jobs) != 0 {
		t.Fatalf("showing a recommendation created a job: %v, %v", jobs, err)
	}
	if got, want := buttonRows(first), [][]string{{"入库", "换一首"}, {"更多操作"}}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("recommendation card buttons = %v, want %v", got, want)
	}
	oldNext := button(first, "换一首")
	click(2, oldNext)
	next("answerCallbackQuery", "text", "卡片已过期")
	downloadFirst := button(first, "入库")
	click(1, downloadFirst)
	next("editMessageText", "text", "排队中")
	click(1, oldNext)
	second := next("editMessageText", "text", "猜你喜欢 · QQ 音乐")
	if secondMID := previewMID(second); firstMID != "1" || secondMID == "" || secondMID == firstMID {
		t.Fatalf("switching songs should replace the preview: first=%q second=%q", firstMID, secondMID)
	}
	waitReady()
	firstJobs, err := store.Jobs(ctx, 1, false)
	if err != nil || len(firstJobs) != 1 {
		t.Fatalf("expected one queued song, got %v, %v", firstJobs, err)
	}
	if err := store.Finish(ctx, firstJobs[0], discovery.Completed, "", "", 0); err != nil {
		t.Fatal(err)
	}
	app.refreshSongCards(ctx)
	stillSecond := next("editMessageText", "text", "猜你喜欢 · QQ 音乐")
	if previewMID(stillSecond) != previewMID(second) {
		t.Fatal("finishing the first song moved the listener away from the second")
	}
	click(1, downloadFirst)
	next("answerCallbackQuery", "text", "卡片已更新")
	click(1, button(second, "上一首"))
	finishedFirst := next("editMessageText", "text", "已入库")
	if previewMID(finishedFirst) != firstMID {
		t.Fatal("previous song did not show the first song's outcome")
	}
	click(1, button(finishedFirst, "下一首"))
	second = next("editMessageText", "text", "猜你喜欢 · QQ 音乐")
	searched.Lock()
	nextSearches := platformsSeen["qq"]
	searched.Unlock()
	if nextSearches != firstSearches {
		t.Fatalf("next searched QQ again: initial=%d after next=%d", firstSearches, nextSearches)
	}
	settings := openTasteSettings(second)
	if previewMID(settings) != previewMID(second) {
		t.Fatal("settings changed the preview for the displayed song")
	}
	if strings.Contains(settings["text"], "偏好设置") || strings.Contains(settings["text"], "当前平台：") || strings.Contains(settings["text"], "当前场景：") {
		t.Fatalf("settings repeated song metadata: %s", settings["text"])
	}

	if got, want := buttonRows(settings), [][]string{{"听歌场景", "音乐平台"}, {"更多偏好", "返回歌曲卡片"}}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("recommendation settings buttons = %v", got)
	}
	click(1, button(settings, "返回歌曲卡片"))
	returned := next("editMessageText", "text", "猜你喜欢")
	if previewMID(returned) != previewMID(second) {
		t.Fatal("returning from settings changed the current song preview")
	}
	if got, want := buttonRows(returned), [][]string{{"入库", "换一首"}, {"更多操作"}, {"上一首"}}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("returned recommendation buttons = %v, want %v", got, want)
	}
	settings = openTasteSettings(returned)
	click(1, button(settings, "听歌场景"))
	settings = next("editMessageText", "text", "猜你喜欢")
	click(1, button(settings, "放松"))
	third := next("editMessageText", "text", "猜你喜欢 ·")
	waitReady()
	settings = openTasteSettings(third)
	click(1, button(settings, "听歌场景"))
	settings = next("editMessageText", "text", "猜你喜欢")
	if strings.Contains(settings["text"], "当前场景：") {
		t.Fatalf("settings repeated the updated scene: %s", settings["text"])
	}
	if got := buttonRows(settings); got[0][1] != "✓ 放松" {
		t.Fatalf("selected scene is not marked: %v", got)
	}

	click(1, button(settings, "返回偏好设置"))
	settings = next("editMessageText", "text", "猜你喜欢")
	click(1, button(settings, "音乐平台"))
	settings = next("editMessageText", "text", "猜你喜欢")
	click(1, button(settings, "自动选择（网易云 / QQ）"))
	fourth := next("editMessageText", "text", "猜你喜欢 ·")
	if strings.Contains(fourth["text"], "放松 · 粤语 · 爵士") {
		t.Fatalf("automatic platform selection reintroduced the explanation: %v", fourth)
	}
	waitReady()
	settings = openTasteSettings(fourth)
	click(1, button(settings, "音乐平台"))
	settings = next("editMessageText", "text", "猜你喜欢")
	click(1, button(settings, "QQ 音乐"))
	fifth := next("editMessageText", "text", "猜你喜欢 · QQ 音乐")
	if strings.Contains(fifth["text"], "放松 · 粤语 · 爵士") {
		t.Fatalf("platform switch reintroduced the explanation: %v", fifth)
	}
	waitReady()
	download := button(fifth, "入库")
	click(1, download)
	next("editMessageText", "text", "排队中")
	click(1, download)
	next("editMessageText", "text", "排队中")
	jobs, err := store.Jobs(ctx, 1, false)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("expected one QQ recommendation job: %v, %v", jobs, err)
	}
	job := jobs[0]
	if job.ID == firstJobs[0].ID {
		job = jobs[1]
	}
	if !job.Track.TasteRecommended || job.Track.Platform != "qq" || job.State != discovery.Queued {
		t.Fatalf("unexpected QQ recommendation job: %+v", job)
	}
	if err := store.Finish(ctx, job, discovery.NeedsConfirmation, "同版时长存疑", "", 0); err != nil {
		t.Fatal(err)
	}
	app.refreshSongCards(ctx)
	confirm := next("editMessageText", "text", "待确认")
	if strings.Contains(confirm["text"], "同版时长存疑") {
		t.Fatal("confirmation details should be collapsed")
	}
	click(1, button(confirm, "更多操作"))
	confirm = next("editMessageText", "text", "待确认")
	click(1, button(confirm, "查看详情"))
	confirm = next("editMessageText", "text", "同版时长存疑")
	click(1, button(confirm, "确认入库"))
	next("editMessageText", "text", "排队中")
	job, err = store.Job(ctx, job.ID)
	if err != nil || !job.Track.Approved {
		t.Fatalf("confirmation missed the job: %+v, %v", job, err)
	}
	if err = store.Finish(ctx, job, discovery.Completed, "", "", 0); err != nil {
		t.Fatal(err)
	}
	app.refreshSongCards(ctx)
	done := next("editMessageText", "text", "已入库")
	if !strings.Contains(done["text"], "猜你喜欢") {
		t.Fatalf("progress changed the card type: %v", done)
	}
}

func TestChooseUnspecifiedTastePlatformPicksOneCatalog(t *testing.T) {
	if got := chooseUnspecifiedTastePlatform(discovery.TasteRequest{Platform: "netease"}); got.Platform != "netease" {
		t.Fatalf("explicit netease became %q", got.Platform)
	}
	if got := chooseUnspecifiedTastePlatform(discovery.TasteRequest{Platform: "qq", Page: 2}); got.Platform != "qq" || got.Page != 2 {
		t.Fatalf("explicit qq changed: %+v", got)
	}
	original := tasteAutoPlatform
	t.Cleanup(func() { tasteAutoPlatform = original })
	for _, want := range []string{"netease", "qq"} {
		tasteAutoPlatform = func() string { return want }
		got := chooseUnspecifiedTastePlatform(discovery.TasteRequest{Platform: discovery.TasteBoth, Filter: discovery.TasteFilter{Language: "粤语"}})
		if got.Platform != want || got.Filter.Language != "粤语" {
			t.Fatalf("auto %s = %+v", want, got)
		}
	}
	tasteAutoPlatform = original
	seen := map[string]bool{}
	for i := 0; i < 40; i++ {
		got := chooseUnspecifiedTastePlatform(discovery.TasteRequest{Platform: discovery.TasteBoth})
		if got.Platform != "netease" && got.Platform != "qq" {
			t.Fatalf("auto platform = %q", got.Platform)
		}
		seen[got.Platform] = true
	}
	if len(seen) != 2 {
		t.Fatalf("40 draws only saw %v; random choice is stuck", seen)
	}
}

func TestAutoTasteDrawsAgainOnNextButPinnedPlatformStays(t *testing.T) {
	original := tasteAutoPlatform
	t.Cleanup(func() { tasteAutoPlatform = original })

	auto := chooseUnspecifiedTastePlatform(discovery.TasteRequest{Platform: discovery.TasteBoth})
	if !auto.AutoPlatform || (auto.Platform != "netease" && auto.Platform != "qq") {
		t.Fatalf("automatic draw = %+v", auto)
	}
	// 自动选择的卡片每次「换一首」都重抽，所以连续换歌能看到两个平台。
	tasteAutoPlatform = func() string { return "netease" }
	if got := nextTasteRequest(auto, discovery.Card{Tracks: []discovery.Track{{Title: " listened "}}}); got.Platform != "netease" || !got.AutoPlatform || got.Page != 0 {
		t.Fatalf("auto next = %+v", got)
	}
	tasteAutoPlatform = func() string { return "qq" }
	if got := nextTasteRequest(auto, discovery.Card{Tracks: []discovery.Track{{Title: "listened"}}}); got.Platform != "qq" || !got.AutoPlatform {
		t.Fatalf("auto next after a catalog change = %+v", got)
	}
	// 同一平台内的翻页仍然保留页码，只有换平台才清零。
	auto.Platform = "qq"
	tasteAutoPlatform = func() string { return "qq" }
	if got := nextTasteRequest(auto, discovery.Card{}); got.Page != 1 || got.Platform != "qq" {
		t.Fatalf("empty card should advance the page on the same catalog: %+v", got)
	}
	tasteAutoPlatform = func() string { return "netease" }
	if got := nextTasteRequest(auto, discovery.Card{}); got.Page != 0 || got.Platform != "netease" {
		t.Fatalf("a catalog change should start at page 0: %+v", got)
	}

	pinned := chooseUnspecifiedTastePlatform(discovery.TasteRequest{Platform: "qq", Page: 3})
	if pinned.AutoPlatform || pinned.Page != 3 {
		t.Fatalf("explicit platform became automatic: %+v", pinned)
	}
	tasteAutoPlatform = func() string { return "netease" }
	if got := nextTasteRequest(pinned, discovery.Card{}); got.Platform != "qq" || got.Page != 4 || got.AutoPlatform {
		t.Fatalf("pinned platform redrew: %+v", got)
	}
	if got := nextTasteRequest(pinned, discovery.Card{Taste: &discovery.TasteCard{Retry: true}}); got.Page != pinned.Page {
		t.Fatalf("retry advanced past the failed page: %+v", got)
	}
}

func TestChoosingAPlatformStopsTheAutomaticDraw(t *testing.T) {
	original := tasteAutoPlatform
	t.Cleanup(func() { tasteAutoPlatform = original })
	tasteAutoPlatform = func() string { return "qq" }

	auto := chooseUnspecifiedTastePlatform(discovery.TasteRequest{Platform: discovery.TasteBoth})
	if !auto.AutoPlatform {
		t.Fatalf("initial draw is not automatic: %+v", auto)
	}
	// 用户在设置页点了「网易云」后应当锁定，不再随换歌重抽。
	auto.Platform = "netease"
	auto.AutoPlatform = false
	for i := 0; i < 8; i++ {
		if got := nextTasteRequest(auto, discovery.Card{}); got.Platform != "netease" || got.AutoPlatform {
			t.Fatalf("pinned draw %d = %+v", i, got)
		}
	}
}
