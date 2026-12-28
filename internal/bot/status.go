package bot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/core"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/gin/task"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

const serviceStatusCallbackUnique = "svc_status"

var serviceStatusEndpoint = tb.InlineButton{Unique: serviceStatusCallbackUnique}

type serviceStatus struct {
	CheckedAt          time.Time
	AIConfigured       bool
	AIEnabled          bool
	AIModel            string
	Active             []string
	LastFailure        string
	PendingUploads     int
	PendingKnown       bool
	PendingUnavailable bool
	CookieKnown        bool
	CookieExists       bool
	CookieModTime      time.Time
	// Favorites owns a separate durable import queue. Its downloading/to-upload
	// rows still belong in /status instead of being hidden behind "空闲".
	DiscoveryRunning         int
	DiscoveryQueued          int
	DiscoveryPendingUpload   int
	DiscoveryPendingConfirm  int
	DiscoveryNeedsReview     int
	DiscoveryFailed          int
	AccompanimentKnown       bool
	AccompanimentUnavailable bool
	AccompanimentQueued      int
	AccompanimentProcessing  int
	AccompanimentAttention   int
	AIQueued                 int
	AIBatchRunning           bool
}

// StatusCommand reports download, upload and cookie state without calling the model.
func (app *BotApp) StatusCommand(c tb.Context) error {
	return app.presentServiceStatus(c)
}

func (app *BotApp) presentServiceStatus(c tb.Context) error {
	var user int64
	if c.Sender() != nil {
		user = c.Sender().ID
	}
	chatID := int64(0)
	if c.Chat() != nil {
		chatID = c.Chat().ID
	}
	status := app.collectServiceStatusForChat(time.Now(), user, chatID)
	markup := &tb.ReplyMarkup{}
	if c.Chat() != nil && user != 0 {
		button := func(label, action string) tb.Btn {
			return markup.Data(label, serviceStatusCallbackUnique, action, strconv.FormatInt(user, 10), strconv.FormatInt(c.Chat().ID, 10))
		}
		row := markup.Row(button("刷新状态", "refresh"))
		discoveryReady := app.discoveryAvailable(c) == nil && app.discovery.Store != nil
		if discoveryReady {
			row = append(row, button("收藏同步", "favorites"))
		}
		appendDiscoveryRows(markup, row)
		if discoveryReady {
			var attention tb.Row
			if status.DiscoveryNeedsReview > 0 {
				attention = append(attention, button(fmt.Sprintf("处理待确认 · %d", status.DiscoveryNeedsReview), "pending"))
			}
			if status.DiscoveryFailed > 0 {
				attention = append(attention, button(fmt.Sprintf("查看入库异常 · %d", status.DiscoveryFailed), "failed"))
			}
			if len(attention) > 0 {
				appendDiscoveryRows(markup, attention)
			}
		}
	}
	return answerOnCard(c, formatServiceStatus(status), markup, true)
}

func (app *BotApp) HandleServiceStatusCallback(c tb.Context) error {
	args := c.Args()
	if len(args) != 3 || c.Sender() == nil || c.Chat() == nil || c.Message() == nil ||
		app.cfg == nil || app.cfg.Telegram == nil || !app.allowedTelegramUser(c.Sender().ID) ||
		args[1] != strconv.FormatInt(c.Sender().ID, 10) || args[2] != strconv.FormatInt(c.Chat().ID, 10) {
		return c.Respond(&tb.CallbackResponse{Text: "这张状态卡片不可用，请重新发送 /status。", ShowAlert: true})
	}
	action := args[0]
	if action != "refresh" {
		if action != "favorites" && action != "pending" && action != "failed" {
			return c.Respond(&tb.CallbackResponse{Text: "按钮无效，请重新发送 /status。", ShowAlert: true})
		}
		if err := app.discoveryAvailable(c); err != nil {
			return c.Respond(&tb.CallbackResponse{Text: err.Error(), ShowAlert: true})
		}
		if app.discovery.Store == nil {
			return c.Respond(&tb.CallbackResponse{Text: "收藏服务尚未就绪，请稍后重试。", ShowAlert: true})
		}
	}
	if err := c.Respond(); err != nil {
		return err
	}
	switch action {
	case "favorites":
		return app.showFavorites(c)
	case "pending":
		return app.showDiscoveryPending(c, 0)
	case "failed":
		return app.showDiscoveryFailed(c, 0)
	default:
		return app.presentServiceStatus(c)
	}
}

func (app *BotApp) collectServiceStatus(now time.Time, user int64) serviceStatus {
	return app.collectServiceStatusForChat(now, user, user)
}

func (app *BotApp) collectServiceStatusForChat(now time.Time, user, chatID int64) serviceStatus {
	status := serviceStatus{CheckedAt: now}
	if app.cfg != nil && app.cfg.AI != nil {
		status.AIConfigured = true
		status.AIEnabled = app.aiAvailable()
		status.AIModel = strings.TrimSpace(app.cfg.AI.Model)
	}
	if tm := web.GetTaskManager(); tm != nil {
		for _, item := range tm.GetActiveTasks() {
			if item == nil {
				continue
			}
			line := strings.TrimSpace(item.Platform + " " + item.Progress)
			if line == "" {
				line = string(item.Status)
			}
			status.Active = append(status.Active, line)
		}
		failed, _ := tm.GetFilteredHistory(0, 1, task.HistoryFilter{Status: string(task.TaskStatusFailed)})
		if len(failed) > 0 && failed[0] != nil {
			status.LastFailure = formatFailedTask(failed[0])
		}
	}
	if app.discovery != nil && app.discovery.Store != nil {
		counts, err := app.discovery.Store.JobCounts(context.Background(), user)
		if err != nil {
			utils.WarnWithFormat("[Status] 读取收藏入库队列失败: %v", err)
		} else {
			status.DiscoveryRunning = counts[discovery.Running]
			status.DiscoveryQueued = counts[discovery.Queued]
			status.DiscoveryPendingUpload = counts[discovery.PendingUpload]
			status.DiscoveryNeedsReview = counts[discovery.NeedsConfirmation]
			status.DiscoveryFailed = counts[discovery.Failed]
		}
	}
	if app.accompaniment.queue != nil {
		status.AccompanimentKnown = true
		var err error
		status.AccompanimentQueued, status.AccompanimentProcessing, status.AccompanimentAttention, err = app.accompaniment.queue.statusCounts(context.Background())
		if err != nil {
			status.AccompanimentUnavailable = true
			status.AccompanimentQueued = 0
			status.AccompanimentProcessing = 0
			status.AccompanimentAttention = 0
			utils.WarnWithFormat("[Status] 读取伴奏提取队列失败: %v", err)
		}
	}
	app.pendingMu.Lock()
	app.purgeExpiredPendingLocked(now)
	active := len(app.activeMusicKeys)
	pending := len(app.pendingMusic)
	pendingKeys := make(map[string]struct{}, pending)
	for _, item := range app.pendingMusic {
		if _, reserved := app.activeMusicKeys[item.reservationKey]; reserved && item.reservationKey != "" {
			pendingKeys[item.reservationKey] = struct{}{}
		}
	}
	active -= len(pendingKeys)
	app.pendingMu.Unlock()
	if active > 0 {
		status.Active = append(status.Active, fmt.Sprintf("机器人正在下载 %d 个", active))
	}
	if pending > 0 {
		status.Active = append(status.Active, fmt.Sprintf("等待确认重复 %d 个", pending))
	}
	if chatID != 0 {
		app.aiTurnMu.Lock()
		if entry := app.aiTurnLocks[chatID]; entry != nil && len(entry.queue) > 1 {
			status.AIQueued = len(entry.queue) - 1
		}
		_, status.AIBatchRunning = app.aiBatchRunning[chatID]
		app.aiTurnMu.Unlock()
		if status.AIQueued > 0 {
			status.Active = append(status.Active, fmt.Sprintf("AI 对话排队 %d 个", status.AIQueued))
		}
		if status.AIBatchRunning {
			status.Active = append(status.Active, "AI 批量下载处理中")
		}
	}
	var outbox []*core.PendingUpload
	if core.GlobalWebDAV != nil && core.GlobalWebDAV.Outbox != nil {
		if items, err := core.GlobalWebDAV.Outbox.List(); err == nil {
			status.PendingKnown = true
			status.PendingUploads = len(items)
			outbox = items
		} else {
			status.PendingUnavailable = true
		}
	}
	if status.DiscoveryPendingUpload > 0 && !status.PendingUnavailable && app.discovery != nil && app.discovery.Store != nil {
		jobs, err := app.discovery.Store.PendingJobs(context.Background(), user)
		if err != nil {
			utils.WarnWithFormat("[Status] 读取收藏待上传任务失败: %v", err)
			status.DiscoveryPendingConfirm = status.DiscoveryPendingUpload
		} else {
			status.DiscoveryPendingConfirm = pendingNeedsConfirmation(jobs, outbox)
		}
	}
	if app.cfg != nil && app.cfg.CookieCloud != nil && app.cfg.CookieCloud.CookieFilePath != "" && app.cfg.CookieCloud.CookieFile != "" {
		status.CookieKnown = true
		info, err := os.Stat(filepath.Join(app.cfg.CookieCloud.CookieFilePath, app.cfg.CookieCloud.CookieFile))
		if err == nil {
			status.CookieExists = true
			status.CookieModTime = info.ModTime()
		}
	}
	return status
}

// pendingNeedsConfirmation counts favorite jobs waiting on a library check that
// are not already represented by a WebDAV outbox file. Both queues legitimately
// contain the same song after a NAS outage; status should not count it twice.
func pendingNeedsConfirmation(jobs []discovery.Job, outbox []*core.PendingUpload) int {
	if len(jobs) == 0 {
		return 0
	}
	uploaded := map[string]bool{}
	for _, item := range outbox {
		if item == nil {
			continue
		}
		if key := statusTrackKey(item.Title, item.Artist); key != "" {
			uploaded[key] = true
		}
	}
	pending := 0
	for _, job := range jobs {
		if !uploaded[statusTrackKey(job.Track.Title, job.Track.Artist)] {
			pending++
		}
	}
	return pending
}

func statusTrackKey(title, artist string) string {
	title = discovery.Normalize(title)
	if title == "" {
		return ""
	}
	return title + "\x00" + discovery.Normalize(artist)
}

func formatFailedTask(item *task.Task) string {
	parts := make([]string, 0, 3)
	if platform := strings.TrimSpace(item.Platform); platform != "" {
		parts = append(parts, platform)
	}
	if len(item.SongInfo) > 0 && item.SongInfo[0] != nil {
		name := strings.TrimSpace(item.SongInfo[0].SongName)
		artist := strings.TrimSpace(item.SongInfo[0].SongArtists)
		switch {
		case name != "" && artist != "":
			parts = append(parts, name+" — "+artist)
		case name != "":
			parts = append(parts, name)
		}
	}
	if item.Error != "" {
		parts = append(parts, utils.TruncateString(item.Error, 80))
	} else if progress := strings.TrimSpace(item.Progress); progress != "" {
		parts = append(parts, progress)
	}
	if !item.UpdatedAt.IsZero() {
		parts = append(parts, item.UpdatedAt.Format("01-02 15:04"))
	}
	if len(parts) == 0 {
		return "有一次失败，没有更多细节"
	}
	return strings.Join(parts, " · ")
}

func formatServiceStatus(status serviceStatus) string {
	var text strings.Builder
	text.WriteString("📡 <b>服务状态</b>\n──────────────────\n")
	if len(status.Active) == 0 && status.DiscoveryRunning == 0 && status.DiscoveryQueued == 0 {
		text.WriteString("下载：空闲\n")
	} else {
		text.WriteString("下载：\n")
		shown := status.Active
		extra := 0
		if len(shown) > 5 {
			extra = len(shown) - 5
			shown = shown[:5]
		}
		for _, line := range shown {
			text.WriteString("· ")
			text.WriteString(utils.EscapeHTML(strings.TrimSpace(line)))
			text.WriteString("\n")
		}
		if extra > 0 {
			fmt.Fprintf(&text, "· 还有 %d 个\n", extra)
		}
		if status.DiscoveryRunning > 0 || status.DiscoveryQueued > 0 {
			text.WriteString("· 收藏入库：")
			if status.DiscoveryRunning > 0 {
				fmt.Fprintf(&text, "%d 个下载中", status.DiscoveryRunning)
			}
			if status.DiscoveryQueued > 0 {
				if status.DiscoveryRunning > 0 {
					text.WriteString("，")
				}
				fmt.Fprintf(&text, "%d 个排队", status.DiscoveryQueued)
			}
			text.WriteByte('\n')
		}
	}

	pending := make([]string, 0, 3)
	if status.PendingUnavailable {
		pending = append(pending, "WebDAV 待上传队列暂不可读")
		if status.DiscoveryPendingUpload > 0 {
			pending = append(pending, fmt.Sprintf("收藏待上传或曲库确认 %d 个", status.DiscoveryPendingUpload))
		}
	}
	if status.PendingKnown {
		if status.PendingUploads > 0 {
			pending = append(pending, fmt.Sprintf("WebDAV 待上传 %d 个", status.PendingUploads))
		}
	}
	if status.DiscoveryPendingConfirm > 0 {
		pending = append(pending, fmt.Sprintf("待曲库确认 %d 个", status.DiscoveryPendingConfirm))
	}
	if status.DiscoveryNeedsReview > 0 {
		pending = append(pending, fmt.Sprintf("待人工确认 %d 个，发送 /favorites 处理", status.DiscoveryNeedsReview))
	}
	queue := make([]string, 0, 2)
	if status.AccompanimentUnavailable {
		queue = append(queue, "伴奏提取队列暂不可读")
	} else if status.AccompanimentKnown {
		if status.AccompanimentQueued > 0 {
			queue = append(queue, fmt.Sprintf("伴奏待处理 %d 个", status.AccompanimentQueued))
		}
		if status.AccompanimentProcessing > 0 {
			queue = append(queue, fmt.Sprintf("伴奏处理中 %d 个", status.AccompanimentProcessing))
		}
		if status.AccompanimentAttention > 0 {
			queue = append(queue, fmt.Sprintf("伴奏待核对 %d 个", status.AccompanimentAttention))
		}
		if len(queue) == 0 {
			queue = append(queue, "暂无待处理")
		}
	}
	if len(pending) > 0 {
		text.WriteString("入库：")
		text.WriteString(strings.Join(pending, "；"))
		text.WriteByte('\n')
	} else if !status.PendingKnown {
		text.WriteString("入库：WebDAV 未启用\n")
	} else {
		text.WriteString("入库：没有待上传\n")
	}
	if len(queue) > 0 {
		text.WriteString("队列：")
		text.WriteString(strings.Join(queue, "；"))
		text.WriteByte('\n')
	}
	if status.LastFailure == "" && status.DiscoveryFailed == 0 {
		text.WriteString("失败：最近没有失败记录\n")
	} else if status.LastFailure != "" {
		text.WriteString("失败：")
		text.WriteString(utils.EscapeHTML(status.LastFailure))
		text.WriteString("\n")
		if status.DiscoveryFailed > 0 {
			fmt.Fprintf(&text, "收藏失败：%d 个，发送 /favorites 查看\n", status.DiscoveryFailed)
		}
	} else {
		fmt.Fprintf(&text, "失败：收藏入库异常 %d 个，发送 /favorites 查看\n", status.DiscoveryFailed)
	}

	switch {
	case !status.CookieKnown:
		text.WriteString("Cookie：未配置")
	case !status.CookieExists:
		text.WriteString("Cookie：还没有文件，网易云、B 站、YouTube 下载会失败")
	default:
		text.WriteString("Cookie：文件更新于 ")
		text.WriteString(status.CookieModTime.Format("01-02 15:04"))
	}
	if status.AIConfigured {
		if status.AIEnabled {
			text.WriteString("\nAI：已启用")
			if status.AIModel != "" {
				fmt.Fprintf(&text, "（%s）", utils.EscapeHTML(utils.TruncateString(status.AIModel, 64)))
			}
		} else {
			text.WriteString("\nAI：未启用")
		}
	}
	if !status.CheckedAt.IsZero() {
		text.WriteString("\n\n更新于 ")
		text.WriteString(status.CheckedAt.Format("01-02 15:04:05"))
	}
	return text.String()
}
