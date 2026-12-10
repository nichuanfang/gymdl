package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/musicrag"
	"github.com/nichuanfang/gymdl/internal/netease"
	"github.com/nichuanfang/gymdl/internal/qqmusic"
	"github.com/nichuanfang/gymdl/internal/storage"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

const discoveryCallbackUnique = "discovery"

var discoveryEndpoint = tb.InlineButton{Unique: discoveryCallbackUnique}

func (app *BotApp) initDiscovery() {
	store, err := discovery.Open(storage.DefaultDatabasePath)
	if err != nil {
		utils.WarnWithFormat("[Discovery] 初始化失败: %v", err)
		return
	}
	web.EnsureAgentRuntime(app.cfg)
	settings := app.cfg.Favorites
	if settings == nil {
		settings = &config.FavoritesConfig{PollIntervalMinutes: 10, SummaryIntervalMinutes: 30}
	}
	taste := discovery.NewTasteSources(app.cfg, func(ctx context.Context) ([]musicrag.Song, error) {
		index, err := openMusicRAG()
		if err != nil {
			return nil, err
		}
		return index.Ready(ctx)
	})
	taste.HistoryOwner = tasteHistoryOwner(app.cfg.Telegram)
	app.discovery = &discovery.Service{Store: store, Provider: &discovery.Providers{Config: app.cfg}, Library: &discovery.NavidromeLibrary{Config: app.cfg.PlaylistOrganizer, Logger: utils.Logger()}, Enabled: settings.Enable, PollInterval: time.Duration(settings.PollIntervalMinutes) * time.Minute, SummaryInterval: time.Duration(settings.SummaryIntervalMinutes) * time.Minute,
		Taste: taste, SlowNetease: true,
		History: func(ctx context.Context) ([]discovery.Track, error) {
			if app.cfg.AI == nil {
				return nil, fmt.Errorf("尚未配置收听历史")
			}
			return discovery.LoadHistory(ctx, app.cfg.AI.HistoryDSN, app.cfg.AI.HistoryTable)
		},
		Authorized: func(user, chat int64) bool {
			if user != chat || app.cfg.Telegram == nil {
				return false
			}
			for _, id := range app.cfg.Telegram.AllowedUsers {
				if id == strconv.FormatInt(user, 10) {
					return true
				}
			}
			return false
		},
		Pending: func(ctx context.Context, t discovery.Track) (bool, error) {
			return discovery.PendingTrack(ctx, app.musicDedupe, t)
		},
		Download: func(ctx context.Context, t discovery.Track) (discovery.DownloadResult, error) {
			return discovery.Download(ctx, app.cfg, app.musicDedupe, t)
		},
		OnError: func(err error) { utils.WarnWithFormat("[Discovery] 队列处理失败，将恢复任务: %v", err) },
		Notify: func(chat int64, text string) error {
			_, err := app.bot.Send(tb.ChatID(chat), text, tb.ModeHTML)
			return err
		},
		NotifyIngested:      app.sendDiscoveryIngested,
		NotifyFavoriteBatch: app.sendFavoriteBatch,
	}
}

func (app *BotApp) sendDiscoveryIngested(job discovery.Job) error {
	if job.Track.InlineResult {
		return nil
	}
	if app.updateIngestedSongCard(job) {
		return nil
	}
	if app.jobBelongsToTasteCard(job) {
		utils.WarnWithFormat("[Discovery] 猜你喜欢原卡片暂时不可用，保留原消息作为唯一结果位置 job=%s", job.ID)
		return nil
	}
	return app.deliverIngestedSong(job)
}

func (app *BotApp) jobBelongsToTasteCard(job discovery.Job) bool {
	if job.Track.TasteRecommended {
		return true
	}
	if app == nil || app.discovery == nil || app.discovery.Store == nil || strings.TrimSpace(job.Track.SourceCard) == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.discovery.Store.Card(ctx, job.Track.SourceCard, job.User, job.Chat)
	return err == nil && card.Kind == discovery.TasteCardKind
}

func (app *BotApp) deliverIngestedSong(job discovery.Job) error {
	song := &music.SongInfo{
		SongName: job.Track.Title, SongArtists: job.Track.Artist, SongAlbum: job.Track.Album,
		MusicPath: job.File.Path, Tidy: job.File.Storage, FileExt: job.File.Extension,
		MusicSize: job.File.Size, Bitrate: job.File.Bitrate,
	}
	token, markup := app.musicActionMarkup(song, job.Track.URL)
	heading := "遗珠入库成功！"
	if job.Track.TasteRecommended {
		heading = "推荐歌曲入库成功！"
	}
	text := fmt.Sprintf("🎉 <b>%s</b>\n\n🎵 <b>%s</b>\n🎤 %s\n💿 %s\n🎧 %s", heading,
		musicSourceLabel(song.SongName), musicSourceLabel(song.SongArtists), musicSourceLabel(song.SongAlbum),
		utils.EscapeHTML(strings.ToUpper(song.FileExt)))
	if song.Bitrate != "" && song.Bitrate != "0" {
		text += " · " + utils.EscapeHTML(song.Bitrate) + " kbps"
	}
	message, err := app.bot.Send(tb.ChatID(job.Chat), text, tb.ModeHTML, markup)
	if err != nil {
		return err
	}
	app.setMusicActionMessages([]string{token}, message, markup, job.User, job.Chat)
	return nil
}

func (app *BotApp) updateIngestedSongCard(job discovery.Job) bool {
	if app.bot == nil || app.discovery == nil || app.discovery.Store == nil || job.Track.SourceCard == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.discovery.Store.Card(ctx, job.Track.SourceCard, job.User, job.Chat)
	if err == nil && card.Managed {
		return true
	}
	if err != nil || !card.IsSongCard() || card.MessageID <= 0 || card.Page < 0 || card.Page >= len(card.Tracks) ||
		card.Tracks[card.Page].IngestID != job.ID {
		return false
	}
	updateRediscoverTrack(&card.Tracks[card.Page], job)
	message := &tb.Message{ID: card.MessageID, Chat: &tb.Chat{ID: card.Chat}}
	text, markup := app.renderDiscoveryCard(card, card.Page)
	if err := editDiscoveryText(app.bot, message, text, markup, true, app.discoveryCardPreviewURL(card, card.Page)); err != nil {
		utils.WarnWithFormat("[Discovery] 原歌曲卡片未能显示入库结果，改发成功通知: %v", err)
		return false
	}
	if err := app.discovery.Store.ReplaceCard(ctx, card); err != nil {
		utils.WarnWithFormat("[Discovery] 保存歌曲卡片入库结果失败: %v", err)
	}
	return true
}

func (app *BotApp) holdOffFavoriteDownload(c tb.Context, jobID string) error {
	if c.Sender() == nil || c.Chat() == nil {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已经不能操作", ShowAlert: true})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	job, err := app.discovery.Store.Job(ctx, jobID)
	if err != nil || job.User != c.Sender().ID || job.Chat != c.Chat().ID {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已经不能操作", ShowAlert: true})
	}
	if job.State != discovery.Queued {
		return c.Respond(&tb.CallbackResponse{Text: "已经开始处理，不能从这张卡片撤回", ShowAlert: true})
	}
	cancelled, err := app.discovery.Store.CancelQueued(ctx, jobID, c.Sender().ID)
	if err != nil || !cancelled {
		return c.Respond(&tb.CallbackResponse{Text: "已经开始处理，不能从这张卡片撤回", ShowAlert: true})
	}
	if err = c.Respond(&tb.CallbackResponse{Text: "已取消下载"}); err != nil {
		return err
	}
	text := discovery.FreshCardText(job.Track.Platform, job.Track, "已取消，不会下载。")
	return editDiscoveryText(c.Bot(), c.Message(), text, &tb.ReplyMarkup{}, true, app.discoveryCardPreviewURL(discovery.Card{Tracks: []discovery.Track{job.Track}}, 0))
}

func (app *BotApp) viewIngestedSong(c tb.Context, jobID string) error {
	if c.Sender() == nil || c.Chat() == nil {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期，请重新找一首", ShowAlert: true})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	job, err := app.discovery.Store.Job(ctx, jobID)
	if err != nil || job.User != c.Sender().ID || job.Chat != c.Chat().ID || job.State != discovery.Completed || job.File == nil {
		return c.Respond(&tb.CallbackResponse{Text: "入库卡片还没准备好", ShowAlert: true})
	}
	if err = c.Respond(); err != nil {
		return err
	}
	return app.deliverIngestedSong(job)
}

func (app *BotApp) discoveryAuthorized(c tb.Context) bool {
	if c.Sender() == nil || c.Chat() == nil || c.Chat().Type != tb.ChatPrivate || app.cfg == nil || app.cfg.Telegram == nil {
		return false
	}
	for _, allowed := range app.cfg.Telegram.AllowedUsers {
		if allowed == strconv.FormatInt(c.Sender().ID, 10) {
			return true
		}
	}
	return false
}

func (app *BotApp) discoveryAvailable(c tb.Context) error {
	if !app.discoveryAuthorized(c) {
		return fmt.Errorf("请由授权用户在私聊中操作")
	}
	if app.discovery == nil {
		return fmt.Errorf("曲库和收藏数据暂不可用，请检查数据库")
	}
	return nil
}

func (app *BotApp) RediscoverCommand(c tb.Context) error {
	if err := app.discoveryAvailable(c); err != nil {
		return c.Send(err.Error())
	}
	platform := rediscoverAutoPlatform()
	return app.startRediscover(c, platform, []string{"source", platform, "1"}, true)
}

var rediscoverPlatformPicker = func() string {
	if time.Now().UnixNano()&1 == 0 {
		return "netease"
	}
	return "qq"
}

func rediscoverAutoPlatform() string {
	platform := rediscoverPlatformPicker()
	if platform != "netease" && platform != "qq" {
		return "netease"
	}
	return platform
}

func discoveryPlatformMenu() (string, *tb.ReplyMarkup) {
	markup := &tb.ReplyMarkup{}
	appendDiscoveryRows(markup,
		markup.Row(markup.Data("网易云", discoveryCallbackUnique, "source", "netease"), markup.Data("QQ 音乐", discoveryCallbackUnique, "source", "qq")),
		markup.Row(markup.Data(discoveryAutoPlatformLabel, discoveryCallbackUnique, "find_auto", "1")),
		markup.Row(markup.Data("YouTube", discoveryCallbackUnique, "source", "youtube"), markup.Data("收藏同步", discoveryCallbackUnique, "favorites", "menu")),
		markup.Row(markup.Data("取消", discoveryCallbackUnique, "cancel", "menu")),
	)
	return "🎵 找回遗珠\n\n从听歌记录和收藏里，找一首曲库还没有的歌。\n选一个平台开始：", markup
}

func rediscoverMenuMore() (string, *tb.ReplyMarkup) {
	markup := &tb.ReplyMarkup{}
	appendDiscoveryRows(markup,
		markup.Row(markup.Data("YouTube", discoveryCallbackUnique, "source", "youtube")),
		markup.Row(markup.Data("收藏同步", discoveryCallbackUnique, "favorites", "menu")),
		markup.Row(markup.Data("取消", discoveryCallbackUnique, "cancel", "menu"), markup.Data("返回找回遗珠", discoveryCallbackUnique, "source", "menu")),
	)
	return "🎵 找回遗珠 · 更多\n\n其他平台与常用入口", markup
}

func otherDiscoveryPlatform(platform string) string {
	if platform == "qq" {
		return "netease"
	}
	return "qq"
}

func validRediscoverPlatform(platform string) bool {
	return platform == "netease" || platform == "qq" || platform == "youtube"
}

func validRediscoverLimit(limit int) bool {
	return limit == 1
}

func (app *BotApp) goDiscovery(fn func()) {
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				utils.WarnWithFormat("[Discovery] 后台操作失败: %v", recovered)
			}
		}()
		fn()
	}()
}

func (app *BotApp) startRediscover(c tb.Context, platform string, args []string, autoPlatform bool) error {
	if (len(args) != 3 && len(args) != 4) || !validRediscoverPlatform(platform) {
		return c.Respond(&tb.CallbackResponse{Text: "平台不对，重选一下吧", ShowAlert: true})
	}
	limit, err := strconv.Atoi(args[2])
	if err != nil || !validRediscoverLimit(limit) {
		return c.Respond(&tb.CallbackResponse{Text: "重新点一下找回吧", ShowAlert: true})
	}
	if !app.rediscoverCommandMu.TryLock() {
		if c.Callback() == nil {
			return c.Send("上一首还在找，稍等一下。")
		}
		return c.Respond(&tb.CallbackResponse{Text: "上一首还在找，稍等一下", ShowAlert: true})
	}
	utils.InfoWithFormat("[Discovery] 找回遗珠开始 平台=%s", aichat.PlatformLabel(platform))
	if c.Message() == nil || c.Sender() == nil || c.Chat() == nil {
		app.rediscoverCommandMu.Unlock()
		return c.Send("找不到原来的消息，请重新发送 /rediscover。")
	}
	progress := fmt.Sprintf("⌛ 正在从%s帮你找歌…", aichat.PlatformLabel(platform))
	if autoPlatform {
		progress = "⌛ 正在帮你找遗珠…"
	}
	user, chat := c.Sender().ID, c.Chat().ID
	api, message := contextBot(c), c.Message()
	previousToken := ""
	var seenTracks []discovery.Track
	sameMessage := c.Callback() != nil
	if c.Callback() != nil && len(args) != 4 {
		if err = c.Respond(&tb.CallbackResponse{Text: "正在找歌…"}); err != nil {
			app.rediscoverCommandMu.Unlock()
			return err
		}
	}
	if c.Callback() == nil {
		if api == nil {
			app.rediscoverCommandMu.Unlock()
			return c.Send("暂时无法发送查找进度，请重试。")
		}
		message, err = api.Send(c.Chat(), progress)
		if err != nil {
			app.rediscoverCommandMu.Unlock()
			return err
		}
		sameMessage = true
	} else if len(args) == 4 {
		lookup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		app.rediscoverMu.Lock()
		previous, loadErr := app.discovery.Store.Card(lookup, args[3], user, chat)
		if loadErr != nil || previous.Kind != "recommend" || previous.View == "closed" || (previous.MessageID != 0 && previous.MessageID != message.ID) {
			app.rediscoverMu.Unlock()
			app.rediscoverCommandMu.Unlock()
			return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期，请重新发送 /rediscover"})
		}
		previousToken = previous.Token
		seenTracks = previous.Tracks
		err = c.Respond(&tb.CallbackResponse{Text: "正在找歌…"})
		if err == nil {
			err = app.showSongSearchRefresh(lookup, previous, message.ID)
		}
		app.rediscoverMu.Unlock()
	} else if args[0] == "find" && api != nil {
		// Legacy result buttons carry no card token. Leave their message
		// available to any old download that is still updating it.
		sameMessage = false
	} else {
		err = editDiscoveryMessage(c, progress, nil, false)
	}
	if !sameMessage {
		if api == nil {
			err = errors.New("无法发送下一张遗珠卡片")
		} else {
			message, err = api.Send(c.Chat(), progress)
		}
	}
	if err != nil {
		app.rediscoverCommandMu.Unlock()
		return err
	}
	app.goDiscovery(func() {
		defer app.rediscoverCommandMu.Unlock()
		started := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		preferred := platform
		var batch discovery.RediscoverBatch
		var findErr error
		if autoPlatform {
			first, stop := context.WithTimeout(ctx, 25*time.Second)
			batch, findErr = app.discovery.RediscoverAfter(first, user, preferred, limit, seenTracks)
			stop()
			if len(batch.Tracks) == 0 {
				other := otherDiscoveryPlatform(preferred)
				second, stop := context.WithTimeout(ctx, 25*time.Second)
				fallback, fallbackErr := app.discovery.RediscoverAfter(second, user, other, limit, seenTracks)
				stop()
				if len(fallback.Tracks) > 0 {
					batch, findErr, platform = fallback, nil, other
				} else if fallbackErr != nil {
					findErr = fallbackErr
				} else if batch.Unavailable > 0 || fallback.Unavailable > 0 {
					findErr = discovery.ErrRecordingSearchIncomplete
				}
			}
		} else {
			batch, findErr = app.discovery.RediscoverAfter(ctx, user, platform, limit, seenTracks)
		}
		card := discovery.Card{User: user, Chat: chat, Kind: "recommend", MessageID: message.ID,
			Requested: limit, AutoPlatform: autoPlatform, FindPlatform: platform, Managed: true}
		finish := func(notice string) {
			if err := app.finishSongSearch(api, previousToken, user, chat, card, notice); err != nil {
				utils.WarnWithFormat("[Discovery] 展示遗珠失败")
			}
		}
		if findErr != nil {
			utils.WarnWithFormat("[Discovery] 找回遗珠失败 平台=%s 耗时=%s", aichat.PlatformLabel(platform), time.Since(started).Round(time.Millisecond))
			finish("这次没能完成查找，可以再试一次。")
			return
		}
		if len(batch.Tracks) == 0 {
			utils.InfoWithFormat("[Discovery] 找回遗珠结束 平台=%s 找到=0 曲库已有=%d 入库相关跳过=%d 最近看过=%d 已排除=%d 版本未确认=%d 不可用=%d 耗时=%s",
				aichat.PlatformLabel(platform), batch.SkippedOwned, batch.SkippedPending+batch.SkippedQueued, batch.SkippedShown,
				batch.SkippedDismissed+batch.SkippedOther, batch.Unconfirmed+batch.Unavailable, batch.Unavailable,
				time.Since(started).Round(time.Millisecond))
			notice := rediscoverEmptyCopy(platform, batch)
			if autoPlatform {
				notice = "网易云和 QQ 音乐暂时都没有找到合适的遗珠。"
			} else if batch.Unavailable > 0 && batch.Unconfirmed == 0 {
				notice = "暂时无法完成" + aichat.PlatformLabel(platform) + "的版本核对，可以再找一次。"
			}
			finish(notice)
			return
		}
		card.Tracks = batch.Tracks
		card.LibraryStale, card.LibrarySnapshotAt = batch.LibraryStale, batch.LibrarySnapshotUnix()
		if err := app.finishSongSearch(api, previousToken, user, chat, card, ""); err != nil {
			utils.WarnWithFormat("[Discovery] 展示遗珠失败")
			return
		}
		utils.InfoWithFormat("[Discovery] 找回遗珠结束 平台=%s 首选=%s 找到=%d 曲库已有=%d 最近看过=%d 版本未确认=%d 耗时=%s",
			aichat.PlatformLabel(platform), aichat.PlatformLabel(preferred), len(batch.Tracks), batch.SkippedOwned, batch.SkippedShown,
			batch.Unconfirmed+batch.Unavailable, time.Since(started).Round(time.Millisecond))
		storeCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, track := range batch.Tracks {
			if err := app.discovery.Store.Preference(storeCtx, user, track, false); err != nil {
				utils.WarnWithFormat("[Discovery] 记录已展示的遗珠失败: %v", err)
			}
		}
		app.discovery.WarmRediscover(user, platform, batch.Tracks[0])
	})
	return nil
}

const discoveryPageSize = 1

func (app *BotApp) renderDiscoveryCard(card discovery.Card, page int) (string, *tb.ReplyMarkup) {
	return discoveryRecommendationCard(card, page)
}

func discoveryRecommendationCard(card discovery.Card, page int) (string, *tb.ReplyMarkup) {
	if page < 0 || page >= len(card.Tracks) {
		page = 0
	}
	markup := &tb.ReplyMarkup{}
	if len(card.Tracks) == 0 {
		if card.Taste != nil {
			appendTasteActions(markup, card, 0)
			return "🎵 <b>猜你喜欢</b>\n\n" + tasteSeedLine(card) + utils.EscapeHTML(card.Taste.Notice), markup
		}
		if card.Kind == "recommend" {
			appendRediscoverActions(markup, card, 0)
			notice := card.Notice
			if notice == "" {
				notice = "可以再找一次或换个平台。"
			}
			return "🎵 <b>遗珠</b>\n\n" + utils.EscapeHTML(notice), markup
		}
		text := rediscoverHeading(nil)
		if line := rediscoverShortfallLine(card); line != "" {
			text += "\n" + line
		}
		return text, markup
	}
	track := card.Tracks[page]
	var text strings.Builder
	heading := rediscoverHeading(card.Tracks)
	if card.Managed && card.Kind == "recommend" {
		heading = "遗珠 · " + aichat.PlatformLabel(track.Platform)
	}
	if card.Kind == discovery.FavoriteBatchKind {
		heading = "收藏同步 · " + aichat.PlatformLabel(track.Platform)
	}
	if card.Taste != nil {
		heading = "猜你喜欢 · " + aichat.PlatformLabel(track.Platform)
	}
	fmt.Fprintf(&text, "🎵 <b>%s</b>\n", utils.EscapeHTML(heading))
	text.WriteString("──────────────────\n")
	if line := tasteSeedLine(card); line != "" {
		text.WriteString(line)
	}
	if card.Taste != nil {
		if scene := strings.TrimSpace(card.Taste.Request.Filter.Scene); scene != "" {
			fmt.Fprintf(&text, "场景: %s\n", utils.EscapeHTML(utils.TruncateString(scene, 16)))
		}
	}
	if notice := rediscoverLibrarySnapshotNotice(card.LibraryStale, card.LibrarySnapshotAt); notice != "" {
		fmt.Fprintf(&text, "%s\n", utils.EscapeHTML(notice))
	}
	fmt.Fprintf(&text, "歌曲: %s\n", discoveryListenTitle(track.Title, track.URL))
	if artist := strings.TrimSpace(track.Artist); artist != "" {
		fmt.Fprintf(&text, "艺人: %s\n", utils.EscapeHTML(utils.TruncateString(artist, 32)))
	}
	if album := strings.TrimSpace(track.Album); album != "" {
		fmt.Fprintf(&text, "专辑: %s\n", utils.EscapeHTML(utils.TruncateString(album, 32)))
	}
	if track.Plays > 0 {
		fmt.Fprintf(&text, "次数: %d次\n", track.Plays)
	}
	if card.Managed && card.Kind == "recommend" && track.CardAction == "" {
		switch {
		case track.Favorite:
			text.WriteString("\n💡 来自你的收藏，曲库还没有\n")
		case track.Plays > 0:
			text.WriteString("\n💡 来自你的收听记录，曲库还没有\n")
		}
	}
	statusTrack := track
	if card.Managed {
		statusTrack.IngestNote = ""
	}
	if status := rediscoverDecision(statusTrack); status != "" {
		if card.Managed && track.CardAction == discovery.PendingUpload {
			status = "☁️ 待上传或曲库确认"
		}
		text.WriteByte('\n')
		fmt.Fprintf(&text, "%s\n", status)
	}
	if card.Managed {
		if card.Notice != "" {
			fmt.Fprintf(&text, "\n%s\n", utils.EscapeHTML(utils.TruncateString(strings.Join(strings.Fields(card.Notice), " "), 150)))
		}
		songCardButtons(markup, card, page)
	} else {
		discoverySongButtons(markup, card, page)
	}
	return strings.TrimRight(text.String(), "\n"), markup
}

// discoverySongButtons keeps each song's actions on its recommendation card.
func discoverySongButtons(markup *tb.ReplyMarkup, card discovery.Card, page int) {
	if page < 0 || page >= len(card.Tracks) {
		return
	}
	track := card.Tracks[page]
	index := strconv.Itoa(page)
	if track.CardAction == "" && card.Kind == discovery.FavoriteBatchKind {
		appendDiscoveryRows(markup, markup.Row(
			markup.Data("入库", discoveryCallbackUnique, "download", card.Token, index),
			markup.Data("不再推荐", discoveryCallbackUnique, "ignore", card.Token, index),
		))
	}
	if track.CardAction == discovery.NeedsConfirmation && track.IngestID != "" {
		appendDiscoveryRows(markup, markup.Row(
			markup.Data("确认入库", discoveryCallbackUnique, "card_yes", card.Token, index),
			markup.Data("不再处理", discoveryCallbackUnique, "card_no", card.Token, index),
		))
	}
	if track.CardAction == "dismissed" {
		appendDiscoveryRows(markup, markup.Row(
			markup.Data("恢复推荐", discoveryCallbackUnique, "restore", card.Token, index),
		))
	}
	if track.CardAction == discovery.Completed && track.IngestID != "" {
		appendDiscoveryRows(markup, markup.Row(
			markup.Data("查看歌曲", discoveryCallbackUnique, "view", track.IngestID),
		))
	}
	if track.CardAction == discovery.Failed && track.IngestID != "" {
		appendDiscoveryRows(markup, markup.Row(
			markup.Data("查看入库异常", discoveryCallbackUnique, "failed_song", track.IngestID),
		))
	}
	if card.Taste != nil {
		appendTasteActions(markup, card, page)
		return
	}
	if card.Kind == discovery.FavoriteBatchKind {
		next := markup.Data("换一首", discoveryCallbackUnique, "find", track.Platform, strconv.Itoa(rediscoverCardRequested(card)), card.Token)
		if card.AutoPlatform {
			next = markup.Data("换一首", discoveryCallbackUnique, "find_auto", strconv.Itoa(rediscoverCardRequested(card)), card.Token)
		}
		appendDiscoveryRows(markup, markup.Row(next,
			markup.Data("更多设置", discoveryCallbackUnique, "rediscover_settings", card.Token),
			markup.Data("取消", discoveryCallbackUnique, "cancel", card.Token),
		))
		return
	}
	appendRediscoverActions(markup, card, page)
}

func (app *BotApp) showRediscoverSettings(c tb.Context, token string) error {
	if c.Sender() == nil || c.Chat() == nil || c.Message() == nil {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期", ShowAlert: true})
	}
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.discovery.Store.Card(context.Background(), token, c.Sender().ID, c.Chat().ID)
	if err != nil || card.Kind != "recommend" || card.View == "closed" || (card.MessageID != 0 && card.MessageID != c.Message().ID) {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期", ShowAlert: true})
	}
	if err := c.Respond(); err != nil {
		return err
	}
	if card.Managed {
		card.View = "settings"
		return app.paintSongCard(context.Background(), c.Bot(), card)
	}
	text, _ := app.renderDiscoveryCard(card, card.Page)
	return app.editDiscoveryCard(c, card, card.Page, text, rediscoverSettingsMarkup(card), true)
}

func (app *BotApp) showRediscoverActions(c tb.Context, token string) error {
	if c.Sender() == nil || c.Chat() == nil || c.Message() == nil {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期", ShowAlert: true})
	}
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.discovery.Store.Card(context.Background(), token, c.Sender().ID, c.Chat().ID)
	if err != nil || card.Kind != "recommend" || card.View == "closed" || (card.MessageID != 0 && card.MessageID != c.Message().ID) {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期", ShowAlert: true})
	}
	if err := c.Respond(); err != nil {
		return err
	}
	if card.Managed {
		card.View = "actions"
		return app.paintSongCard(context.Background(), c.Bot(), card)
	}
	text, _ := app.renderDiscoveryCard(card, card.Page)
	markup := rediscoverActionsMarkup(card, card.Page)
	return app.editDiscoveryCard(c, card, card.Page, text, markup, true)
}

func (app *BotApp) showRediscoverPlatformMore(c tb.Context, token string) error {
	if c.Sender() == nil || c.Chat() == nil || c.Message() == nil {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期", ShowAlert: true})
	}
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.discovery.Store.Card(context.Background(), token, c.Sender().ID, c.Chat().ID)
	if err != nil || card.Kind != "recommend" || card.View == "closed" || (card.MessageID != 0 && card.MessageID != c.Message().ID) {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期", ShowAlert: true})
	}
	if err := c.Respond(); err != nil {
		return err
	}
	if card.Managed {
		card.View = "settings_more"
		return app.paintSongCard(context.Background(), c.Bot(), card)
	}
	text, _ := app.renderDiscoveryCard(card, card.Page)
	return app.editDiscoveryCard(c, card, card.Page, text, rediscoverPlatformMoreMarkup(card), true)
}

func rediscoverSettingsMarkup(card discovery.Card) *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	platform := card.FindPlatform
	if platform == "" && card.Page >= 0 && card.Page < len(card.Tracks) {
		platform = card.Tracks[card.Page].Platform
	}
	button := func(label, value string) tb.Btn {
		return markup.Data(discoverySelectedLabel(label, !card.AutoPlatform && platform == value), discoveryCallbackUnique, "rediscover_platform", card.Token, value)
	}
	markup.Inline(
		markup.Row(
			button("网易云", "netease"),
			button("QQ 音乐", "qq"),
		),
		markup.Row(button("YouTube", "youtube")),
		markup.Row(markup.Data(discoverySelectedLabel(discoveryAutoPlatformLabel, card.AutoPlatform), discoveryCallbackUnique, "find_auto", "1", card.Token)),
		markup.Row(markup.Data("返回歌曲卡片", discoveryCallbackUnique, "rediscover_back", card.Token)),
	)
	return markup
}

func rediscoverPlatformMoreMarkup(card discovery.Card) *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	markup.Inline(
		markup.Row(markup.Data(discoverySelectedLabel(discoveryAutoPlatformLabel, card.AutoPlatform), discoveryCallbackUnique, "find_auto", "1", card.Token)),
		markup.Row(markup.Data(discoverySelectedLabel("YouTube", !card.AutoPlatform && card.FindPlatform == "youtube"), discoveryCallbackUnique, "rediscover_platform", card.Token, "youtube")),
		markup.Row(markup.Data("返回平台设置", discoveryCallbackUnique, "rediscover_platform_back", card.Token),
			markup.Data("返回歌曲卡片", discoveryCallbackUnique, "rediscover_back", card.Token)),
	)
	return markup
}

func (app *BotApp) showRediscoverCard(c tb.Context, token string) error {
	if c.Sender() == nil || c.Chat() == nil || c.Message() == nil {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期", ShowAlert: true})
	}
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := app.discovery.Store.Card(context.Background(), token, c.Sender().ID, c.Chat().ID)
	if err != nil || card.Kind != "recommend" || card.View == "closed" || (card.MessageID != 0 && card.MessageID != c.Message().ID) {
		return c.Respond(&tb.CallbackResponse{Text: "这张卡片已过期", ShowAlert: true})
	}
	if err := c.Respond(); err != nil {
		return err
	}
	if card.Managed {
		card.View = ""
		_, _ = app.syncSongCard(context.Background(), &card)
		return app.paintSongCard(context.Background(), c.Bot(), card)
	}
	text, markup := app.renderDiscoveryCard(card, card.Page)
	return app.editDiscoveryCard(c, card, card.Page, text, markup, true)
}

func rediscoverCardRequested(card discovery.Card) int {
	if validRediscoverLimit(card.Requested) {
		return card.Requested
	}
	return 1
}

func allRediscoverSettled(tracks []discovery.Track) bool {
	if len(tracks) == 0 {
		return false
	}
	for _, track := range tracks {
		if !rediscoverSettled(track.CardAction) {
			return false
		}
	}
	return true
}

func rediscoverCardPlatform(tracks []discovery.Track) string {
	for _, track := range tracks {
		if validRediscoverPlatform(track.Platform) {
			return track.Platform
		}
	}
	return ""
}

func rediscoverHeading(tracks []discovery.Track) string {
	platform := ""
	for _, track := range tracks {
		if track.Platform == "" {
			continue
		}
		if platform == "" {
			platform = track.Platform
			continue
		}
		if platform != track.Platform {
			return "遗珠"
		}
	}
	if platform == "" {
		return "遗珠"
	}
	return "遗珠 · " + aichat.PlatformLabel(platform)
}

func rediscoverDuration(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

func rediscoverDecision(track discovery.Track) string {
	switch track.CardAction {
	case "":
		return ""
	case "dismissed":
		return "🚫 不再推荐"
	case discovery.Queued:
		return "🕒 排队中..."
	case discovery.Running:
		return "⏳ 正在整理入库..."
	case discovery.PendingUpload:
		return "☁️ 等待上传..."
	case discovery.Completed:
		return "✅ 已入库"
	case discovery.Owned:
		return "✅ 曲库已有"
	case discovery.NeedsConfirmation:
		return "⚠️ 待确认"
	case discovery.Ignored:
		return "已跳过"
	case discovery.Failed:
		return "⚠️ 入库失败"
	default:
		return ""
	}
}

func rediscoverTrackFields(track discovery.Track) string {
	var text strings.Builder
	fmt.Fprintf(&text, "歌曲: %s\n", discoveryListenTitle(track.Title, track.URL))
	if artist := strings.TrimSpace(track.Artist); artist != "" {
		fmt.Fprintf(&text, "艺人: %s\n", utils.EscapeHTML(utils.TruncateString(artist, 32)))
	}
	if album := strings.TrimSpace(track.Album); album != "" {
		fmt.Fprintf(&text, "专辑: %s\n", utils.EscapeHTML(utils.TruncateString(album, 32)))
	}
	if duration := rediscoverDuration(track.Duration); duration != "" {
		fmt.Fprintf(&text, "时长: %s\n", duration)
	}
	return text.String()
}

func discoveryJobCardHeading(label string, track discovery.Track) string {
	heading := label
	if platform := strings.TrimSpace(track.Platform); platform != "" {
		heading += " · " + aichat.PlatformLabel(platform)
	}
	return fmt.Sprintf("🎵 <b>%s</b>\n──────────────────\n", utils.EscapeHTML(heading))
}

func discoveryJobCardStatus(status, note string, noteLimit int) string {
	var text strings.Builder
	fmt.Fprintf(&text, "\n\n%s", status)
	if note = strings.TrimSpace(note); note != "" {
		fmt.Fprintf(&text, "\n原因: %s", utils.EscapeHTML(utils.TruncateString(note, noteLimit)))
	}
	return text.String()
}

func rediscoverNeedsConfirmation(tracks []discovery.Track) bool {
	for _, track := range tracks {
		if track.CardAction == discovery.NeedsConfirmation {
			return true
		}
	}
	return false
}

func rediscoverSettled(action string) bool {
	switch action {
	case discovery.Completed, discovery.Owned, discovery.Failed, discovery.Ignored, discovery.NeedsConfirmation, "dismissed":
		return true
	default:
		return false
	}
}

type rediscoverSkipCounts struct {
	Owned, Unconfirmed, Shown, Pending, Dismissed, Queued, ArtistCap, Duplicate, Other, Unavailable int
}

func (c rediscoverSkipCounts) notes() []string {
	var notes []string
	if c.Owned > 0 {
		notes = append(notes, fmt.Sprintf("%d 首曲库已有", c.Owned))
	}
	if queued := c.Queued + c.Pending; queued > 0 {
		notes = append(notes, fmt.Sprintf("%d 首已有入库记录或正在处理", queued))
	}
	if c.Shown > 0 {
		notes = append(notes, fmt.Sprintf("%d 首最近看过", c.Shown))
	}
	if handled := c.Dismissed + c.Other; handled > 0 {
		notes = append(notes, fmt.Sprintf("%d 首你设了不再推荐", handled))
	}
	if uncertain := c.Unconfirmed + c.Unavailable; uncertain > 0 {
		notes = append(notes, fmt.Sprintf("%d 首版本无法确认", uncertain))
	}
	if limited := c.ArtistCap + c.Duplicate; limited > 0 {
		notes = append(notes, fmt.Sprintf("%d 首因为重复或同一位歌手先留着", limited))
	}
	return notes
}

// rediscoverCardIssues only mentions things the user can understand at a
// glance. Owned songs, recent previews and dismissed songs are not worth a wall
// of counters on every card.
func (c rediscoverSkipCounts) cardIssues() []string {
	var issues []string
	if queued := c.Queued + c.Pending; queued > 0 {
		issues = append(issues, fmt.Sprintf("%d 首已有入库记录或正在处理", queued))
	}
	if uncertain := c.Unconfirmed + c.Unavailable; uncertain > 0 {
		issues = append(issues, fmt.Sprintf("%d 首没找到确定的版本", uncertain))
	}
	if limited := c.ArtistCap + c.Duplicate; limited > 0 {
		issues = append(issues, "有几首因为重复或同一个歌手出现太多，先跳过了")
	}
	return issues
}

func (c rediscoverSkipCounts) emptyReasons() []string {
	var reasons []string
	if ingestion := c.Queued + c.Pending; ingestion > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 首已有入库记录或正在处理。", ingestion))
	}
	if uncertain := c.Unconfirmed + c.Unavailable; uncertain > 0 {
		reasons = append(reasons, fmt.Sprintf("有 %d 首没找到确定的版本，先不推了。", uncertain))
	}
	if limited := c.ArtistCap + c.Duplicate; limited > 0 {
		reasons = append(reasons, "有几首因为重复或同一个歌手出现太多，先跳过了。")
	}
	if c.Owned > 0 {
		reasons = append(reasons, "有些曲库里已经有了。")
	}
	if c.Shown > 0 {
		reasons = append(reasons, "最近推荐过的已跳过。")
	}
	if c.Dismissed > 0 {
		reasons = append(reasons, "已跳过你标记为不再推荐的歌曲。")
	}
	return reasons
}

func rediscoverShortfallText(skippedOwned, unconfirmed, found, requested int) string {
	return rediscoverShortfallTextWithCounts(rediscoverSkipCounts{Owned: skippedOwned, Unconfirmed: unconfirmed}, found, requested)
}

func rediscoverShortfallTextWithCounts(counts rediscoverSkipCounts, found, requested int) string {
	issues := counts.cardIssues()
	if len(issues) == 0 {
		return ""
	}
	return "这首怎么样？另外" + strings.Join(issues, "，") + "。"
}

func rediscoverShortfallLine(card discovery.Card) string {
	return rediscoverShortfallTextWithCounts(rediscoverSkipCounts{
		Owned: card.SkippedOwned, Unconfirmed: card.Unconfirmed, Shown: card.SkippedShown,
		Pending: card.SkippedPending, Dismissed: card.SkippedDismissed, Queued: card.SkippedQueued,
		ArtistCap: card.SkippedArtistCap, Duplicate: card.SkippedDuplicate,
		Other: card.SkippedOther, Unavailable: card.Unavailable,
	}, len(card.Tracks), card.Requested)
}

func rediscoverEmptyCopy(platform string, batch discovery.RediscoverBatch) string {
	name := aichat.PlatformLabel(platform)
	counts := rediscoverSkipCounts{
		Owned: batch.SkippedOwned, Unconfirmed: batch.Unconfirmed, Shown: batch.SkippedShown,
		Pending: batch.SkippedPending, Dismissed: batch.SkippedDismissed, Queued: batch.SkippedQueued,
		ArtistCap: batch.SkippedArtistCap, Duplicate: batch.SkippedDuplicate,
		Other: batch.SkippedOther, Unavailable: batch.Unavailable,
	}
	notice := rediscoverLibrarySnapshotNotice(batch.LibraryStale, batch.LibrarySnapshotUnix())
	var text string
	if reasons := counts.emptyReasons(); len(reasons) > 0 {
		text = name + "这边暂时没合适的。" + strings.Join(reasons, "") + "换个平台，或者晚点再来看看。"
	} else {
		text = name + "这边暂时没找到合适的。换个平台，或者晚点再来看看。"
	}
	if notice != "" {
		return notice + "\n" + text
	}
	return text
}

func rediscoverLibrarySnapshotNotice(stale bool, snapshotUnix int64) string {
	if !stale || snapshotUnix <= 0 {
		return ""
	}
	age := time.Since(time.Unix(snapshotUnix, 0))
	minutes := int(age / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("曲库连接波动，本次使用了约 %d 分钟前的快照核对。", minutes)
}

func discoveryListenTitle(title, rawURL string) string {
	shown := utils.EscapeHTML(utils.TruncateString(title, 42))
	rawURL = discoveryListenURL(strings.TrimSpace(rawURL))
	if rawURL == "" {
		return shown
	}
	href := strings.ReplaceAll(utils.EscapeHTML(rawURL), `"`, "&quot;")
	return `<a href="` + href + `">` + shown + `</a>`
}

func (app *BotApp) FavoritesCommand(c tb.Context) error {
	if err := app.discoveryAvailable(c); err != nil {
		return c.Send(err.Error())
	}
	args := c.Args()
	if len(args) == 2 && args[0] == "bind" {
		return app.previewFavoriteBinding(c, args[1])
	}
	return app.showFavorites(c)
}

func (app *BotApp) showFavorites(c tb.Context) error {
	return app.presentFavorites(c, "")
}

func (app *BotApp) presentFavorites(c tb.Context, notice string) error {
	text, markup, err := app.renderFavorites(context.Background(), c.Sender().ID)
	if err != nil {
		return answerOnCard(c, utils.EscapeHTML(err.Error()), nil, true)
	}
	if notice != "" {
		text = utils.EscapeHTML(notice) + "\n\n" + text
	}
	return answerOnCard(c, text, markup, true)
}

func answerOnCard(c tb.Context, text string, markup *tb.ReplyMarkup, html bool) error {
	if c.Callback() != nil && c.Message() != nil {
		return editDiscoveryMessage(c, text, markup, html)
	}
	opts := []any{}
	if html {
		opts = append(opts, tb.ModeHTML)
	}
	if markup != nil {
		opts = append(opts, markup)
	}
	return c.Send(text, opts...)
}

func editDiscoveryMessage(c tb.Context, text string, markup *tb.ReplyMarkup, html bool) error {
	opts := []any{}
	if html {
		opts = append(opts, tb.ModeHTML)
	} else {
		opts = append(opts, tb.NoPreview)
	}
	if markup != nil {
		opts = append(opts, markup)
	} else {
		opts = append(opts, &tb.ReplyMarkup{})
	}
	err := c.Edit(text, opts...)
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil
	}
	return err
}

func discoveryCardPreviewURL(card discovery.Card, page int, webAppURL string) string {
	if page < 0 || page >= len(card.Tracks) {
		page = 0
	}
	if len(card.Tracks) == 0 {
		return ""
	}
	return discoveryTrackPreviewURL(card.Tracks[page], webAppURL, true)
}

func discoveryTrackPreviewURL(track discovery.Track, webAppURL string, compact bool) string {
	if watchURL := youtubePreviewURL(track); watchURL != "" {
		return watchURL
	}
	var idKey, cover string
	switch track.Platform {
	case "qq":
		if !qqmusic.ValidSongMID(track.ID) {
			return ""
		}
		idKey = "mid"
		if id := qqmusic.AlbumCoverID(track.CoverURL); id != "" {
			cover = qqmusic.AlbumCoverURL(id, "")
		}
	case "netease":
		if !netease.ValidSongID(track.ID) {
			return ""
		}
		idKey, cover = "id", netease.CoverURL(track.CoverURL)
	default:
		return ""
	}
	base, err := playlistWebAppBaseURL(webAppURL)
	if err != nil {
		return ""
	}
	base.Path = "/api/discovery/music-preview"
	query := base.Query()
	query.Set("platform", track.Platform)
	query.Set(idKey, track.ID)
	if track.Platform == "netease" && netease.PreviewPictureID(cover) != "" {
		query.Set("v", "2")
	}
	if cover != "" {
		query.Set("cover", cover)
	}
	query.Set("title", discoveryPreviewQueryText(track.Title, 180))
	query.Set("artist", discoveryPreviewQueryText(track.Artist, 240))
	query.Set("album", discoveryPreviewQueryText(track.Album, 240))
	if track.Duration > 0 && track.Duration <= 24*60*60 {
		query.Set("duration", strconv.Itoa(track.Duration))
	}
	if compact {
		query.Set("compact", "1")
	}
	if query.Get("title") == "" || query.Get("artist") == "" {
		return ""
	}
	base.RawQuery = query.Encode()
	previewURL := base.String()
	if len(previewURL) > 4096 {
		return ""
	}
	return previewURL
}

func youtubePreviewURL(track discovery.Track) string {
	if track.Platform != "youtube" {
		return ""
	}
	id := strings.TrimSpace(track.ID)
	if len(id) != 11 {
		return ""
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return ""
		}
	}
	return "https://music.youtube.com/watch?v=" + id
}

func discoveryPreviewQueryText(value string, maxRunes int) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	runes := []rune(value)
	if len(runes) > maxRunes {
		value = string(runes[:maxRunes])
	}
	return value
}

func (app *BotApp) discoveryCardPreviewURL(card discovery.Card, page int) string {
	if app == nil || app.cfg == nil || app.cfg.PlaylistOrganizer == nil {
		return ""
	}
	return discoveryCardPreviewURL(card, page, app.cfg.PlaylistOrganizer.WebAppURL)
}

func (app *BotApp) editDiscoveryCard(c tb.Context, card discovery.Card, page int, text string, markup *tb.ReplyMarkup, html bool) error {
	bot := contextBot(c)
	if c.Message() == nil || bot == nil {
		return editDiscoveryMessage(c, text, markup, html)
	}
	return editDiscoveryText(bot, c.Message(), text, markup, html, app.discoveryCardPreviewURL(card, page))
}

func contextBot(c tb.Context) (bot tb.API) {
	defer func() { _ = recover() }()
	if c == nil {
		return nil
	}
	return c.Bot()
}

func freshHoldMarkup(jobID string) *tb.ReplyMarkup {
	if jobID == "" {
		return nil
	}
	markup := &tb.ReplyMarkup{}
	markup.Inline(markup.Row(markup.Data("先别下载", discoveryCallbackUnique, "holdoff", jobID)))
	return markup
}

func discoveryLinkPreview(previewURL string) map[string]any {
	if previewURL == "" {
		return map[string]any{"is_disabled": true}
	}
	options := map[string]any{"url": previewURL}
	if u, err := url.Parse(previewURL); err == nil && u.Path == "/api/discovery/music-preview" {
		query := u.Query()
		if query.Get("platform") == "netease" && netease.PreviewPictureID(query.Get("cover")) != "" {
			options["prefer_large_media"] = true
		}
	}
	return options
}

func editDiscoveryText(bot tb.API, message tb.Editable, text string, markup *tb.ReplyMarkup, html bool, previewURL string) error {
	if bot == nil || message == nil {
		return fmt.Errorf("无法更新歌曲卡片")
	}
	messageID, chatID := message.MessageSig()
	params := map[string]any{
		"chat_id":              chatID,
		"message_id":           messageID,
		"text":                 text,
		"link_preview_options": discoveryLinkPreview(previewURL),
	}
	if html {
		params["parse_mode"] = string(tb.ModeHTML)
	}
	encoded, err := telegramReplyMarkup(markup)
	if err != nil {
		return err
	}
	params["reply_markup"] = encoded
	_, err = bot.Raw("editMessageText", params)
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil
	}
	return err
}

func sendDiscoveryText(bot tb.API, chatID int64, text string, markup *tb.ReplyMarkup, html bool, previewURL string) (*tb.Message, error) {
	if bot == nil || chatID == 0 {
		return nil, fmt.Errorf("无法发送歌曲卡片")
	}
	params := map[string]any{
		"chat_id":              chatID,
		"text":                 text,
		"disable_notification": true,
		"link_preview_options": discoveryLinkPreview(previewURL),
	}
	if html {
		params["parse_mode"] = string(tb.ModeHTML)
	}
	encoded, err := telegramReplyMarkup(markup)
	if err != nil {
		return nil, err
	}
	params["reply_markup"] = encoded
	raw, err := bot.Raw("sendMessage", params)
	if err != nil {
		return nil, err
	}
	var response struct {
		Result tb.Message `json:"result"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Result.ID <= 0 {
		return nil, errors.New("Telegram 未返回歌曲卡片消息编号")
	}
	if response.Result.Chat == nil {
		response.Result.Chat = &tb.Chat{ID: chatID, Type: tb.ChatPrivate}
	}
	return &response.Result, nil
}

func (app *BotApp) renderFavorites(ctx context.Context, user int64) (string, *tb.ReplyMarkup, error) {
	return app.renderFavoriteCard(ctx, user, false)
}

func (app *BotApp) showFavoriteSettings(c tb.Context, notice string) error {
	text, markup, err := app.renderFavoriteCard(context.Background(), c.Sender().ID, true)
	if err != nil {
		return answerOnCard(c, utils.EscapeHTML(err.Error()), discoveryFavoritesShortcut(), true)
	}
	if notice != "" {
		text = utils.EscapeHTML(notice) + "\n\n" + text
	}
	return answerOnCard(c, text, markup, true)
}

func (app *BotApp) showFavoritePlatformSettings(c tb.Context, platform, notice string) error {
	bindings, err := app.discovery.Store.Bindings(context.Background(), c.Sender().ID)
	if err != nil {
		return app.presentFavorites(c, "读取平台设置失败。")
	}
	var binding discovery.Binding
	bound := false
	for _, candidate := range bindings {
		if candidate.Platform == platform {
			binding, bound = candidate, true
			break
		}
	}
	name := aichat.PlatformLabel(platform)
	var text strings.Builder
	fmt.Fprintf(&text, "⚙️ <b>%s 设置</b>\n──────────────────\n", utils.EscapeHTML(name))
	if !bound {
		text.WriteString("尚未绑定此平台。")
	} else {
		fmt.Fprintf(&text, "%s · %s", utils.EscapeHTML(name), utils.EscapeHTML(favoriteCardState(app.discovery.Enabled, binding.PausedByUser)))
		if account := maskedDiscoveryAccount(binding.Account); account != "" {
			fmt.Fprintf(&text, "\n账号 %s", utils.EscapeHTML(account))
		}
		if binding.LastSync > 0 {
			fmt.Fprintf(&text, "\n同步 %s", time.Unix(binding.LastSync, 0).Local().Format("01-02 15:04"))
		}
		if reason := favoritePlatformError(platform, binding.Error); reason != "" {
			summary, next := favoriteErrorParts(reason)
			fmt.Fprintf(&text, "\n⚠️ %s", utils.EscapeHTML(summary))
			if next != "" {
				fmt.Fprintf(&text, "\n%s", utils.EscapeHTML(next))
			}
		}
	}
	if notice != "" {
		text.WriteString("\n\n" + utils.EscapeHTML(notice))
	}
	markup := &tb.ReplyMarkup{}
	var actions tb.Row
	if !bound {
		actions = append(actions, markup.Data("绑定账号", discoveryCallbackUnique, "probe", platform))
	} else {
		if app.discovery.Enabled && !binding.PausedByUser {
			actions = append(actions, markup.Data("立即同步", discoveryCallbackUnique, "sync", platform))
		}
		pauseAction, pauseLabel := "pause", "暂停同步"
		if binding.PausedByUser {
			pauseAction, pauseLabel = "resume", "恢复同步"
		}
		actions = append(actions, markup.Data(pauseLabel, discoveryCallbackUnique, pauseAction, platform, "platform_settings", platform))
		actions = append(actions, markup.Data("重新绑定", discoveryCallbackUnique, "probe", platform))
	}
	appendDiscoveryActionRows(markup, actions)
	appendDiscoveryRows(markup, markup.Row(markup.Data("返回平台设置", discoveryCallbackUnique, "platform_settings", "menu")))
	return answerOnCard(c, text.String(), markup, true)
}

func (app *BotApp) renderFavoriteCard(ctx context.Context, user int64, platformSettings bool) (string, *tb.ReplyMarkup, error) {
	bindings, err := app.discovery.Store.Bindings(ctx, user)
	if err != nil {
		return "", nil, errors.New("读取收藏状态失败")
	}
	counts, err := app.discovery.Store.JobCounts(ctx, user)
	if err != nil {
		return "", nil, errors.New("读取入库队列失败")
	}
	var text strings.Builder
	if platformSettings {
		text.WriteString("⚙️ <b>平台设置</b>\n")
	} else {
		text.WriteString("🎵 <b>收藏同步</b>\n")
	}
	text.WriteString("──────────────────\n")
	if !app.discovery.Enabled {
		text.WriteString("<i>自动同步未启用</i>\n")
	}
	byPlatform := map[string]discovery.Binding{}
	for _, binding := range bindings {
		byPlatform[binding.Platform] = binding
	}
	markup := &tb.ReplyMarkup{}
	var sections []string
	syncable := false
	for _, platform := range []string{"netease", "qq", "youtube"} {
		binding, ok := byPlatform[platform]
		name := aichat.PlatformLabel(platform)
		if !ok {
			sections = append(sections, fmt.Sprintf("<b>%s</b> · 未绑定", utils.EscapeHTML(name)))
			if platformSettings {
				appendDiscoveryRows(markup, markup.Row(markup.Data(name+" · 未绑定", discoveryCallbackUnique, "platform_settings", platform)))
			}
			continue
		}
		var block strings.Builder
		fmt.Fprintf(&block, "<b>%s</b> · %s", utils.EscapeHTML(name), utils.EscapeHTML(favoriteCardState(app.discovery.Enabled, binding.PausedByUser)))
		var details []string
		if account := maskedDiscoveryAccount(binding.Account); account != "" {
			details = append(details, "账号 "+utils.EscapeHTML(account))
		}
		if binding.LastSync > 0 {
			details = append(details, "同步 "+time.Unix(binding.LastSync, 0).Local().Format("01-02 15:04"))
		}
		if len(details) > 0 {
			fmt.Fprintf(&block, "\n<i>%s</i>", strings.Join(details, " · "))
		}
		if reason := favoritePlatformError(platform, binding.Error); reason != "" {
			summary, next := favoriteErrorParts(reason)
			fmt.Fprintf(&block, "\n⚠️ %s", utils.EscapeHTML(summary))
			if next != "" {
				fmt.Fprintf(&block, "\n    %s", utils.EscapeHTML(next))
			}
		}
		sections = append(sections, block.String())
		canSync := app.discovery.Enabled && !binding.PausedByUser
		syncable = syncable || canSync
		if !platformSettings {
			continue
		}
		appendDiscoveryRows(markup, markup.Row(markup.Data(name, discoveryCallbackUnique, "platform_settings", platform)))
	}
	if len(sections) > 0 {
		text.WriteString(strings.Join(sections, "\n\n"))
	}
	if platformSettings {
		appendDiscoveryRows(markup, markup.Row(markup.Data("返回收藏同步", discoveryCallbackUnique, "favorites", "menu")))
		return text.String(), markup, nil
	}
	text.WriteString("\n\n<b>入库</b>\n")
	var queue []string
	for _, state := range []string{discovery.Queued, discovery.Running, discovery.PendingUpload, discovery.NeedsConfirmation, discovery.Failed} {
		if counts[state] > 0 {
			queue = append(queue, fmt.Sprintf("%d %s", counts[state], discoveryStateShortLabel(state)))
		}
	}
	if len(queue) > 0 {
		text.WriteString(utils.EscapeHTML(strings.Join(queue, " · ")))
	} else {
		text.WriteString("暂无任务")
	}
	text.WriteByte('\n')
	var actions tb.Row
	if syncable {
		actions = append(actions, markup.Data("同步全部", discoveryCallbackUnique, "sync", "menu"))
	}
	actions = append(actions, markup.Data("刷新状态", discoveryCallbackUnique, "favorites", "menu"))
	appendDiscoveryRows(markup, actions)
	var attention tb.Row
	if counts[discovery.NeedsConfirmation] > 0 {
		attention = append(attention, markup.Data(fmt.Sprintf("处理待确认 · %d", counts[discovery.NeedsConfirmation]), discoveryCallbackUnique, "pending", "0"))
	}
	if counts[discovery.Failed] > 0 {
		attention = append(attention, markup.Data(fmt.Sprintf("查看异常 · %d", counts[discovery.Failed]), discoveryCallbackUnique, "failed", "0"))
	}
	if len(attention) > 0 {
		appendDiscoveryRows(markup, attention)
	}
	appendDiscoveryRows(markup, markup.Row(markup.Data("平台设置", discoveryCallbackUnique, "platform_settings", "menu"), markup.Data("入库队列", discoveryCallbackUnique, "favorites_queue", "menu")))
	return text.String(), markup, nil
}

func favoritesMoreMenu() (string, *tb.ReplyMarkup) {
	markup := &tb.ReplyMarkup{}
	appendDiscoveryRows(markup,
		markup.Row(markup.Data("平台设置", discoveryCallbackUnique, "platform_settings", "menu")),
		markup.Row(markup.Data("队列处理", discoveryCallbackUnique, "favorites_queue", "menu")),
		markup.Row(markup.Data("返回收藏同步", discoveryCallbackUnique, "favorites", "menu")),
	)
	return "🎵 <b>收藏同步 · 更多</b>\n\n平台设置与入库队列", markup
}

func favoritesQueueMenu(counts map[string]int) (string, *tb.ReplyMarkup) {
	markup := &tb.ReplyMarkup{}
	var rows []tb.Row
	if counts[discovery.NeedsConfirmation] > 0 {
		rows = append(rows, markup.Row(markup.Data(fmt.Sprintf("处理待确认 · %d", counts[discovery.NeedsConfirmation]), discoveryCallbackUnique, "pending", "0")))
	}
	if counts[discovery.Failed] > 0 {
		rows = append(rows, markup.Row(markup.Data(fmt.Sprintf("异常处理 · %d", counts[discovery.Failed]), discoveryCallbackUnique, "favorites_failures", "menu")))
	}
	if counts[discovery.PendingUpload] > 0 {
		rows = append(rows, markup.Row(markup.Data(fmt.Sprintf("查看待上传 · %d", counts[discovery.PendingUpload]), discoveryCallbackUnique, "pending_upload", "0")))
	}
	rows = append(rows, markup.Row(markup.Data("返回收藏同步", discoveryCallbackUnique, "favorites", "menu")))
	appendDiscoveryRows(markup, rows...)
	return "🎵 <b>收藏同步 · 队列处理</b>", markup
}

func favoritesFailureMenu() (string, *tb.ReplyMarkup) {
	markup := &tb.ReplyMarkup{}
	appendDiscoveryRows(markup,
		markup.Row(markup.Data("查看异常", discoveryCallbackUnique, "failed", "0")),
		markup.Row(markup.Data("重试全部异常", discoveryCallbackUnique, "retry", "menu")),
		markup.Row(markup.Data("返回队列处理", discoveryCallbackUnique, "favorites_queue", "menu")),
	)
	return "⚠️ <b>入库异常</b>\n\n可以逐首查看，或重试全部异常。", markup
}

func favoriteErrorParts(reason string) (string, string) {
	reason = strings.TrimSpace(reason)
	for _, sep := range []string{"，", ","} {
		if before, after, ok := strings.Cut(reason, sep); ok {
			return utils.TruncateString(strings.TrimSpace(before), 34), utils.TruncateString(strings.TrimSpace(after), 44)
		}
	}
	return utils.TruncateString(reason, 52), ""
}

func discoveryStateShortLabel(state string) string {
	switch state {
	case discovery.Queued:
		return "排队"
	case discovery.Running:
		return "下载中"
	case discovery.PendingUpload:
		return "待上传"
	case discovery.NeedsConfirmation:
		return "待确认"
	case discovery.Failed:
		return "异常"
	default:
		return discovery.StateLabel(state)
	}
}

func discoveryFavoritesShortcut() *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	markup.Inline(markup.Row(markup.Data("查看收藏同步", discoveryCallbackUnique, "favorites", "menu")))
	return markup
}

func favoritesSyncNotice(fresh []discovery.FreshFavorite) string {
	if len(fresh) == 0 {
		return "没有新收藏，曲库先不动。"
	}
	platforms := map[string]struct{}{}
	for _, item := range fresh {
		platforms[aichat.PlatformLabel(item.Platform)] = struct{}{}
	}
	names := make([]string, 0, len(platforms))
	for name := range platforms {
		names = append(names, name)
	}
	sort.Strings(names)
	return fmt.Sprintf("✅ 发现 %d 首新收藏（%s），已排队入库。", len(fresh), strings.Join(names, "、"))
}

func favoritesSyncResultNotice(results []discovery.FavoriteSyncResult, syncErr error) string {
	if len(results) == 0 {
		if syncErr != nil {
			return "这次没同步成：" + favoriteErrorText(discoveryPublicError(syncErr))
		}
		return "还没绑定收藏账号。"
	}
	order := map[string]int{"netease": 0, "qq": 1, "youtube": 2}
	results = append([]discovery.FavoriteSyncResult(nil), results...)
	sort.SliceStable(results, func(i, j int) bool {
		left, leftOK := order[results[i].Platform]
		right, rightOK := order[results[j].Platform]
		if leftOK && rightOK {
			return left < right
		}
		if leftOK != rightOK {
			return leftOK
		}
		return results[i].Platform < results[j].Platform
	})
	lines := make([]string, 0, len(results))
	failed := 0
	for _, result := range results {
		name := aichat.PlatformLabel(result.Platform)
		switch result.Status {
		case "synced":
			if result.Added > 0 {
				lines = append(lines, fmt.Sprintf("%s：成功，新增 %d 首", name, result.Added))
			} else {
				lines = append(lines, name+"：成功，没有新收藏")
			}
		case "paused":
			lines = append(lines, name+"：已暂停，未读取")
		case "failed":
			failed++
			reason := favoriteErrorText(result.Error)
			if reason == "" {
				reason = "读取失败"
			}
			lines = append(lines, fmt.Sprintf("%s：读取失败，基线未改（%s）", name, utils.TruncateString(reason, 60)))
		}
	}
	head := "✅ 同步完成"
	if failed > 0 {
		head = "⚠️ 部分平台同步完成"
	}
	return head + "\n" + strings.Join(lines, "\n")
}

func favoriteCardState(enabled, paused bool) string {
	switch {
	case paused:
		return "已暂停"
	case !enabled:
		return "已绑定"
	default:
		return "已开启"
	}
}

func favoriteErrorText(message string) string {
	message = strings.Join(strings.Fields(strings.TrimSpace(message)), " ")
	for _, platform := range []string{"netease", "qq", "youtube"} {
		label := aichat.PlatformLabel(platform)
		message = strings.ReplaceAll(message, platform+"：", label+"：")
		message = strings.ReplaceAll(message, platform+":", label+"：")
	}
	return message
}

func favoritePlatformError(platform, message string) string {
	message = favoriteErrorText(message)
	prefix := aichat.PlatformLabel(platform) + "："
	if strings.HasPrefix(message, prefix) {
		message = strings.TrimSpace(strings.TrimPrefix(message, prefix))
	}
	return message
}

func maskedDiscoveryAccount(s string) string {
	runes := []rune(s)
	if len(runes) <= 6 {
		return s
	}
	return string(runes[:3]) + "…" + string(runes[len(runes)-3:])
}

func discoveryPublicError(err error) string {
	if err == nil {
		return "操作失败"
	}
	return utils.TruncateString(strings.Join(strings.Fields(err.Error()), " "), 120)
}

func favoriteBindPreview(platform, account string, count int, enabled bool) string {
	text := fmt.Sprintf("%s 收藏预览\n账号：%s\n读取到 %d 首收藏。\n\n确认后会建立同步基线。这批已有收藏不会下载。\n", aichat.PlatformLabel(platform), maskedDiscoveryAccount(account), count)
	if enabled {
		return text + "之后新增的收藏会进入入库队列。"
	}
	return text + "自动同步未启用，新增收藏也不会自动入库。"
}

func favoriteBindMarkup(platform, token string) *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	back := markup.Data("返回", discoveryCallbackUnique, "favorites", "menu")
	if token == "" {
		markup.Inline(
			markup.Row(markup.Data("重新读取", discoveryCallbackUnique, "probe", platform)),
			markup.Row(back),
		)
		return markup
	}
	markup.Inline(
		markup.Row(markup.Data("确认账号并建立基线", discoveryCallbackUnique, "bind", token)),
		markup.Row(back),
	)
	return markup
}

func logFavoriteSyncResults(scope string, results []discovery.FavoriteSyncResult, err error, elapsed time.Duration) {
	elapsed = elapsed.Round(time.Millisecond)
	synced, paused, failed, added := 0, 0, 0, 0
	for _, result := range results {
		switch result.Status {
		case "synced":
			synced++
			added += result.Added
		case "paused":
			paused++
		case "failed":
			failed++
		}
	}
	if err != nil || failed > 0 {
		utils.WarnWithFormat("[Discovery] 收藏同步部分失败 范围=%s 成功平台=%d 暂停平台=%d 失败平台=%d 新歌=%d 耗时=%s: %s",
			scope, synced, paused, failed, added, elapsed, discoveryPublicError(err))
		return
	}
	utils.InfoWithFormat("[Discovery] 收藏同步结束 范围=%s 成功平台=%d 暂停平台=%d 新歌=%d 耗时=%s",
		scope, synced, paused, added, elapsed)
}

func logFavoriteRead(platform string, count int, elapsed time.Duration, err error) {
	elapsed = elapsed.Round(time.Millisecond)
	label := aichat.PlatformLabel(platform)
	if err != nil {
		utils.WarnWithFormat("[Discovery] 读取%s收藏失败，耗时 %s: %v", label, elapsed, err)
		return
	}
	utils.InfoWithFormat("[Discovery] 已读取%s收藏 %d 首，耗时 %s", label, count, elapsed)
}

func logFavoriteBind(platform string, count int, err error) {
	label := aichat.PlatformLabel(platform)
	if err != nil {
		utils.WarnWithFormat("[Discovery] 绑定%s收藏失败: %v", label, err)
		return
	}
	utils.InfoWithFormat("[Discovery] 已绑定%s收藏 %d 首，这批已有歌曲不下载", label, count)
}

func logFavoritePause(platform string, paused bool, err error) {
	label := aichat.PlatformLabel(platform)
	action := "恢复"
	if paused {
		action = "暂停"
	}
	if err != nil {
		utils.WarnWithFormat("[Discovery] %s%s收藏同步失败: %v", action, label, err)
		return
	}
	utils.InfoWithFormat("[Discovery] 已%s%s收藏同步", action, label)
}

func logFavoriteRetry(failed int, err error) {
	if err != nil {
		utils.WarnWithFormat("[Discovery] 失败任务重新排队失败: %v", err)
		return
	}
	utils.InfoWithFormat("[Discovery] %d 首失败任务已重新排队", failed)
}

func logFavoriteResolve(accept bool, err error) {
	action := "不再处理"
	if accept {
		action = "确认入库"
	}
	if err != nil {
		utils.WarnWithFormat("[Discovery] 待确认歌曲%s失败: %v", action, err)
		return
	}
	utils.InfoWithFormat("[Discovery] 待确认歌曲已%s", action)
}

func (app *BotApp) previewFavoriteBinding(c tb.Context, platform string) error {
	if platform != "netease" && platform != "qq" && platform != "youtube" {
		return answerOnCard(c, "不支持这个平台。可选：网易云、QQ 音乐或 YouTube。", nil, false)
	}
	if c.Sender() == nil || c.Chat() == nil {
		return answerOnCard(c, "无法读取当前会话，请重新发送 /favorites。", nil, false)
	}
	if !app.favoritesCommandMu.TryLock() {
		return app.presentFavorites(c, "⏳ 另一项操作正在处理，请稍后再试。")
	}
	if err := editDiscoveryMessage(c, "⌛ 正在读取完整收藏列表…\n这一步只预览，不会下载。", nil, false); err != nil && (c.Callback() == nil || c.Message() == nil) {
		msg, sendErr := c.Bot().Send(c.Chat(), "⌛ 正在读取完整收藏列表…\n这一步只预览，不会下载。")
		if sendErr != nil {
			app.favoritesCommandMu.Unlock()
			return sendErr
		}
		user, chat := c.Sender().ID, c.Chat().ID
		enabled := app.discovery.Enabled
		bot := c.Bot()
		app.goDiscovery(func() {
			defer app.favoritesCommandMu.Unlock()
			app.finishFavoritePreview(bot, msg, user, chat, platform, enabled)
		})
		return nil
	} else if err != nil {
		app.favoritesCommandMu.Unlock()
		return err
	}
	user, chat := c.Sender().ID, c.Chat().ID
	enabled := app.discovery.Enabled
	app.goDiscovery(func() {
		defer app.favoritesCommandMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		started := time.Now()
		snap, fetchErr := app.discovery.Provider.Fetch(ctx, platform)
		if fetchErr != nil {
			logFavoriteRead(platform, 0, time.Since(started), fetchErr)
			_ = editDiscoveryMessage(c, "❌ 读取收藏失败："+discoveryPublicError(fetchErr)+"\n可以检查账号登录状态后重试。", favoriteBindMarkup(platform, ""), false)
			return
		}
		card, saveErr := app.discovery.Store.SaveCard(ctx, discovery.Card{User: user, Chat: chat, Kind: "binding", Snapshot: &snap})
		if saveErr != nil {
			utils.WarnWithFormat("[Discovery] 保存%s收藏预览失败: %v", aichat.PlatformLabel(platform), saveErr)
			_ = editDiscoveryMessage(c, "❌ 无法保存绑定预览，可以重试。", favoriteBindMarkup(platform, ""), false)
			return
		}
		logFavoriteRead(platform, len(snap.Tracks), time.Since(started), nil)
		_ = editDiscoveryMessage(c, favoriteBindPreview(platform, snap.Account, len(snap.Tracks), enabled), favoriteBindMarkup(platform, card.Token), false)
	})
	return nil
}

func (app *BotApp) finishFavoritePreview(bot tb.API, message *tb.Message, user, chat int64, platform string, enabled bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	fail := func(text string, markup *tb.ReplyMarkup) {
		if bot == nil || message == nil {
			return
		}
		_, _ = bot.Edit(message, text, markup)
	}
	started := time.Now()
	snap, err := app.discovery.Provider.Fetch(ctx, platform)
	if err != nil {
		logFavoriteRead(platform, 0, time.Since(started), err)
		fail("❌ 读取收藏失败："+discoveryPublicError(err)+"\n可以检查账号登录状态后重试。", favoriteBindMarkup(platform, ""))
		return
	}
	card, err := app.discovery.Store.SaveCard(ctx, discovery.Card{User: user, Chat: chat, Kind: "binding", Snapshot: &snap})
	if err != nil {
		utils.WarnWithFormat("[Discovery] 保存%s收藏预览失败: %v", aichat.PlatformLabel(platform), err)
		fail("❌ 无法保存绑定预览，可以重试。", favoriteBindMarkup(platform, ""))
		return
	}
	logFavoriteRead(platform, len(snap.Tracks), time.Since(started), nil)
	fail(favoriteBindPreview(platform, snap.Account, len(snap.Tracks), enabled), favoriteBindMarkup(platform, card.Token))
}

func (app *BotApp) HandleDiscoveryCallback(c tb.Context) error {
	if err := app.discoveryAvailable(c); err != nil {
		return c.Respond(&tb.CallbackResponse{Text: err.Error(), ShowAlert: true})
	}
	args := c.Args()
	if len(args) < 2 {
		return c.Respond(&tb.CallbackResponse{Text: "按钮无效，请重新发送 /favorites 或 /rediscover", ShowAlert: true})
	}
	action, key := args[0], args[1]
	callbackNotice := "正在处理…"
	switch action {
	case "probe":
		callbackNotice = "正在读取收藏账号…"
	case "pause":
		callbackNotice = "正在暂停自动同步…"
	case "resume":
		callbackNotice = "正在恢复自动同步…"
	case "sync":
		callbackNotice = "开始同步收藏…"
	case "history":
		callbackNotice = "打开遗珠查找…"
	case "favorites":
		callbackNotice = "返回收藏同步…"
	case "favorites_more":
		callbackNotice = "打开更多选项…"
	case "rediscover_menu_more":
		callbackNotice = "打开更多平台…"
	case "favorites_queue":
		callbackNotice = "打开入库队列…"
	case "favorites_failures":
		callbackNotice = "打开入库异常选项…"
	case "retry":
		callbackNotice = "正在重试入库异常…"
	case "switch_source":
		callbackNotice = "正在搜索其他平台…"
	case "dismiss_job":
		callbackNotice = "正在标为不再处理…"
	case "status":
		callbackNotice = "正在刷新队列状态…"
	case "pending_upload":
		callbackNotice = "正在打开待上传…"
	case "accept":
		callbackNotice = "正在确认歌曲…"
	case "reject":
		callbackNotice = "正在标为不再处理…"
	case "failed":
		callbackNotice = "正在打开失败记录…"
	}
	switch action {
	case "song":
		return app.handleManagedSongAction(c, key, args[2:])
	case "taste":
		return app.handleTasteCallback(c, key, args[2:])
	case "view":
		return app.viewIngestedSong(c, key)
	case "holdoff":
		return app.holdOffFavoriteDownload(c, key)
	case "failed_song":
		return app.openFailedDiscoverySong(c, key)
	case "card_yes", "card_no":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "按钮参数无效", ShowAlert: true})
		}
		index, err := strconv.Atoi(args[2])
		if err != nil || index < 0 {
			return c.Respond(&tb.CallbackResponse{Text: "曲目编号无效", ShowAlert: true})
		}
		return app.resolveRediscoverJob(c, key, index, action == "card_yes")
	case "source":
		if key == "menu" {
			text, markup := discoveryPlatformMenu()
			if err := c.Respond(); err != nil {
				return err
			}
			return c.Edit(text, markup)
		}
		if !validRediscoverPlatform(key) {
			return c.Respond(&tb.CallbackResponse{Text: "平台无效", ShowAlert: true})
		}
		return app.startRediscover(c, key, []string{"source", key, "1"}, false)
	case "find", "find_menu":
		return app.startRediscover(c, key, args, false)
	case "find_auto":
		if len(args) != 2 && len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "按钮参数无效", ShowAlert: true})
		}
		platform := rediscoverAutoPlatform()
		findArgs := []string{"find", platform, args[1]}
		if len(args) == 3 {
			findArgs = append(findArgs, args[2])
		}
		return app.startRediscover(c, platform, findArgs, true)
	case "rediscover_settings":
		return app.showRediscoverSettings(c, key)
	case "rediscover_actions":
		return app.showRediscoverActions(c, key)
	case "rediscover_platform_back":
		return app.showRediscoverSettings(c, key)
	case "rediscover_back":
		return app.showRediscoverCard(c, key)
	case "rediscover_platform":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "平台无效", ShowAlert: true})
		}
		if args[2] == "more" {
			return app.showRediscoverPlatformMore(c, key)
		}
		if !validRediscoverPlatform(args[2]) {
			return c.Respond(&tb.CallbackResponse{Text: "平台无效", ShowAlert: true})
		}
		return app.startRediscover(c, args[2], []string{"find", args[2], "1", key}, false)
	case "cancel":
		if key != "menu" && key != "card" {
			app.rediscoverMu.Lock()
			defer app.rediscoverMu.Unlock()
			card, err := app.discovery.Store.Card(context.Background(), key, c.Sender().ID, c.Chat().ID)
			if err != nil || card.Kind != "recommend" || c.Message() == nil || (card.MessageID != 0 && card.MessageID != c.Message().ID) {
				return c.Respond(&tb.CallbackResponse{Text: "原遗珠卡片已过期", ShowAlert: true})
			}
			if _, err := app.discovery.Store.TakeCard(context.Background(), key, card.User, card.Chat); err != nil {
				return c.Respond(&tb.CallbackResponse{Text: "暂时无法关闭，请重试", ShowAlert: true})
			}
		}
		if err := c.Respond(); err != nil {
			return err
		}
		return c.Edit("已取消。", &tb.ReplyMarkup{})
	case "pending":
		page, e := strconv.Atoi(key)
		if e != nil || page < 0 || page > 10000 {
			return c.Respond(&tb.CallbackResponse{Text: "页码无效", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "正在打开待确认歌曲…"}); err != nil {
			return err
		}
		return app.showDiscoveryPending(c, page)
	case "failed":
		page, e := strconv.Atoi(key)
		if e != nil || page < 0 || page > 10000 {
			return c.Respond(&tb.CallbackResponse{Text: "页码无效", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "正在打开失败记录…"}); err != nil {
			return err
		}
		return app.showDiscoveryFailed(c, page)
	case "pending_upload":
		page, e := strconv.Atoi(key)
		if e != nil || page < 0 || page > 10000 {
			return c.Respond(&tb.CallbackResponse{Text: "页码无效", ShowAlert: true})
		}
		if err := c.Respond(&tb.CallbackResponse{Text: "正在打开待上传…"}); err != nil {
			return err
		}
		return app.showDiscoveryPendingUpload(c, page)
	case "probe", "pause", "resume", "sync", "history", "favorites", "favorites_more", "favorites_queue", "favorites_failures", "platform_settings", "rediscover_menu_more", "retry", "switch_source", "dismiss_job", "status", "accept", "reject":
		if err := c.Respond(&tb.CallbackResponse{Text: callbackNotice}); err != nil {
			return err
		}
		ctx := context.Background()
		switch action {
		case "probe":
			return app.previewFavoriteBinding(c, key)
		case "platform_settings":
			if key == "menu" {
				return app.showFavoriteSettings(c, "")
			}
			if !validRediscoverPlatform(key) {
				return app.presentFavorites(c, "收藏平台无效。")
			}
			return app.showFavoritePlatformSettings(c, key, "")
		case "pause", "resume":
			if err := app.discovery.Store.Pause(ctx, c.Sender().ID, key, action == "pause"); err != nil {
				logFavoritePause(key, action == "pause", err)
				return app.presentFavorites(c, "❌ 更新暂停状态失败："+discoveryPublicError(err))
			}
			logFavoritePause(key, action == "pause", nil)
			name := aichat.PlatformLabel(key)
			notice := "✅ 已恢复" + name + "的自动同步。"
			if action == "pause" {
				notice = "✅ 已暂停" + name + "的自动同步。"
			}
			if len(args) >= 3 && args[2] == "platform_settings" {
				if len(args) == 4 && validRediscoverPlatform(args[3]) {
					return app.showFavoritePlatformSettings(c, args[3], notice)
				}
				return app.showFavoriteSettings(c, notice)
			}
			return app.presentFavorites(c, notice)
		case "sync":
			if key != "menu" && !validRediscoverPlatform(key) {
				return app.presentFavorites(c, "收藏平台无效。")
			}
			if !app.favoritesCommandMu.TryLock() {
				return app.presentFavorites(c, "⏳ 已有请求正在处理，请稍后查看状态。")
			}
			loading := "⌛ <b>正在同步全部平台…</b>"
			platformLabel := "全部绑定"
			if key != "menu" {
				platformLabel = aichat.PlatformLabel(key)
				loading = "⌛ <b>正在同步 " + platformLabel + " 收藏…</b>"
			}
			if err := editDiscoveryMessage(c, loading, nil, true); err != nil {
				app.favoritesCommandMu.Unlock()
				return err
			}
			utils.InfoWithFormat("[Discovery] 收藏同步开始 %s", platformLabel)
			user := c.Sender().ID
			app.goDiscovery(func() {
				defer app.favoritesCommandMu.Unlock()
				started := time.Now()
				syncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				var fresh []discovery.FreshFavorite
				var results []discovery.FavoriteSyncResult
				var syncErr error
				if key == "menu" {
					fresh, results, syncErr = app.discovery.SyncWithResults(syncCtx, user)
				} else {
					fresh, results, syncErr = app.discovery.SyncPlatformWithResults(syncCtx, user, key)
				}
				logFavoriteSyncResults(platformLabel, results, syncErr, time.Since(started))
				notice := favoritesSyncResultNotice(results, syncErr)
				app.saveManualFavoriteBatch(c, fresh)
				text, markup, renderErr := app.renderFavorites(context.Background(), user)
				if renderErr != nil {
					markup = discoveryFavoritesShortcut()
					_ = editDiscoveryMessage(c, utils.EscapeHTML(notice)+"\n\n无法刷新收藏卡片。", markup, true)
					return
				}
				if notice != "" {
					text = utils.EscapeHTML(notice) + "\n\n" + text
				}
				_ = editDiscoveryMessage(c, text, markup, true)
			})
			return nil
		case "history":
			text, markup := discoveryPlatformMenu()
			return answerOnCard(c, text, markup, false)
		case "favorites":
			return app.presentFavorites(c, "")
		case "favorites_more":
			text, markup := favoritesMoreMenu()
			app.addFavoriteBatchShortcut(c, markup)
			return answerOnCard(c, text, markup, true)
		case "favorites_queue":
			counts, countErr := app.discovery.Store.JobCounts(ctx, c.Sender().ID)
			if countErr != nil {
				return app.presentFavorites(c, "无法读取入库队列。")
			}
			text, markup := favoritesQueueMenu(counts)
			return answerOnCard(c, text, markup, true)
		case "favorites_failures":
			counts, countErr := app.discovery.Store.JobCounts(ctx, c.Sender().ID)
			if countErr != nil || counts[discovery.Failed] == 0 {
				return app.presentFavorites(c, "当前没有入库异常。")
			}
			text, markup := favoritesFailureMenu()
			return answerOnCard(c, text, markup, true)
		case "rediscover_menu_more":
			text, markup := rediscoverMenuMore()
			return answerOnCard(c, text, markup, false)
		case "retry":
			if key != "menu" {
				retried, retryErr := app.discovery.Store.RetryJob(ctx, key, c.Sender().ID)
				if retryErr != nil {
					return answerOnCard(c, "没能重新排队："+utils.EscapeHTML(discoveryPublicError(retryErr)), nil, true)
				}
				if !retried {
					return answerOnCard(c, "这条异常已经处理过了。", discoveryFailedRecoveryMarkup(), true)
				}
				return app.showDiscoveryFailed(c, 0)
			}
			jobCounts, jobErr := app.discovery.Store.JobCounts(ctx, c.Sender().ID)
			if jobErr != nil {
				return app.presentFavorites(c, "❌ 无法读取失败记录。")
			}
			failed := jobCounts[discovery.Failed]
			if failed == 0 {
				return app.presentFavorites(c, "✅ 没有需要重试的入库异常。")
			}
			if err := app.discovery.Store.Retry(ctx, c.Sender().ID); err != nil {
				logFavoriteRetry(failed, err)
				return app.presentFavorites(c, "❌ 入库异常未能重新排队："+discoveryPublicError(err))
			}
			logFavoriteRetry(failed, nil)
			return app.presentFavorites(c, fmt.Sprintf("✅ %d 首入库异常已重新排队。", failed))
		case "switch_source":
			return app.switchFailedJobSource(c, key)
		case "dismiss_job":
			next := 0
			if len(args) >= 3 {
				next, _ = strconv.Atoi(args[2])
			}
			dismissed, dismissErr := app.discovery.Store.DismissFailedJob(ctx, key, c.Sender().ID)
			if dismissErr != nil {
				return answerOnCard(c, "没能标为不再处理："+utils.EscapeHTML(discoveryPublicError(dismissErr)), nil, true)
			}
			if !dismissed {
				return answerOnCard(c, "这条异常已经处理过了。", discoveryFailedRecoveryMarkup(), true)
			}
			return app.showDiscoveryFailed(c, next)
		case "status":
			if err := app.discovery.Reconcile(ctx, c.Sender().ID); err != nil {
				utils.WarnWithFormat("[Discovery] 刷新入库队列失败 user=%d: %v", c.Sender().ID, err)
				return app.presentFavorites(c, "⚠️ 刷新队列状态失败："+discoveryPublicError(err))
			}
			return app.presentFavorites(c, "✅ 已刷新队列状态。")
		case "accept", "reject":
			next := 0
			if len(args) >= 3 {
				if n, convErr := strconv.Atoi(args[2]); convErr == nil && n >= 0 && n <= 10000 {
					next = n
				}
			}
			if err := app.discovery.Store.ResolveJob(ctx, key, c.Sender().ID, action == "accept"); err != nil {
				logFavoriteResolve(action == "accept", err)
				return answerOnCard(c, utils.EscapeHTML(err.Error()), nil, true)
			}
			logFavoriteResolve(action == "accept", nil)
			return app.showDiscoveryPending(c, next)
		}
	}
	card, err := app.discovery.Store.Card(context.Background(), key, c.Sender().ID, c.Chat().ID)
	if err != nil {
		return c.Respond(&tb.CallbackResponse{Text: "歌曲卡片已过期或不可用，请重新发送指令", ShowAlert: true})
	}
	if action == "bind" {
		if card.Kind != "binding" || card.Snapshot == nil {
			return c.Respond(&tb.CallbackResponse{Text: "绑定按钮无效", ShowAlert: true})
		}
		if err = c.Respond(&tb.CallbackResponse{Text: "正在建立基线…"}); err != nil {
			return err
		}
		card, err = app.discovery.Store.TakeCard(context.Background(), key, c.Sender().ID, c.Chat().ID)
		if err != nil {
			return app.presentFavorites(c, "收藏账号没读出来："+err.Error())
		}
		if _, _, err = app.discovery.Store.Apply(context.Background(), card.User, card.Chat, *card.Snapshot, true); err != nil {
			logFavoriteBind(card.Snapshot.Platform, len(card.Snapshot.Tracks), err)
			return app.presentFavorites(c, "收藏没保存成功："+err.Error())
		}
		logFavoriteBind(card.Snapshot.Platform, len(card.Snapshot.Tracks), nil)
		return app.presentFavorites(c, "✅ 收藏已接上。原来这批先不下载，之后新增的再处理。")
	}
	if !card.IsSongCard() {
		return c.Respond(&tb.CallbackResponse{Text: "这个按钮失效了，重新发 /rediscover 吧", ShowAlert: true})
	}
	if card.Managed {
		return c.Respond(&tb.CallbackResponse{Text: "卡片已更新，请使用当前按钮"})
	}
	if action == "next" {
		if err = c.Respond(&tb.CallbackResponse{Text: "正在寻找下一批…"}); err != nil {
			return err
		}
		return app.RediscoverCommand(c)
	}
	if action == "restore" {
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "按钮参数无效", ShowAlert: true})
		}
		index, convErr := strconv.Atoi(args[2])
		if convErr != nil || index < 0 || index >= len(card.Tracks) {
			return c.Respond(&tb.CallbackResponse{Text: "曲目编号无效", ShowAlert: true})
		}
		if err = c.Respond(&tb.CallbackResponse{Text: "已恢复推荐"}); err != nil {
			return err
		}
		app.rediscoverMu.Lock()
		fresh, loadErr := app.discovery.Store.Card(context.Background(), key, c.Sender().ID, c.Chat().ID)
		if loadErr == nil {
			track := fresh.Tracks[index]
			if loadErr = app.discovery.Store.RestorePreference(context.Background(), fresh.User, track); loadErr == nil {
				fresh.Tracks[index].CardAction = ""
				loadErr = app.discovery.Store.ReplaceCard(context.Background(), fresh)
			}
			card = fresh
		}
		var editErr error
		if loadErr == nil {
			text, markup := app.renderDiscoveryCard(card, index)
			editErr = app.editDiscoveryCard(c, card, index, text, markup, true)
		}
		app.rediscoverMu.Unlock()
		if loadErr != nil {
			return answerOnCard(c, "没恢复成功，过会儿再试一次。", discoveryFavoritesShortcut(), false)
		}
		return editErr
	}
	if action == "page" {
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "按钮参数无效", ShowAlert: true})
		}
		page, e := strconv.Atoi(args[2])
		if e != nil || page < 0 || page > 100 {
			return c.Respond(&tb.CallbackResponse{Text: "页码无效", ShowAlert: true})
		}
		if err = c.Respond(); err != nil {
			return err
		}
		app.rediscoverMu.Lock()
		fresh, loadErr := app.discovery.Store.Card(context.Background(), key, c.Sender().ID, c.Chat().ID)
		if loadErr == nil {
			fresh.Page = page
			loadErr = app.discovery.Store.ReplaceCard(context.Background(), fresh)
			card = fresh
		}
		var editErr error
		if loadErr == nil {
			text, markup := app.renderDiscoveryCard(card, page)
			editErr = app.editDiscoveryCard(c, card, page, text, markup, true)
		}
		app.rediscoverMu.Unlock()
		if loadErr != nil {
			return answerOnCard(c, "进度没存上，稍后重新打开吧。", discoveryFavoritesShortcut(), false)
		}
		return editErr
	}
	type cardChoice struct {
		index int
		track discovery.Track
	}
	var choices []cardChoice
	page := 0
	switch action {
	case "download", "ignore":
		if len(args) != 3 {
			return c.Respond(&tb.CallbackResponse{Text: "按钮参数无效", ShowAlert: true})
		}
		index, e := strconv.Atoi(args[2])
		if e != nil || index < 0 || index >= len(card.Tracks) {
			return c.Respond(&tb.CallbackResponse{Text: "曲目编号无效", ShowAlert: true})
		}
		choices = []cardChoice{{index: index, track: card.Tracks[index]}}
		page = index / discoveryPageSize
	case "batch":
		if len(args) < 3 || len(args) > 4 {
			return c.Respond(&tb.CallbackResponse{Text: "批量参数无效", ShowAlert: true})
		}
		if args[2] == "ask" {
			page := card.Page
			if len(args) == 4 {
				if n, convErr := strconv.Atoi(args[3]); convErr == nil && n >= 0 && n < len(card.Tracks) {
					page = n
				}
			}
			if err = c.Respond(); err != nil {
				return err
			}
			text, markup := rediscoverBatchConfirm(card, page)
			return editDiscoveryMessage(c, text, markup, false)
		}
		var picked []discovery.Track
		switch {
		case args[2] == "all":
			picked = card.Tracks
			if len(args) == 4 {
				if n, convErr := strconv.Atoi(args[3]); convErr == nil && n >= 0 && n < len(card.Tracks) {
					page = n
				}
			}
		case args[2] == "3":
			picked = card.Tracks[:min(3, len(card.Tracks))]
		case strings.HasPrefix(args[2], "p"):
			parsed, e := strconv.Atoi(strings.TrimPrefix(args[2], "p"))
			if e != nil || parsed < 0 {
				return c.Respond(&tb.CallbackResponse{Text: "批量参数无效", ShowAlert: true})
			}
			page = parsed
			start := page * discoveryPageSize
			if start >= len(card.Tracks) {
				return c.Respond(&tb.CallbackResponse{Text: "没有这一首", ShowAlert: true})
			}
			picked = card.Tracks[start:min(start+discoveryPageSize, len(card.Tracks))]
			for offset := range picked {
				choices = append(choices, cardChoice{index: start + offset, track: picked[offset]})
			}
		default:
			return c.Respond(&tb.CallbackResponse{Text: "批量参数无效", ShowAlert: true})
		}
		if !strings.HasPrefix(args[2], "p") {
			for index, track := range picked {
				choices = append(choices, cardChoice{index: index, track: track})
			}
		}
	default:
		return c.Respond(&tb.CallbackResponse{Text: "未知操作", ShowAlert: true})
	}
	ack := "已开始入库"
	if action == "ignore" {
		ack = "不再推荐"
	}
	if err = c.Respond(&tb.CallbackResponse{Text: ack}); err != nil {
		return err
	}
	app.rediscoverMu.Lock()
	card, err = app.discovery.Store.Card(context.Background(), key, c.Sender().ID, c.Chat().ID)
	if err != nil {
		app.rediscoverMu.Unlock()
		return c.Send("这张歌曲卡片已过期，请重新找一次。")
	}
	watch := false
	submitted, queued, skipped, failed := 0, 0, 0, 0
	failureNote := ""
	for _, choice := range choices {
		if choice.index < 0 || choice.index >= len(card.Tracks) || card.Tracks[choice.index].CardAction != "" {
			continue
		}
		submitted++
		track := card.Tracks[choice.index]
		track.CardAction = ""
		track.IngestID = ""
		track.IngestNote = ""
		if action == "ignore" {
			err = app.discovery.Store.Preference(context.Background(), card.User, track, true)
			if err == nil {
				card.Tracks[choice.index].CardAction = "dismissed"
				skipped++
			}
		} else {
			var id string
			track.TasteRecommended = card.Kind == discovery.TasteCardKind
			if card.IsSongCard() {
				track.SourceCard = card.Token
			}
			id, err = app.discovery.Store.Enqueue(context.Background(), card.User, card.Chat, track)
			if err == nil {
				queued++
				watch = true
				card.Tracks[choice.index].IngestID = id
				card.Tracks[choice.index].IngestNote = ""
				card.Tracks[choice.index].CardAction = discovery.Queued
			}
		}
		if err != nil {
			failed++
			failureNote = err.Error()
			if action != "ignore" {
				card.Tracks[choice.index].CardAction = discovery.Failed
				card.Tracks[choice.index].IngestNote = strings.Join(strings.Fields(err.Error()), " ")
			}
		}
	}
	card.Page = page
	if c.Message() != nil {
		card.MessageID = c.Message().ID
	}
	if err = app.discovery.Store.ReplaceCard(context.Background(), card); err != nil {
		app.rediscoverMu.Unlock()
		return answerOnCard(c, "结果没存上，先看看收藏同步里的队列，再决定要不要重试。", discoveryFavoritesShortcut(), false)
	}
	if action == "ignore" {
		utils.InfoWithFormat("[Discovery] 不再推荐结果 submitted=%d ignored=%d failed=%d", submitted, skipped, failed)
	} else {
		utils.InfoWithFormat("[Discovery] 歌曲入库提交 submitted=%d queued=%d skipped=%d failed=%d", submitted, queued, skipped, failed)
	}
	message := c.Message()
	text, markup := app.renderDiscoveryCard(card, page)
	if submitted > 0 && !(action == "ignore" && failed == 0) {
		notice := fmt.Sprintf("提交了 %d 首，排队 %d 首，跳过 %d 首", submitted, queued, skipped)
		if failed > 0 {
			notice += fmt.Sprintf("，失败 %d 首", failed)
			if failureNote != "" {
				notice += "（" + utils.TruncateString(failureNote, 80) + "）"
			}
		}
		text = utils.EscapeHTML(notice) + "\n\n" + text
	}
	editErr := app.editDiscoveryCard(c, card, page, text, markup, true)
	app.rediscoverMu.Unlock()
	if watch && message != nil {
		go app.watchRediscoverCard(card.Token, card.User, card.Chat, message)
	}
	return editErr
}

func (app *BotApp) resolveRediscoverJob(c tb.Context, token string, index int, accept bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := app.discovery.Store
	app.rediscoverMu.Lock()
	defer app.rediscoverMu.Unlock()
	card, err := store.Card(ctx, token, c.Sender().ID, c.Chat().ID)
	if err != nil || !card.IsSongCard() || index >= len(card.Tracks) {
		return c.Respond(&tb.CallbackResponse{Text: "遗珠卡片已过期或不可用", ShowAlert: true})
	}
	track := &card.Tracks[index]
	if track.CardAction != discovery.NeedsConfirmation || track.IngestID == "" {
		return c.Respond(&tb.CallbackResponse{Text: "这首歌已处理或无需确认"})
	}
	err = store.ResolveJob(ctx, track.IngestID, card.User, accept)
	logFavoriteResolve(accept, err)
	notice := "已跳过这首歌"
	if err == nil {
		track.CardAction, track.IngestNote = discovery.Ignored, ""
		if accept {
			track.CardAction = discovery.Queued
			notice = "已确认，重新排队"
		}
	} else {
		// The same job may already have been handled from the favorites card.
		job, readErr := store.Job(ctx, track.IngestID)
		if readErr != nil || job.User != card.User || job.State == discovery.NeedsConfirmation {
			return c.Respond(&tb.CallbackResponse{Text: "暂未能处理，请稍后重试", ShowAlert: true})
		}
		updateRediscoverTrack(track, job)
		notice = "这首歌已处理，已刷新状态"
	}
	card.Page = index
	if err = store.ReplaceCard(ctx, card); err != nil {
		return c.Respond(&tb.CallbackResponse{Text: "卡片更新失败，可再点一次刷新状态", ShowAlert: true})
	}
	responseErr := c.Respond(&tb.CallbackResponse{Text: notice})
	text, markup := app.renderDiscoveryCard(card, index)
	editErr := app.editDiscoveryCard(c, card, index, text, markup, true)
	if !rediscoverSettled(track.CardAction) && c.Message() != nil {
		go app.watchRediscoverCard(card.Token, card.User, card.Chat, c.Message())
	}
	if editErr != nil {
		return editErr
	}
	return responseErr
}

func (app *BotApp) watchRediscoverCard(token string, user, chat int64, message *tb.Message) {
	if app == nil || app.bot == nil || message == nil || token == "" {
		return
	}
	deadline := time.NewTimer(30 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if !app.refreshRediscoverMessage(token, user, chat, message) {
			return
		}
		select {
		case <-deadline.C:
			return
		case <-ticker.C:
		}
	}
}

func (app *BotApp) refreshRediscoverMessage(token string, user, chat int64, message *tb.Message) bool {
	if app == nil || app.discovery == nil || app.discovery.Store == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app.rediscoverMu.Lock()
	card, err := app.discovery.Store.Card(ctx, token, user, chat)
	if err != nil || card.Managed {
		app.rediscoverMu.Unlock()
		return false
	}
	updated, changed, pending, err := syncRediscoverProgress(ctx, app.discovery.Store, card)
	if err != nil {
		app.rediscoverMu.Unlock()
		return true
	}
	if changed {
		if app.bot != nil && message != nil {
			text, markup := app.renderDiscoveryCard(updated, updated.Page)
			err = editDiscoveryText(app.bot, message, text, markup, true, app.discoveryCardPreviewURL(updated, updated.Page))
			if err != nil {
				utils.WarnWithFormat("[Discovery] 更新遗珠进度失败: %v", err)
				app.rediscoverMu.Unlock()
				return pending
			}
		}
		if err = app.discovery.Store.ReplaceCard(ctx, updated); err != nil {
			app.rediscoverMu.Unlock()
			return true
		}
	}
	app.rediscoverMu.Unlock()
	return pending
}

func syncRediscoverProgress(ctx context.Context, store *discovery.Store, card discovery.Card) (discovery.Card, bool, bool, error) {
	if store == nil {
		return card, false, false, nil
	}
	changed := false
	pending := false
	for index := range card.Tracks {
		id := strings.TrimSpace(card.Tracks[index].IngestID)
		action := card.Tracks[index].CardAction
		if id == "" || action == "dismissed" || rediscoverSettled(action) {
			continue
		}
		job, err := store.Job(ctx, id)
		if err != nil {
			pending = true
			continue
		}
		if updateRediscoverTrack(&card.Tracks[index], job) {
			changed = true
		}
		if !rediscoverSettled(job.State) {
			pending = true
		}
	}
	return card, changed, pending, nil
}

func updateRediscoverTrack(track *discovery.Track, job discovery.Job) bool {
	note := ""
	if job.State == discovery.Failed || job.State == discovery.NeedsConfirmation {
		note = strings.Join(strings.Fields(job.Error), " ")
	}
	if track.CardAction == job.State && track.IngestNote == note {
		return false
	}
	if job.State == discovery.NeedsConfirmation && track.URL != job.Track.URL {
		// Show the actual source the user will approve when a fallback needs review.
		plays, lastPlayed, favorite := track.Plays, track.LastPlayed, track.Favorite
		*track = job.Track
		track.IngestID = job.ID
		track.Plays, track.LastPlayed, track.Favorite = plays, lastPlayed, favorite
	}
	track.CardAction, track.IngestNote = job.State, note
	return true
}

func appendDiscoveryRows(markup *tb.ReplyMarkup, rows ...tb.Row) {
	for _, row := range rows {
		var buttons []tb.InlineButton
		for _, button := range row {
			if b := button.Inline(); b != nil {
				buttons = append(buttons, *b)
			}
		}
		if len(buttons) > 0 {
			markup.InlineKeyboard = append(markup.InlineKeyboard, buttons)
		}
	}
}

// Keep action labels readable on narrow Telegram clients.
func appendDiscoveryActionRows(markup *tb.ReplyMarkup, actions tb.Row) {
	for start := 0; start < len(actions); start += 2 {
		appendDiscoveryRows(markup, actions[start:min(start+2, len(actions))])
	}
}

func (app *BotApp) showDiscoveryPending(c tb.Context, page int) error {
	if page < 0 || page > 10000 {
		return answerOnCard(c, "页码无效", nil, false)
	}
	job, index, total, err := app.discovery.Store.ConfirmationAt(context.Background(), c.Sender().ID, page)
	if err != nil {
		return answerOnCard(c, "无法读取待确认任务", nil, false)
	}
	if total == 0 {
		return answerOnCard(c, "✅ 没有待确认任务。", discoveryFavoritesShortcut(), false)
	}
	text, markup := discoveryPendingCard(job, index, total)
	return answerOnCard(c, text, markup, true)
}

func discoveryPendingCard(job discovery.Job, index, total int) (string, *tb.ReplyMarkup) {
	var text strings.Builder
	text.WriteString(discoveryJobCardHeading("需要确认", job.Track))
	text.WriteString(rediscoverTrackFields(job.Track))
	text.WriteString(discoveryJobCardStatus("⚠️ 待确认", job.Error, 120))
	markup := &tb.ReplyMarkup{}
	appendDiscoveryRows(markup, markup.Row(
		markup.Data("确认入库", discoveryCallbackUnique, "accept", job.ID, strconv.Itoa(index)),
		markup.Data("不再处理", discoveryCallbackUnique, "reject", job.ID, strconv.Itoa(index)),
	))
	nav := tb.Row{}
	if index > 0 {
		nav = append(nav, markup.Data("上一首", discoveryCallbackUnique, "pending", strconv.Itoa(index-1)))
	}
	if index+1 < total {
		nav = append(nav, markup.Data("下一首", discoveryCallbackUnique, "pending", strconv.Itoa(index+1)))
	}
	if len(nav) > 0 {
		appendDiscoveryRows(markup, nav)
	}
	appendDiscoveryRows(markup, markup.Row(markup.Data("返回收藏", discoveryCallbackUnique, "favorites", "menu")))
	return strings.TrimRight(text.String(), "\n"), markup
}

func (app *BotApp) showDiscoveryPendingUpload(c tb.Context, page int) error {
	if page < 0 {
		page = 0
	}
	jobs, err := app.discovery.Store.PendingJobs(context.Background(), c.Sender().ID)
	if err != nil {
		return answerOnCard(c, "无法读取待上传任务", nil, false)
	}
	if len(jobs) == 0 {
		return app.presentFavorites(c, "✅ 没有待上传任务。")
	}
	if page >= len(jobs) {
		page = len(jobs) - 1
	}
	text, markup := discoveryPendingUploadCard(jobs[page], page, len(jobs))
	return answerOnCard(c, text, markup, true)
}

func discoveryPendingUploadCard(job discovery.Job, index, total int) (string, *tb.ReplyMarkup) {
	var text strings.Builder
	text.WriteString(discoveryJobCardHeading("待上传", job.Track))
	text.WriteString(rediscoverTrackFields(job.Track))
	text.WriteString(discoveryJobCardStatus("☁️ 等待曲库确认", job.Error, 120))
	markup := &tb.ReplyMarkup{}
	appendDiscoveryRows(markup, markup.Row(
		markup.Data("检查上传", discoveryCallbackUnique, "status", "menu"),
		markup.Data("返回收藏", discoveryCallbackUnique, "favorites", "menu"),
	))
	nav := tb.Row{}
	if index > 0 {
		nav = append(nav, markup.Data("上一首", discoveryCallbackUnique, "pending_upload", strconv.Itoa(index-1)))
	}
	if index+1 < total {
		nav = append(nav, markup.Data("下一首", discoveryCallbackUnique, "pending_upload", strconv.Itoa(index+1)))
	}
	if len(nav) > 0 {
		appendDiscoveryRows(markup, nav)
	}
	return strings.TrimRight(text.String(), "\n"), markup
}

func rediscoverBatchConfirm(card discovery.Card, page int) (string, *tb.ReplyMarkup) {
	waiting := 0
	for _, track := range card.Tracks {
		if track.CardAction == "" {
			waiting++
		}
	}
	if page < 0 || page >= len(card.Tracks) {
		page = 0
	}
	title := "当前这首"
	if page >= 0 && page < len(card.Tracks) {
		if name := strings.TrimSpace(card.Tracks[page].Title); name != "" {
			title = "《" + utils.TruncateString(name, 24) + "》"
		}
	}
	text := fmt.Sprintf("剩下 %d 首都入库？\n\n包括%s。确认后我会一起放进下载队列。", waiting, title)
	markup := &tb.ReplyMarkup{}
	appendDiscoveryRows(markup,
		markup.Row(markup.Data("确认全部入库", discoveryCallbackUnique, "batch", card.Token, "all", strconv.Itoa(page))),
		markup.Row(markup.Data("返回这首", discoveryCallbackUnique, "page", card.Token, strconv.Itoa(page))),
	)
	return text, markup
}

func (app *BotApp) showDiscoveryFailed(c tb.Context, page int) error {
	if page < 0 {
		page = 0
	}
	jobs, total, err := app.discovery.Store.FailedJobs(context.Background(), c.Sender().ID, page, 1)
	if err != nil {
		return answerOnCard(c, "无法读取失败记录", nil, false)
	}
	if total == 0 {
		return app.presentFavorites(c, "✅ 没有入库异常。")
	}
	if page >= total {
		page = total - 1
		jobs, _, err = app.discovery.Store.FailedJobs(context.Background(), c.Sender().ID, page, 1)
		if err != nil || len(jobs) == 0 {
			return answerOnCard(c, "无法读取失败记录", nil, false)
		}
	}
	text, markup := discoveryFailedCard(jobs[0], page, total)
	return answerOnCard(c, text, markup, true)
}

func (app *BotApp) openFailedDiscoverySong(c tb.Context, id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	job, err := app.discovery.Store.Job(ctx, id)
	if err != nil || job.User != c.Sender().ID || job.Chat != c.Chat().ID {
		return c.Respond(&tb.CallbackResponse{Text: "找不到这首歌的入库异常", ShowAlert: true})
	}
	if job.State != discovery.Failed {
		return c.Respond(&tb.CallbackResponse{Text: "当前状态：" + discovery.StateLabel(job.State), ShowAlert: true})
	}
	if err := c.Respond(); err != nil {
		return err
	}
	text, markup := discoveryFailedCard(job, 0, 1)
	return c.Send(text, tb.ModeHTML, markup)
}

func discoveryFailedCard(job discovery.Job, index, total int) (string, *tb.ReplyMarkup) {
	var text strings.Builder
	text.WriteString(discoveryJobCardHeading("入库异常", job.Track))
	text.WriteString(rediscoverTrackFields(job.Track))
	note := job.Error
	if strings.TrimSpace(note) == "" {
		note = "未记录"
	}
	text.WriteString(discoveryJobCardStatus("⚠️ 入库失败", note, 160))
	markup := &tb.ReplyMarkup{}
	appendDiscoveryRows(markup,
		markup.Row(
			markup.Data("重试", discoveryCallbackUnique, "retry", job.ID),
			markup.Data("换平台", discoveryCallbackUnique, "switch_source", job.ID, strconv.Itoa(index)),
		),
		markup.Row(
			markup.Data("不再处理", discoveryCallbackUnique, "dismiss_job", job.ID, strconv.Itoa(index)),
			markup.Data("返回收藏", discoveryCallbackUnique, "favorites", "menu"),
		),
	)
	nav := tb.Row{}
	if index > 0 {
		nav = append(nav, markup.Data("上一首", discoveryCallbackUnique, "failed", strconv.Itoa(index-1)))
	}
	if index+1 < total {
		nav = append(nav, markup.Data("下一首", discoveryCallbackUnique, "failed", strconv.Itoa(index+1)))
	}
	if len(nav) > 0 {
		appendDiscoveryRows(markup, nav)
	}
	return strings.TrimRight(text.String(), "\n"), markup
}

func discoveryFailedRecoveryMarkup() *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	markup.Inline(markup.Row(markup.Data("返回收藏", discoveryCallbackUnique, "favorites", "menu")))
	return markup
}

// switchFailedJobSource only requeues after a verified same-recording source
// is found. A failed lookup leaves the original job untouched and shows a
// recovery card instead of pretending the download was restarted.
func (app *BotApp) switchFailedJobSource(c tb.Context, id string) error {
	if c.Sender() == nil || c.Chat() == nil {
		return answerOnCard(c, "无法读取当前会话。", nil, false)
	}
	if !app.favoritesCommandMu.TryLock() {
		return answerOnCard(c, "另一项收藏操作正在处理，请稍后再试。", discoveryFailedRecoveryMarkup(), true)
	}
	user := c.Sender().ID
	next := 0
	if len(c.Args()) >= 4 {
		next, _ = strconv.Atoi(c.Args()[3])
	}
	app.goDiscovery(func() {
		defer app.favoritesCommandMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		job, err := app.discovery.Store.Job(ctx, id)
		if err != nil || job.User != user || job.Chat != c.Chat().ID || job.State != discovery.Failed {
			_ = editDiscoveryMessage(c, "这条异常已经处理过了。", discoveryFailedRecoveryMarkup(), true)
			return
		}
		alternate, resolveErr := app.discovery.ResolveFromAnotherPlatform(ctx, job.Track)
		if resolveErr != nil {
			note := "没有找到可确认的同版录音，原任务未改。"
			if errors.Is(resolveErr, discovery.ErrAmbiguousRecording) {
				note = "其他平台有多个可能版本，未自动替换原任务。"
			} else if errors.Is(resolveErr, discovery.ErrRecordingSearchIncomplete) {
				note = "部分平台搜索未完成，可稍后重试。原任务未改。"
			}
			text, markup := discoveryFailedCard(job, 0, 1)
			_ = editDiscoveryMessage(c, text+"\n\n没能换平台："+utils.EscapeHTML(note), markup, true)
			return
		}
		requeued, err := app.discovery.Store.RetryJobWithSource(ctx, job, alternate)
		if err != nil {
			text, markup := discoveryFailedCard(job, 0, 1)
			_ = editDiscoveryMessage(c, text+"\n\n已找到其他音源，重新排队失败，请重试。", markup, true)
			return
		}
		if !requeued {
			_ = editDiscoveryMessage(c, "这条异常已经处理过了。", discoveryFailedRecoveryMarkup(), true)
			return
		}
		if err = app.discovery.Store.RememberFavorite(ctx, job.User, alternate); err != nil {
			utils.WarnWithFormat("[Discovery] 换平台来源记录失败: %v", err)
		}
		utils.InfoWithFormat("[Discovery] 入库异常已换平台重试《%s》%s → %s", utils.TruncateString(job.Track.Title, 40), utils.TruncateString(job.Track.Artist, 24), aichat.PlatformLabel(alternate.Platform))
		_ = app.showDiscoveryFailed(c, next)
	})
	return nil
}

func telegramReplyMarkup(markup *tb.ReplyMarkup) (string, error) {
	if markup == nil {
		markup = &tb.ReplyMarkup{}
	}
	cloned := *markup
	cloned.InlineKeyboard = make([][]tb.InlineButton, len(markup.InlineKeyboard))
	for i, row := range markup.InlineKeyboard {
		cloned.InlineKeyboard[i] = append([]tb.InlineButton(nil), row...)
		for j := range cloned.InlineKeyboard[i] {
			key := &cloned.InlineKeyboard[i][j]
			if key.Unique == "" {
				continue
			}
			if key.Data == "" {
				key.Data = "\f" + key.Unique
			} else {
				key.Data = "\f" + key.Unique + "|" + key.Data
			}
			key.Unique = ""
		}
	}
	raw, err := json.Marshal(cloned)
	return string(raw), err
}

func tasteSeedLine(card discovery.Card) string {
	if card.Taste == nil {
		return ""
	}
	title := strings.TrimSpace(card.Taste.Request.SeedTitle)
	if title == "" {
		return ""
	}
	line := "种子: 《" + utils.EscapeHTML(utils.TruncateString(title, 40)) + "》"
	if artist := strings.TrimSpace(card.Taste.Request.SeedArtist); artist != "" {
		line += " · " + utils.EscapeHTML(utils.TruncateString(artist, 32))
	}
	return line + "\n"
}
