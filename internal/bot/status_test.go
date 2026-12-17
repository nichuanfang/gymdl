package bot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/core"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/task"
	"github.com/nichuanfang/gymdl/processor/music"
)

func TestStatusDistinguishesWaitingDownloadsAndUnreadableWebDAV(t *testing.T) {
	now := time.Now()
	app := &BotApp{
		activeMusicKeys: map[string]struct{}{"downloading": {}, "held-by-confirmation": {}},
		pendingMusic: map[string]pendingMusicDownload{
			"held":           {reservationKey: "held-by-confirmation", expiresAt: now.Add(time.Minute)},
			"no-reservation": {expiresAt: now.Add(time.Minute)},
		},
	}
	root := filepath.Join(t.TempDir(), "outbox")
	if err := os.WriteFile(root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := core.GlobalWebDAV
	core.GlobalWebDAV = &core.WebDAV{Outbox: core.NewWebDAVOutbox(root)}
	t.Cleanup(func() { core.GlobalWebDAV = previous })
	text := formatServiceStatus(app.collectServiceStatus(now, 1))
	for _, expected := range []string{"机器人正在下载 1 个", "等待确认重复 2 个", "WebDAV 待上传队列暂不可读"} {
		if !strings.Contains(text, expected) {
			t.Errorf("missing %q in:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "WebDAV 未启用") {
		t.Fatal("unreadable queue was reported as disabled")
	}
}

func TestFormatServiceStatusKeepsTheQuietAndBusyShapes(t *testing.T) {
	quiet := formatServiceStatus(serviceStatus{PendingKnown: true})
	for _, want := range []string{"下载：空闲", "失败：最近没有失败记录", "入库：没有待上传", "Cookie：未配置"} {
		if !strings.Contains(quiet, want) {
			t.Errorf("quiet status missing %q:\n%s", want, quiet)
		}
	}
	busy := formatServiceStatus(serviceStatus{
		Active:         []string{"qq 下载中", "netease 整理中", "a", "b", "c", "d"},
		LastFailure:    formatFailedTask(&task.Task{Platform: "qq", Error: "musickey 过期", UpdatedAt: time.Date(2026, 11, 16, 7, 23, 0, 0, time.Local), SongInfo: []*music.SongInfo{{SongName: "晴天", SongArtists: "周杰伦"}}}),
		PendingKnown:   true,
		PendingUploads: 2,
		CookieKnown:    true,
		CookieExists:   true,
		CookieModTime:  time.Date(2026, 11, 16, 8, 1, 0, 0, time.Local),
	})
	for _, want := range []string{"· qq 下载中", "· 还有 1 个", "晴天 — 周杰伦", "待上传 2 个", "Cookie：文件更新于 11-16 08:01"} {
		if !strings.Contains(busy, want) {
			t.Errorf("busy status missing %q:\n%s", want, busy)
		}
	}
	if strings.Contains(busy, "http") || strings.Contains(busy, "/data/") {
		t.Fatalf("status leaked a url or path:\n%s", busy)
	}
}

func TestFormatServiceStatusIncludesTheFavoritesQueue(t *testing.T) {
	status := formatServiceStatus(serviceStatus{
		PendingKnown:            true,
		DiscoveryRunning:        1,
		DiscoveryQueued:         2,
		DiscoveryPendingConfirm: 1,
		DiscoveryFailed:         3,
	})
	for _, want := range []string{
		"下载：", "收藏入库：1 个下载中，2 个排队",
		"失败：收藏入库异常 3 个", "入库：待曲库确认 1 个",
	} {
		if !strings.Contains(status, want) {
			t.Errorf("favorites status missing %q:\n%s", want, status)
		}
	}
	if strings.Contains(status, "下载：空闲") || strings.Contains(status, "失败：最近没有失败记录") {
		t.Fatalf("favorites work was hidden behind an idle status:\n%s", status)
	}

	uploadOnly := formatServiceStatus(serviceStatus{
		PendingKnown:            true,
		PendingUploads:          2,
		DiscoveryPendingConfirm: 1,
	})
	if !strings.Contains(uploadOnly, "入库：WebDAV 待上传 2 个；待曲库确认 1 个") {
		t.Fatalf("both upload queues were not reported:\n%s", uploadOnly)
	}
}

func TestFormatServiceStatusIncludesAccompanimentAndAIQueues(t *testing.T) {
	status := serviceStatus{
		Active:                  []string{"AI 对话排队 1 个", "AI 批量下载处理中"},
		PendingKnown:            true,
		AccompanimentKnown:      true,
		AccompanimentQueued:     2,
		AccompanimentProcessing: 1,
		AccompanimentAttention:  1,
	}
	text := formatServiceStatus(status)
	for _, want := range []string{
		"AI 对话排队 1 个", "AI 批量下载处理中",
		"伴奏待处理 2 个", "伴奏处理中 1 个", "伴奏待核对 1 个",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("queue status missing %q:\n%s", want, text)
		}
	}
}

func TestCollectServiceStatusIncludesChatDownloadQueue(t *testing.T) {
	const chatID = int64(77)
	app := &BotApp{
		aiTurnLocks: map[int64]*aiTurnLockEntry{
			chatID: {queue: []*aiTurnWaiter{{}, {}, {}}},
		},
		aiBatchRunning: map[int64]struct{}{chatID: {}},
	}
	status := app.collectServiceStatusForChat(time.Now(), 1, chatID)
	if status.AIQueued != 2 || !status.AIBatchRunning ||
		!strings.Contains(strings.Join(status.Active, "\n"), "AI 对话排队 2 个") ||
		!strings.Contains(strings.Join(status.Active, "\n"), "AI 批量下载处理中") {
		t.Fatalf("chat queue status = %+v", status)
	}
	otherChat := app.collectServiceStatusForChat(time.Now(), 1, chatID+1)
	if otherChat.AIQueued != 0 || otherChat.AIBatchRunning {
		t.Fatalf("another chat saw the wrong batch state: %+v", otherChat)
	}
}

func TestAccompanimentQueueStatusCounts(t *testing.T) {
	queue, err := openAccompanimentQueue(filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer queue.db.Close()
	ctx := t.Context()
	for i, state := range []string{"queued", "queued", "polling", "submitting", "submitting", "finished"} {
		path := fmt.Sprintf("path-%d", i)
		remoteHash := ""
		if i == 3 {
			remoteHash = "remote-job"
		}
		if _, err := queue.db.ExecContext(ctx, `INSERT INTO accompaniment_jobs(id, user_id, message_id, path, file_json, created, state, remote_hash) VALUES(?, 1, 1, ?, '{}', ?, ?, ?)`, fmt.Sprintf("job-%d", i), path, time.Now().UnixNano(), state, remoteHash); err != nil {
			t.Fatal(err)
		}
	}
	queued, processing, attention, err := queue.statusCounts(ctx)
	if err != nil || queued != 2 || processing != 2 || attention != 1 {
		t.Fatalf("queue counts = %d queued, %d processing, %d attention, err=%v", queued, processing, attention, err)
	}
}

func TestPendingNeedsConfirmationDoesNotDoubleCountOutbox(t *testing.T) {
	jobs := []discovery.Job{
		{Track: discovery.Track{Title: "冬天剧终（The End）", Artist: "马旭东"}},
		{Track: discovery.Track{Title: "另一首", Artist: "甲"}},
	}
	outbox := []*core.PendingUpload{{Title: "冬天剧终(The End)", Artist: "马旭东"}}
	if got := pendingNeedsConfirmation(jobs, outbox); got != 1 {
		t.Fatalf("pending without outbox = %d, want 1", got)
	}
	if got := pendingNeedsConfirmation(jobs, nil); got != 2 {
		t.Fatalf("pending without WebDAV = %d, want 2", got)
	}
}

func TestStatusReportsManualConfirmationWithoutPendingUploads(t *testing.T) {
	store, err := discovery.Open(filepath.Join(t.TempDir(), "discovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	track := discovery.Track{Platform: "qq", ID: "song", Title: "Song", Artist: "Artist"}
	id, err := store.Enqueue(ctx, 7, 7, track)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, discovery.Job{ID: id, Track: track}, discovery.NeedsConfirmation, "", "", 0); err != nil {
		t.Fatal(err)
	}
	app := &BotApp{discovery: &discovery.Service{Store: store}}
	status := app.collectServiceStatus(time.Now(), 7)
	if status.DiscoveryPendingUpload != 0 || status.DiscoveryNeedsReview != 1 ||
		!strings.Contains(formatServiceStatus(status), "待人工确认 1 个，发送 /favorites 处理") {
		t.Fatalf("status = %+v", status)
	}
}

func TestServiceStatusShowsCheckTimeWithoutClaimingUpstreamHealth(t *testing.T) {
	status := serviceStatus{CheckedAt: time.Date(2026, 12, 5, 12, 34, 56, 0, time.Local), AIConfigured: true, AIEnabled: true, AIModel: "configured-model"}
	text := formatServiceStatus(status)
	if !strings.Contains(text, "AI：已启用（configured-model）") || !strings.Contains(text, "更新于 12-05 12:34:56") {
		t.Fatal(text)
	}
	status.AIEnabled = false
	if text = formatServiceStatus(status); !strings.Contains(text, "AI：未启用") || strings.Contains(text, "configured-model") {
		t.Fatal(text)
	}
}
