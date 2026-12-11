package bot

import (
	"context"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

func (app *BotApp) RecommendCommand(c tb.Context) error {
	if err := app.discoveryAvailable(c); err != nil {
		return c.Send(err.Error())
	}
	request, err := discovery.ParseTasteRequest(c.Message().Payload)
	if err != nil {
		return c.Send(err.Error())
	}
	return app.startTasteRecommendation(c, request, nil)
}

// Last.fm is a single listening history. Other authorized users still get
// recommendations from their own synchronized favorites.
func tasteHistoryOwner(cfg *config.TelegramConfig) int64 {
	if cfg == nil {
		return 0
	}
	configured, _ := strconv.ParseInt(strings.TrimSpace(cfg.ChatID), 10, 64)
	ids := map[int64]struct{}{}
	for _, raw := range cfg.AllowedUsers {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			if id == configured {
				return id
			}
			ids[id] = struct{}{}
		}
	}
	if len(ids) == 1 {
		for id := range ids {
			return id
		}
	}
	return 0
}

func appendTasteActions(markup *tb.ReplyMarkup, card discovery.Card, page int) {
	button := func(label string, args ...string) tb.Btn {
		return markup.Data(label, discoveryCallbackUnique, append([]string{"taste", card.Token}, args...)...)
	}
	next := "换一首"
	if len(card.Tracks) == 0 {
		next = "再找一次"
	}
	appendRecommendationActions(markup, card, page, button(next, "next"), button("偏好设置", "settings"))
}

func tasteActionsMarkup(card discovery.Card, page int) *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	button := func(label string, args ...string) tb.Btn {
		return markup.Data(label, discoveryCallbackUnique, append([]string{"taste", card.Token}, args...)...)
	}
	var actions tb.Row
	if page >= 0 && page < len(card.Tracks) && card.Tracks[page].CardAction == "" {
		if card.Managed {
			actions = append(actions, songCardButton(markup, card, "不再推荐", "ignore", page))
		} else {
			actions = append(actions, markup.Data("不再推荐", discoveryCallbackUnique, "ignore", card.Token, strconv.Itoa(page)))
		}
	}
	if card.Managed && page >= 0 && page < len(card.Tracks) {
		track := card.Tracks[page]
		if track.CardAction == discovery.Failed && track.IngestID != "" {
			actions = append(actions, songCardButton(markup, card, "换平台", "switch", page), songCardButton(markup, card, "不再处理", "dismiss", page))
		}
		if track.CardAction == discovery.NeedsConfirmation && track.IngestNote != "" {
			actions = append(actions, songCardButton(markup, card, "查看详情", "detail", page))
		}
	}
	actions = append(actions, button("偏好设置", "settings"))
	sourceSwitchAvailable := page >= 0 && page < len(card.Tracks) && card.Tracks[page].CardAction == discovery.Failed && card.Tracks[page].IngestID != ""
	if card.Taste != nil && card.Taste.Notice != "" && !card.Taste.Request.AutoPlatform && len(actions) < 4 && !sourceSwitchAvailable {
		switch card.Taste.Request.Platform {
		case "netease":
			actions = append(actions, button("试试 QQ 音乐", "platform", "qq"))
		case "qq":
			actions = append(actions, button("试试网易云", "platform", "netease"))
		}
	}
	appendDiscoveryActionRows(markup, actions)
	appendDiscoveryRows(markup, markup.Row(button("返回歌曲卡片", "back")))
	return markup
}

const discoveryAutoPlatformLabel = "自动选择（网易云 / QQ）"

func discoverySelectedLabel(label string, selected bool) string {
	if selected {
		return "✓ " + label
	}
	return label
}

func tasteSettingsMarkup(card discovery.Card) *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	var request discovery.TasteRequest
	if card.Taste != nil {
		request = card.Taste.Request
	}
	button := func(label string, args ...string) tb.Btn {
		selected := false
		switch args[0] {
		case "scene":
			filter, _ := request.Filter.WithScene(args[1])
			selected = filter == request.Filter
		case "platform":
			auto := request.AutoPlatform || request.Platform == discovery.TasteBoth
			selected = (auto && args[1] == discovery.TasteBoth) || (!auto && args[1] == request.Platform)
		}
		label = discoverySelectedLabel(label, selected)
		return markup.Data(label, discoveryCallbackUnique, append([]string{"taste", card.Token}, args...)...)
	}
	back := button("返回偏好设置", "settings")
	switch card.View {
	case "settings_platforms":
		appendDiscoveryRows(markup,
			markup.Row(button("网易云", "platform", "netease"), button("QQ 音乐", "platform", "qq")),
			markup.Row(button(discoveryAutoPlatformLabel, "platform", discovery.TasteBoth)),
			markup.Row(back),
		)
	case "settings_preferences":
		appendDiscoveryRows(markup, markup.Row(markup.QueryChat("像曲库这首", recommendLibraryPrefix)))
		if strings.TrimSpace(request.SeedArtist) != "" {
			appendDiscoveryRows(markup, markup.Row(button("按我的口味", "clear_seed")))
		}
		appendDiscoveryRows(markup, markup.Row(back))
	case "settings_scenes_0":
		scenes := [][2]string{{"通勤", "commute"}, {"放松", "relax"}, {"运动", "workout"}, {"睡前", "sleep"}, {"按口味", "taste"}}
		var choices tb.Row
		for _, scene := range scenes {
			choices = append(choices, button(scene[0], "scene", scene[1]))
		}
		appendDiscoveryActionRows(markup, choices)
		appendDiscoveryRows(markup, markup.Row(back))
	default:
		appendDiscoveryRows(markup,
			markup.Row(button("听歌场景", "scenes", "0"), button("音乐平台", "platforms")),
			markup.Row(markup.QueryChat("像曲库这首", recommendLibraryPrefix)),
		)
		if strings.TrimSpace(request.SeedArtist) != "" {
			appendDiscoveryRows(markup, markup.Row(button("按我的口味", "clear_seed")))
		}
		appendDiscoveryRows(markup, markup.Row(button("返回歌曲卡片", "back")))
	}
	return markup
}

func (app *BotApp) handleTasteCallback(c tb.Context, token string, args []string) error {
	if len(args) == 0 {
		return c.Respond(&tb.CallbackResponse{Text: "按钮参数无效", ShowAlert: true})
	}
	searchAction := args[0] == "next" || args[0] == "platform" || args[0] == "clear_seed" || args[0] == "scene"
	// A catalog lookup can take several seconds. Acknowledge search actions
	// before taking the card lock so Telegram gives immediate feedback.
	if searchAction {
		if c.Sender() == nil || c.Chat() == nil || c.Sender().ID != c.Chat().ID {
			return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期，请重新发送 /recommend", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "正在找歌…"}); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	card, err := app.discovery.Store.Card(ctx, token, c.Sender().ID, c.Chat().ID)
	if err != nil || card.Kind != discovery.TasteCardKind || card.Taste == nil || card.View == "closed" ||
		(card.MessageID != 0 && (c.Message() == nil || c.Message().ID != card.MessageID)) {
		app.rediscoverMu.Unlock()
		if searchAction {
			return c.Edit("这张卡片已过期，请重新发送 /recommend。", &tb.ReplyMarkup{})
		}
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期，请重新发送 /recommend", ShowAlert: true})
	}
	request := card.Taste.Request
	if args[0] == "actions" || args[0] == "settings" || args[0] == "scenes" || args[0] == "platforms" || args[0] == "preferences" || args[0] == "back" {
		defer app.rediscoverMu.Unlock()
		if err := c.Respond(); err != nil {
			return err
		}
		switch args[0] {
		case "actions":
			card.View = "actions"
		case "settings":
			card.View = "settings"
		case "platforms", "preferences":
			card.View = "settings_" + args[0]
		case "scenes":
			page := 0
			if len(args) == 2 {
				var err error
				page, err = strconv.Atoi(args[1])
				if err != nil || page < 0 || page > 2 {
					return nil
				}
			}
			card.View = "settings_scenes_" + strconv.Itoa(page)
		case "back":
			card.View = ""
		}
		if card.Managed {
			return app.paintSongCard(ctx, c.Bot(), card)
		}
		if args[0] == "back" {
			text, markup := app.renderDiscoveryCard(card, 0)
			return app.editDiscoveryCard(c, card, 0, text, markup, true)
		}
		text, _ := app.renderDiscoveryCard(card, 0)
		markup := tasteSettingsMarkup(card)
		if args[0] == "actions" {
			markup = tasteActionsMarkup(card, 0)
		}
		return app.editDiscoveryCard(c, card, 0, text, markup, true)
	}
	app.rediscoverMu.Unlock()
	switch {
	case args[0] == "next" && len(args) == 1:
		request = nextTasteRequest(request, card)
	case args[0] == "platform" && len(args) == 2 && discovery.ValidTastePlatform(args[1]):
		request.Platform = args[1]
		request.AutoPlatform = false
		request.Page = 0
	case args[0] == "clear_seed" && len(args) == 1:
		request.SeedTitle = ""
		request.SeedArtist = ""
		request.Page = 0
	case args[0] == "scene" && len(args) == 2:
		filter, ok := request.Filter.WithScene(args[1])
		if !ok {
			return c.Respond(&tb.CallbackResponse{Text: "场景无效", ShowAlert: true})
		}
		request.Filter = filter
		request.Page = 0
	default:
		if searchAction {
			return c.Edit("按钮参数无效，请重新发送 /recommend。", &tb.ReplyMarkup{})
		}
		return c.Respond(&tb.CallbackResponse{Text: "按钮参数无效", ShowAlert: true})
	}
	return app.startTasteRecommendationAck(c, request, &card, searchAction)
}

// An unspecified platform means one of the two catalogs, drawn per request:
// "自动选择" reopens the draw, while an explicit platform stays put. The draw
// is recorded on the card so a later "next" can tell the two apart.
func chooseUnspecifiedTastePlatform(request discovery.TasteRequest) discovery.TasteRequest {
	if request.Platform != discovery.TasteBoth {
		return request
	}
	request.AutoPlatform = true
	if tasteAutoPlatform() == "qq" {
		request.Platform = "qq"
	} else {
		request.Platform = "netease"
	}
	return request
}

// nextTasteRequest advances a card to the next song. An automatic card draws a
// fresh catalog each time so the two catalogs alternate; a card the listener
// pinned to one platform keeps searching that one.
func nextTasteRequest(request discovery.TasteRequest, card discovery.Card) discovery.TasteRequest {
	noMatch := len(card.Tracks) == 0
	if card.Taste != nil {
		noMatch = !card.Taste.Retry && (noMatch || card.Taste.Notice != "")
	}
	if noMatch {
		request.AdvancePage()
	}
	if !request.AutoPlatform {
		return request
	}
	previous := request.Platform
	request.Platform = discovery.TasteBoth
	request = chooseUnspecifiedTastePlatform(request)
	if request.Platform != previous {
		// A different catalog starts its own result list.
		request.Page = 0
	}
	return request
}

var tasteAutoPlatform = func() string {
	if rand.Intn(2) == 0 {
		return "netease"
	}
	return "qq"
}

func (app *BotApp) startTasteRecommendation(c tb.Context, request discovery.TasteRequest, previous *discovery.Card) error {
	return app.startTasteRecommendationAck(c, request, previous, false)
}

func (app *BotApp) startTasteRecommendationAck(c tb.Context, request discovery.TasteRequest, previous *discovery.Card, callbackAcknowledged bool) error {
	request = chooseUnspecifiedTastePlatform(request)
	if !app.tasteCommandMu.TryLock() {
		if callbackAcknowledged {
			return nil
		}
		if c.Callback() != nil {
			return c.Respond(&tb.CallbackResponse{Text: "上一首还在找，稍等一下"})
		}
		return c.Send("上一首还在找，稍等一下。")
	}
	message, err := app.tasteProgressMessage(c, previous, callbackAcknowledged)
	if err != nil || message == nil {
		app.tasteCommandMu.Unlock()
		return err
	}
	api, user, chat := c.Bot(), c.Sender().ID, c.Chat().ID
	filter := request.Filter.Label()
	if filter == "" {
		filter = "按口味"
	}
	started := time.Now()
	utils.InfoWithFormat("[Discovery] 个性化推荐开始 platform=%s filter=%s page=%d", request.Platform, filter, request.Page)
	app.goDiscovery(func() {
		defer app.tasteCommandMu.Unlock()
		query, cancel := context.WithTimeout(context.Background(), 55*time.Second)
		result, err := app.discovery.RecommendTaste(query, user, request)
		cancel()
		card := discovery.Card{User: user, Chat: chat, Kind: discovery.TasteCardKind, MessageID: message.ID, Taste: &discovery.TasteCard{Request: request}, Managed: true}
		if err != nil {
			utils.WarnWithFormat("[Discovery] 个性化推荐失败 platform=%s 耗时=%s", request.Platform, time.Since(started).Round(time.Millisecond))
			card.Taste.Notice = discovery.TasteFailureNotice(err)
			card.Taste.Retry = true
		} else if result.Track != nil {
			card.Tracks = []discovery.Track{*result.Track}
			card.Taste.Reason = result.Reason
			if result.Track.Platform != request.Platform {
				card.Taste.Request.Platform, card.Taste.Request.Page = result.Track.Platform, 0
			}
			card.Taste.Request.ExploreFirst = !result.Explore
		} else {
			card.Taste.Notice = tasteNoMatchNotice(request, result)
		}
		if result.Track != nil {
			utils.InfoWithFormat("[Discovery] 个性化推荐结束 platform=%s preferred=%s 找到=1 探索=%t 池=%s 耗时=%s",
				result.Track.Platform, request.Platform, result.Explore, tasteResultSource(result), time.Since(started).Round(time.Millisecond))
		} else {
			utils.InfoWithFormat("[Discovery] 个性化推荐结束 platform=%s 找到=0 耗时=%s", request.Platform, time.Since(started).Round(time.Millisecond))
		}
		var token, notice string
		if previous != nil {
			token = previous.Token
			if len(card.Tracks) == 0 {
				notice = card.Taste.Notice
			}
		}
		err = app.finishSongSearch(api, token, user, chat, card, notice)
		if err != nil {
			utils.WarnWithFormat("[Discovery] 个性化推荐卡片发送失败")
			return
		}
		if result.Track != nil {
			prefCtx, prefCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer prefCancel()
			if err := app.discovery.Store.Preference(prefCtx, user, *result.Track, false); err != nil {
				utils.WarnWithFormat("[Discovery] 个性化推荐展示记录保存失败")
			}
			app.discovery.WarmQQTaste(user, card.Taste.Request, *result.Track)
		}
	})
	return nil
}

func (app *BotApp) tasteProgressMessage(c tb.Context, previous *discovery.Card, callbackAcknowledged bool) (*tb.Message, error) {
	const text = "⌛ 正在从音乐平台找适合你的歌…"
	if previous == nil {
		return c.Bot().Send(c.Chat(), text)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.discovery.Store.Card(ctx, previous.Token, previous.User, previous.Chat)
	if err != nil || card.Kind != discovery.TasteCardKind || card.View == "closed" || c.Message() == nil {
		if callbackAcknowledged {
			return nil, c.Edit("这张卡片已过期，请重新发送 /recommend。", &tb.ReplyMarkup{})
		}
		return nil, c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期，请重新发送 /recommend"})
	}
	if !callbackAcknowledged {
		if err := c.Respond(&tb.CallbackResponse{Text: "正在找歌…"}); err != nil {
			return nil, err
		}
	}
	return c.Message(), app.showSongSearchRefresh(ctx, card, c.Message().ID)
}

func tasteNoMatchNotice(request discovery.TasteRequest, result discovery.TasteResult) string {
	if result.Notice != "" && result.Notice != "本次按收藏推断口味，未核对已听记录" {
		return strings.TrimPrefix(result.Notice, "本次按收藏推断口味，未核对已听记录 · ")
	}
	if filter := request.Filter.Label(); filter != "" {
		return "暂时没有符合「" + filter + "」的新歌。可以换个条件再找。"
	}
	if request.AutoPlatform {
		return "网易云和 QQ 音乐暂时都没有合适的新歌。"
	}
	return "这个平台暂时没有合适的新歌。"
}

func tasteResultSource(result discovery.TasteResult) string {
	if result.Source == "" {
		return "unknown"
	}
	return result.Source
}
