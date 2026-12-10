package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

func songCardButton(markup *tb.ReplyMarkup, card discovery.Card, label, action string, page int) tb.Btn {
	return markup.Data(label, discoveryCallbackUnique, "song", card.Token, action, strconv.Itoa(page))
}

func appendRecommendationActions(markup *tb.ReplyMarkup, card discovery.Card, page int, next, settings tb.Btn) {
	if page >= 0 && page < len(card.Tracks) && card.Tracks[page].CardAction == "" && card.Kind != discovery.FavoriteBatchKind {
		button := func(label, action string) tb.Btn {
			if card.Managed {
				return songCardButton(markup, card, label, action, page)
			}
			return markup.Data(label, discoveryCallbackUnique, action, card.Token, strconv.Itoa(page))
		}
		appendDiscoveryRows(markup,
			markup.Row(button("入库", "download"), next),
			markup.Row(button("不再推荐", "ignore"), settings),
		)
		return
	}
	appendDiscoveryRows(markup, markup.Row(next, settings))
}

func songCardButtons(markup *tb.ReplyMarkup, card discovery.Card, page int) {
	track := card.Tracks[page]
	button := func(label, action string) tb.Btn {
		return songCardButton(markup, card, label, action, page)
	}
	if card.Kind == "recommend" && card.View == "history" {
		var nav tb.Row
		if page > 0 {
			nav = append(nav, button("上一首", "prev"))
		}
		if page+1 < len(card.Tracks) {
			nav = append(nav, button("下一首", "next"))
		}
		if len(nav) > 0 {
			appendDiscoveryRows(markup, nav)
		}
		appendDiscoveryRows(markup, markup.Row(markup.Data("返回歌曲卡片", discoveryCallbackUnique, "rediscover_back", card.Token)))
		return
	}
	if card.Kind == discovery.FavoriteBatchKind && card.View == "batch_actions" {
		if track.IngestNote != "" || track.CardAction == discovery.Completed {
			appendDiscoveryRows(markup, markup.Row(button("查看详情", "detail")))
		}
		var nav tb.Row
		if page > 0 {
			nav = append(nav, button("上一首", "prev"))
		}
		if page+1 < len(card.Tracks) {
			nav = append(nav, button("下一首", "next"))
		}
		appendDiscoveryRows(markup, nav, markup.Row(button("返回歌曲卡片", "batch_back")))
		return
	}
	if card.Kind == discovery.FavoriteBatchKind &&
		((track.CardAction == discovery.Failed && track.IngestID != "") ||
			(track.CardAction == discovery.NeedsConfirmation && track.IngestNote != "")) {
		more := button("更多操作", "batch_more")
		if card.View == "detail" {
			more = button("收起详情", "detail")
		}
		if track.CardAction == discovery.Failed {
			appendDiscoveryRows(markup,
				markup.Row(button("重试", "retry"), button("换平台", "switch")),
				markup.Row(button("不再处理", "dismiss"), more),
			)
		} else {
			appendDiscoveryRows(markup,
				markup.Row(button("确认入库", "yes"), button("不再处理", "no")),
				markup.Row(more),
			)
		}
		return
	}
	switch track.CardAction {
	case "":
		if card.Kind == discovery.FavoriteBatchKind {
			appendDiscoveryRows(markup, markup.Row(button("入库", "download"), button("不再推荐", "ignore")))
		}
	case "dismissed":
		appendDiscoveryRows(markup, markup.Row(button("恢复推荐", "restore")))
	case discovery.Queued:
		if card.Kind == discovery.FavoriteBatchKind {
			appendDiscoveryRows(markup, markup.Row(button("先别下载", "hold")))
		}
	case discovery.NeedsConfirmation:
		appendDiscoveryRows(markup, markup.Row(button("确认入库", "yes"), button("不再处理", "no")))
	case discovery.Failed:
		if track.IngestID == "" {
			appendDiscoveryRows(markup, markup.Row(button("重试", "download")))
		} else {
			appendDiscoveryRows(markup, markup.Row(button("重试", "retry")))
		}
	}
	if track.CardAction == discovery.NeedsConfirmation && card.View == "detail" {
		appendDiscoveryRows(markup, markup.Row(button("收起详情", "detail")))
		return
	}
	if track.CardAction == discovery.Completed || (track.IngestNote != "" && track.CardAction != discovery.NeedsConfirmation) {
		label := "查看详情"
		if card.View == "detail" {
			label = "收起详情"
		}
		appendDiscoveryRows(markup, markup.Row(button(label, "detail")))
	}
	if card.Kind != discovery.FavoriteBatchKind {
		if card.Taste != nil {
			appendTasteActions(markup, card, page)
		} else {
			appendRediscoverActions(markup, card, page)
		}
	}
	var nav tb.Row
	if page > 0 {
		nav = append(nav, button("上一首", "prev"))
	}
	if page+1 < len(card.Tracks) {
		nav = append(nav, button("下一首", "next"))
	}
	if len(nav) > 0 {
		if card.Managed && card.Kind == "recommend" {
			appendDiscoveryRows(markup, markup.Row(button("浏览历史", "history")))
		} else {
			appendDiscoveryRows(markup, nav)
		}
	}
}

func appendRediscoverActions(markup *tb.ReplyMarkup, card discovery.Card, page int) {
	platform, label := card.FindPlatform, "换一首"
	if len(card.Tracks) == 0 {
		label = "再找一次"
	} else if platform == "" {
		platform = card.Tracks[page].Platform
	}
	limit := strconv.Itoa(rediscoverCardRequested(card))
	next := markup.Data(label, discoveryCallbackUnique, "find", platform, limit, card.Token)
	if card.AutoPlatform {
		next = markup.Data(label, discoveryCallbackUnique, "find_auto", limit, card.Token)
	}
	more := markup.Data("更多操作", discoveryCallbackUnique, "rediscover_actions", card.Token)
	if page >= 0 && page < len(card.Tracks) && card.Tracks[page].CardAction == "" {
		download := markup.Data("入库", discoveryCallbackUnique, "download", card.Token, strconv.Itoa(page))
		if card.Managed {
			download = songCardButton(markup, card, "入库", "download", page)
		}
		appendDiscoveryRows(markup, markup.Row(download, next), markup.Row(more))
	} else {
		appendDiscoveryRows(markup, markup.Row(next, more))
	}
}

func rediscoverActionsMarkup(card discovery.Card, page int) *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	button := func(label, action string, args ...string) tb.Btn {
		return markup.Data(label, discoveryCallbackUnique, append([]string{action}, args...)...)
	}
	var actions tb.Row
	if page >= 0 && page < len(card.Tracks) && card.Tracks[page].CardAction == "" {
		if card.Managed {
			actions = append(actions, songCardButton(markup, card, "不再推荐", "ignore", page))
		} else {
			actions = append(actions, button("不再推荐", "ignore", card.Token, strconv.Itoa(page)))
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
	actions = append(actions, button("平台设置", "rediscover_settings", card.Token))
	platform := card.FindPlatform
	if platform == "" && page >= 0 && page < len(card.Tracks) {
		platform = card.Tracks[page].Platform
	}
	sourceSwitchAvailable := page >= 0 && page < len(card.Tracks) && card.Tracks[page].CardAction == discovery.Failed && card.Tracks[page].IngestID != ""
	if card.Notice != "" && !card.AutoPlatform && platform != "youtube" && platform != "" && len(actions) < 4 && !sourceSwitchAvailable {
		other := otherDiscoveryPlatform(platform)
		actions = append(actions, button("试试 "+aichat.PlatformLabel(other), "rediscover_platform", card.Token, other))
	}
	if len(card.Tracks) == 0 {
		actions = append(actions, button("收藏同步", "favorites", "menu"))
		appendDiscoveryActionRows(markup, actions)
		appendDiscoveryRows(markup, markup.Row(button("取消", "cancel", "card")))
		return markup
	}
	appendDiscoveryActionRows(markup, actions)
	appendDiscoveryRows(markup, markup.Row(button("返回歌曲卡片", "rediscover_back", card.Token)))
	return markup
}

func (app *BotApp) loadManagedSongCard(ctx context.Context, c tb.Context, token string) (discovery.Card, error) {
	card, err := app.discovery.Store.Card(ctx, token, c.Sender().ID, c.Chat().ID)
	if err != nil || !card.Managed || !card.IsSongCard() || c.Message() == nil || card.MessageID != c.Message().ID || card.View == "closed" {
		return discovery.Card{}, errors.New("歌曲卡片已过期，请重新发送指令")
	}
	return card, nil
}

func (app *BotApp) syncSongCard(ctx context.Context, card *discovery.Card) (bool, error) {
	changed := false
	for i := range card.Tracks {
		track := &card.Tracks[i]
		if track.IngestID == "" {
			continue
		}
		job, err := app.discovery.Store.Job(ctx, track.IngestID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (job.User != card.User || job.Chat != card.Chat)) {
			track.IngestID, track.CardAction, track.IngestNote = "", discovery.Ignored, ""
			changed = true
			continue
		}
		if err != nil {
			return changed, err
		}
		if updateRediscoverTrack(track, job) || track.IngestUpdated != job.Updated {
			track.IngestUpdated = job.Updated
			changed = true
		}
	}
	return changed, nil
}

func (app *BotApp) managedSongCardText(ctx context.Context, card discovery.Card) (string, string, *tb.ReplyMarkup) {
	page := card.Page
	text, markup := app.renderDiscoveryCard(card, page)
	preview := app.discoveryCardPreviewURL(card, page)
	if card.View == "settings" || (card.Taste != nil && strings.HasPrefix(card.View, "settings_")) {
		if card.Taste != nil {
			markup = tasteSettingsMarkup(card)
		} else {
			markup = rediscoverSettingsMarkup(card)
		}
	} else if card.View == "settings_more" && card.Kind == "recommend" {
		markup = rediscoverPlatformMoreMarkup(card)
	} else if card.View == "actions" {
		if card.Taste != nil {
			markup = tasteActionsMarkup(card, page)
		} else if card.Kind == "recommend" {
			markup = rediscoverActionsMarkup(card, page)
		}
	} else if card.View == "history" && card.Kind == "recommend" {
		markup = &tb.ReplyMarkup{}
		songCardButtons(markup, card, page)
	}
	if card.View == "detail" && page >= 0 && page < len(card.Tracks) {
		track := card.Tracks[page]
		if note := strings.TrimSpace(track.IngestNote); note != "" {
			text += "\n原因: " + utils.EscapeHTML(utils.TruncateString(note, 160))
		}
		if track.CardAction == discovery.Completed && track.IngestID != "" {
			job, err := app.discovery.Store.Job(ctx, track.IngestID)
			if err == nil && job.User == card.User && job.Chat == card.Chat && job.File != nil {
				text += "\n\n" + utils.EscapeHTML(strings.ToUpper(job.File.Extension))
				if job.File.Bitrate != "" && job.File.Bitrate != "0" {
					text += " · " + utils.EscapeHTML(job.File.Bitrate) + " kbps"
				}
				if job.File.Size > 0 {
					text += fmt.Sprintf(" · %.1f MB", float64(job.File.Size)/(1024*1024))
				}
			}
		}
	}
	return text, preview, markup
}

// showSongSearchRefresh marks a song card as searching without rewriting its
// text, so the current song stays visible while the next one is fetched.
func (app *BotApp) showSongSearchRefresh(ctx context.Context, card discovery.Card, messageID int) error {
	card.Managed = true
	card.MessageID, card.View = messageID, ""
	card.SearchPage, card.Searching = card.Page, true
	return app.discovery.Store.ReplaceCard(ctx, card)
}

func (app *BotApp) finishSongSearch(bot tb.API, token string, user, chat int64, result discovery.Card, notice string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	if token == "" {
		result.Notice = notice
		result.Dirty = true
		card, err := app.discovery.Store.SaveCard(ctx, result)
		if err != nil {
			return err
		}
		return app.paintSongCard(ctx, bot, card)
	}
	card, err := app.discovery.Store.Card(ctx, token, user, chat)
	if err != nil || card.View == "closed" {
		return err
	}
	if len(result.Tracks) > 0 {
		page, view := len(card.Tracks), ""
		if card.Page != card.SearchPage || card.View != "" {
			page, view = card.Page, card.View
		}
		result.Tracks = append(card.Tracks, result.Tracks...)
		result.Token, result.Expires, result.MessageID = card.Token, card.Expires, card.MessageID
		result.Page, result.View = page, view
		card = result
	} else if result.Taste != nil {
		card.Taste = result.Taste
	} else if result.Kind == "recommend" {
		card.FindPlatform, card.AutoPlatform = result.FindPlatform, result.AutoPlatform
	}
	card.Notice, card.Searching = notice, false
	_, _ = app.syncSongCard(ctx, &card)
	return app.paintSongCard(ctx, bot, card)
}

// paintSongCard is called with rediscoverMu held. A failed edit leaves the
// desired page persisted so the background refresh can retry after a restart.
func (app *BotApp) paintSongCard(ctx context.Context, bot tb.API, card discovery.Card) error {
	card.Dirty = true
	if err := app.discovery.Store.ReplaceCard(ctx, card); err != nil {
		return err
	}
	message := &tb.Message{ID: card.MessageID, Chat: &tb.Chat{ID: card.Chat}}
	text, preview, markup := app.managedSongCardText(ctx, card)
	err := editDiscoveryText(bot, message, text, markup, true, preview)
	if err != nil && !strings.Contains(err.Error(), "message to edit not found") && !errors.Is(err, tb.ErrCantEditMessage) {
		return err
	}
	if err != nil {
		card.View = "closed"
	}
	card.Dirty = false
	return app.discovery.Store.ReplaceCard(ctx, card)
}

func (app *BotApp) runSongCardRefresh(ctx context.Context) {
	if err := app.discovery.Store.RecoverSongCardSearches(ctx); err != nil && ctx.Err() == nil {
		utils.WarnWithFormat("[Discovery] 无法恢复中断的歌曲卡片搜索")
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		app.refreshSongCards(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (app *BotApp) refreshSongCards(ctx context.Context) {
	cards, err := app.discovery.Store.ChangedSongCards(ctx)
	if err != nil {
		return
	}
	for _, candidate := range cards {
		if ctx.Err() != nil {
			return
		}
		if app.discovery.Authorized != nil && !app.discovery.Authorized(candidate.User, candidate.Chat) {
			continue
		}
		app.rediscoverMu.Lock()
		card, err := app.discovery.Store.Card(ctx, candidate.Token, candidate.User, candidate.Chat)
		if err == nil && card.View != "closed" && card.View != "overview" {
			changed, err := app.syncSongCard(ctx, &card)
			if err == nil && (changed || card.Dirty) {
				if err := app.paintSongCard(ctx, app.bot, card); err != nil && ctx.Err() == nil {
					utils.WarnWithFormat("[Discovery] 原歌曲卡片刷新失败")
				}
			}
		}
		app.rediscoverMu.Unlock()
	}
}

func (app *BotApp) handleManagedSongAction(c tb.Context, token string, args []string) error {
	if len(args) != 2 {
		return c.Respond(&tb.CallbackResponse{Text: "按钮无效"})
	}
	page, err := strconv.Atoi(args[1])
	if err != nil {
		return c.Respond(&tb.CallbackResponse{Text: "按钮无效"})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.loadManagedSongCard(ctx, c, token)
	if err != nil || page < 0 || page != card.Page || page >= len(card.Tracks) {
		return c.Respond(&tb.CallbackResponse{Text: "卡片已更新或过期，请使用当前按钮"})
	}
	action := args[0]
	if (card.View == "overview" && action != "batch") ||
		(strings.HasPrefix(card.View, "settings") && (action != "close" || card.Kind != "recommend")) ||
		(card.View == "actions" && action != "ignore" && action != "switch" && action != "dismiss" && action != "detail") ||
		(card.View == "batch_actions" && action != "detail" && action != "prev" && action != "next" && action != "batch_back") ||
		(card.View == "history" && (action != "prev" && action != "next")) ||
		(action == "batch" && card.View != "overview") {
		return c.Respond(&tb.CallbackResponse{Text: "请使用当前页面的按钮"})
	}
	if action == "batch" {
		latest, err := app.discovery.Store.FavoriteBatchOverview(ctx, card.User, card.Chat, card.MessageID)
		if err != nil || latest.Token != card.Token {
			return c.Respond(&tb.CallbackResponse{Text: "这批卡片已更新，请使用当前按钮"})
		}
	}
	if err := c.Respond(); err != nil {
		return err
	}
	if _, err := app.syncSongCard(ctx, &card); err != nil {
		card.Notice = "暂时无法读取入库状态，可以稍后再试。"
		return app.paintSongCard(ctx, c.Bot(), card)
	}
	card.Notice = ""
	track := &card.Tracks[page]
	store := app.discovery.Store
	switch action {
	case "batch_more", "batch_back":
		if card.Kind != discovery.FavoriteBatchKind {
			return nil
		}
		card.View = ""
		if action == "batch_more" {
			card.View = "batch_actions"
		}
	case "prev", "next":
		step := 1
		if action == "prev" {
			step = -1
		}
		if target := page + step; target >= 0 && target < len(card.Tracks) {
			card.Page, card.View = target, ""
		}
	case "history":
		if card.Kind != "recommend" || len(card.Tracks) < 2 {
			return nil
		}
		card.View = "history"
	case "detail":
		if card.View == "detail" {
			card.View = ""
		} else {
			card.View = "detail"
		}
	case "close":
		if card.Kind != "recommend" {
			return nil
		}
		card.View, card.Dirty = "closed", false
		if err := store.ReplaceCard(ctx, card); err != nil {
			return err
		}
		return editDiscoveryMessage(c, "已关闭。", nil, false)
	case "overview", "batch":
		if card.Kind != discovery.FavoriteBatchKind {
			return nil
		}
		if action == "overview" {
			return app.showFavoriteBatchOverview(ctx, c, card)
		}
		card.View = ""
	case "download":
		if card.Kind == discovery.FavoriteBatchKind || track.IngestID != "" || (track.CardAction != "" && track.CardAction != discovery.Failed) {
			break
		}
		input := *track
		input.CardAction, input.IngestID, input.IngestNote = "", "", ""
		input.IngestUpdated = 0
		input.SourceCard, input.InlineResult = card.Token, true
		input.TasteRecommended = card.Kind == discovery.TasteCardKind
		var id string
		id, err = store.Enqueue(ctx, card.User, card.Chat, input)
		if err == nil {
			track.IngestID, track.CardAction, track.IngestNote = id, discovery.Queued, ""
		}
	case "ignore", "restore":
		if card.Kind == discovery.FavoriteBatchKind {
			break
		}
		if action == "ignore" && track.CardAction == "" {
			if err = store.Preference(ctx, card.User, *track, true); err == nil {
				track.CardAction = "dismissed"
			}
		} else if action == "restore" && track.CardAction == "dismissed" {
			if err = store.RestorePreference(ctx, card.User, *track); err == nil {
				track.CardAction = ""
			}
		}
		card.View = ""
	case "hold":
		if card.Kind == discovery.FavoriteBatchKind && track.CardAction == discovery.Queued {
			var cancelled bool
			cancelled, err = store.CancelQueued(ctx, track.IngestID, card.User)
			if cancelled {
				track.IngestID, track.CardAction = "", discovery.Ignored
			}
		}
	case "yes", "no":
		if track.CardAction == discovery.NeedsConfirmation {
			err = store.ResolveJob(ctx, track.IngestID, card.User, action == "yes")
		}
		card.View = ""
	case "retry", "dismiss", "switch":
		if track.CardAction != discovery.Failed || track.IngestID == "" {
			break
		}
		card.View = ""
		switch action {
		case "retry":
			_, err = store.RetryJob(ctx, track.IngestID, card.User)
		case "dismiss":
			_, err = store.DismissFailedJob(ctx, track.IngestID, card.User)
		case "switch":
			return app.startSongSourceSwitch(ctx, c.Bot(), card, track.IngestID)
		}
	default:
		return nil
	}
	if err != nil {
		card.Notice = "操作未完成，可以稍后再试。"
	}
	if _, syncErr := app.syncSongCard(ctx, &card); syncErr != nil && card.Notice == "" {
		card.Notice = "暂时无法刷新入库状态。"
	}
	return app.paintSongCard(ctx, c.Bot(), card)
}

func (app *BotApp) startSongSourceSwitch(ctx context.Context, bot tb.API, card discovery.Card, jobID string) error {
	if !app.favoritesCommandMu.TryLock() {
		card.Notice = "另一项收藏操作正在处理，请稍后再试。"
		return app.paintSongCard(ctx, bot, card)
	}
	job, err := app.discovery.Store.Job(ctx, jobID)
	if err != nil || job.User != card.User || job.Chat != card.Chat || job.State != discovery.Failed {
		app.favoritesCommandMu.Unlock()
		return app.paintSongCard(ctx, bot, card)
	}
	card.Notice = "正在寻找同版本音源…"
	if err := app.paintSongCard(ctx, bot, card); err != nil {
		app.favoritesCommandMu.Unlock()
		return err
	}
	app.goDiscovery(func() {
		defer app.favoritesCommandMu.Unlock()
		query, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		alternate, err := app.discovery.ResolveFromAnotherPlatform(query, job.Track)
		notice := ""
		if err != nil {
			notice = "没有找到可确认的同版录音。"
			if errors.Is(err, discovery.ErrRecordingSearchIncomplete) {
				notice = "部分平台搜索未完成，可以稍后再试。"
			}
		} else {
			requeued, retryErr := app.discovery.Store.RetryJobWithSource(query, job, alternate)
			if retryErr != nil {
				notice = "已找到音源，重新排队失败，可以重试。"
			} else if requeued {
				if err := app.discovery.Store.RememberFavorite(query, job.User, alternate); err != nil {
					utils.WarnWithFormat("[Discovery] 换平台来源记录失败")
				}
			}
		}
		save, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		app.rediscoverMu.Lock()
		defer app.rediscoverMu.Unlock()
		current, err := app.discovery.Store.Card(save, card.Token, card.User, card.Chat)
		if err != nil || current.View == "closed" || current.View == "overview" {
			return
		}
		_, _ = app.syncSongCard(save, &current)
		if current.Page == card.Page && current.Tracks[current.Page].IngestID == jobID && current.Notice == card.Notice {
			current.Notice = notice
		}
		_ = app.paintSongCard(save, bot, current)
	})
	return nil
}

func (app *BotApp) saveFavoriteBatch(ctx context.Context, fresh []discovery.FreshFavorite, messageID int, view string) (discovery.Card, error) {
	card := discovery.Card{Kind: discovery.FavoriteBatchKind, Managed: true, User: fresh[0].User, Chat: fresh[0].Chat, MessageID: messageID, View: view}
	for _, item := range fresh {
		track := item.Track
		track.IngestID, track.CardAction = item.JobID, discovery.Queued
		card.Tracks = append(card.Tracks, track)
	}
	_, _ = app.syncSongCard(ctx, &card)
	return app.discovery.Store.SaveCard(ctx, card)
}

func (app *BotApp) saveManualFavoriteBatch(c tb.Context, fresh []discovery.FreshFavorite) {
	if len(fresh) == 0 || c.Message() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	previous, _ := app.discovery.Store.FavoriteBatchOverview(ctx, fresh[0].User, fresh[0].Chat, c.Message().ID)
	if _, err := app.saveFavoriteBatch(ctx, fresh, c.Message().ID, "overview"); err != nil {
		utils.WarnWithFormat("[Discovery] 无法保存手动同步的收藏批次")
		return
	}
	if previous.Token != "" {
		previous.View = "closed"
		_ = app.discovery.Store.ReplaceCard(ctx, previous)
	}
}

func (app *BotApp) addFavoriteBatchShortcut(c tb.Context, markup *tb.ReplyMarkup) {
	if c.Callback() == nil || c.Message() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	card, err := app.discovery.Store.FavoriteBatchOverview(ctx, c.Sender().ID, c.Chat().ID, c.Message().ID)
	if err == nil {
		favoriteBatchOverviewMarkup(markup, card)
	}
}

func (app *BotApp) sendFavoriteBatch(fresh []discovery.FreshFavorite) error {
	if len(fresh) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.saveFavoriteBatch(ctx, fresh, 0, "")
	if err != nil {
		return err
	}
	text, preview, markup := app.managedSongCardText(ctx, card)
	encoded, err := telegramReplyMarkup(markup)
	if err != nil {
		return err
	}
	raw, err := app.bot.Raw("sendMessage", map[string]any{
		"chat_id": card.Chat, "text": text, "parse_mode": string(tb.ModeHTML),
		"disable_notification": true, "link_preview_options": discoveryLinkPreview(preview), "reply_markup": encoded,
	})
	if err != nil {
		return err
	}
	var response struct {
		Result tb.Message `json:"result"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Result.ID <= 0 {
		return errors.New("Telegram 未返回收藏卡片消息编号")
	}
	card.MessageID = response.Result.ID
	return app.discovery.Store.ReplaceCard(ctx, card)
}

func favoriteBatchOverviewMarkup(markup *tb.ReplyMarkup, card discovery.Card) {
	for i, row := range markup.InlineKeyboard {
		for j, button := range row {
			if button.Data == "favorites|menu" {
				markup.InlineKeyboard[i][j] = *songCardButton(markup, card, "查看本批", "batch", card.Page).Inline()
				return
			}
		}
	}
	appendDiscoveryRows(markup, markup.Row(songCardButton(markup, card, "查看本批", "batch", card.Page)))
}

func (app *BotApp) showFavoriteBatchOverview(ctx context.Context, c tb.Context, card discovery.Card) error {
	text, markup, err := app.renderFavorites(ctx, card.User)
	if err != nil {
		return err
	}
	favoriteBatchOverviewMarkup(markup, card)
	card.View, card.Dirty = "overview", false
	if err := app.discovery.Store.ReplaceCard(ctx, card); err != nil {
		return err
	}
	return editDiscoveryText(c.Bot(), c.Message(), text, markup, true, "")
}
