package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/mvsep"
	"github.com/nichuanfang/gymdl/internal/storage"
	"github.com/nichuanfang/gymdl/processor"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	tb "gopkg.in/telebot.v4"
)

type accompanimentQueue struct {
	db *sql.DB
}

type accompanimentJob struct {
	id, state, hash string
	user            int64
	message         int
	file            web.FileEntry
	started         int64
}

const accompanimentTempRoot = "data/temp/accompaniment"

func openAccompanimentQueue(path string) (*accompanimentQueue, error) {
	db, err := storage.Open(path)
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`
CREATE TABLE IF NOT EXISTS accompaniment_jobs (
	id TEXT PRIMARY KEY, user_id INTEGER NOT NULL, message_id INTEGER NOT NULL,
	path TEXT NOT NULL, file_json TEXT NOT NULL, created INTEGER NOT NULL,
	state TEXT NOT NULL DEFAULT 'queued', remote_hash TEXT NOT NULL DEFAULT '',
	started INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS accompaniment_active_file
	ON accompaniment_jobs(user_id, path) WHERE state != 'finished';
CREATE TABLE IF NOT EXISTS accompaniment_library_cache (
	id INTEGER PRIMARY KEY CHECK(id = 1), source TEXT NOT NULL, snapshot BLOB NOT NULL
);
`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &accompanimentQueue{db: db}, nil
}

func (q *accompanimentQueue) enqueue(ctx context.Context, id string, user int64, message int, file web.FileEntry, mode int) (bool, error) {
	// Capture the storage mode with the file version so a config change cannot
	// resolve a queued track against a different backend.
	data, err := json.Marshal(accompanimentFile{FileEntry: file, Mode: mode})
	if err != nil {
		return false, err
	}
	res, err := q.db.ExecContext(ctx, `INSERT INTO accompaniment_jobs(id, user_id, message_id, path, file_json, created)
		VALUES(?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, id, user, message, file.Path, data, time.Now().UnixNano())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

type accompanimentFile struct {
	web.FileEntry
	Mode int `json:"mode"`
}

func (q *accompanimentQueue) next(ctx context.Context) (accompanimentJob, int, error) {
	var job accompanimentJob
	var data []byte
	err := q.db.QueryRowContext(ctx, `SELECT id, user_id, message_id, file_json, state, remote_hash, started
		FROM accompaniment_jobs WHERE state != 'finished'
		ORDER BY (state != 'queued') DESC, created, id LIMIT 1`).
		Scan(&job.id, &job.user, &job.message, &data, &job.state, &job.hash, &job.started)
	if err != nil {
		return job, 0, err
	}
	var file accompanimentFile
	if err := json.Unmarshal(data, &file); err != nil {
		return job, 0, err
	}
	job.file = file.FileEntry
	return job, file.Mode, nil
}

func (q *accompanimentQueue) change(ctx context.Context, job accompanimentJob, state string) error {
	_, err := q.db.ExecContext(ctx, `UPDATE accompaniment_jobs SET state=?, remote_hash=?, started=? WHERE id=?`,
		state, job.hash, job.started, job.id)
	return err
}

func (app *BotApp) initAccompaniment() {
	if !app.accompanimentEnabled() {
		return
	}
	if err := os.MkdirAll(accompanimentTempRoot, 0755); err != nil {
		utils.WarnWithFormat("[Telegram] 伴奏暂存目录初始化失败")
		return
	}
	purgeAccompanimentStaging(accompanimentTempRoot, time.Now().Add(-musicActionTTL))
	queue, err := openAccompanimentQueue(storage.DefaultDatabasePath)
	if err != nil {
		utils.WarnWithFormat("[Telegram] 伴奏队列初始化失败")
		return
	}
	app.accompaniment.queue = queue
	app.accompaniment.wake = make(chan struct{}, 1)
	app.restoreAccompanimentLibrary()
}

func purgeAccompanimentStaging(root string, cutoff time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := entry.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(path)
		}
	}
}

func (app *BotApp) startAccompanimentWorker() {
	state := &app.accompaniment
	if state.queue == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	state.cancel = cancel
	state.done = make(chan struct{})
	state.libraryCtx = ctx
	state.libraryDone = make(chan struct{})
	go func() {
		defer close(state.libraryDone)
		app.runAccompanimentLibrary(ctx)
	}()
	go func() {
		defer close(state.done)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			state.queueMu.Lock()
			job, mode, err := state.queue.next(ctx)
			state.queueMu.Unlock()
			if err == nil {
				if err := app.processAccompanimentJob(ctx, job, mode); err == nil {
					continue
				}
				if ctx.Err() == nil {
					utils.WarnWithFormat("[Telegram] 无法保存伴奏任务状态")
				}
			} else if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
				utils.WarnWithFormat("[Telegram] 无法读取伴奏队列")
			}
			select {
			case <-ctx.Done():
				return
			case <-state.wake:
			case <-ticker.C:
			}
		}
	}()
}

func (app *BotApp) stopAccompaniment() {
	state := &app.accompaniment
	if state.cancel != nil {
		state.cancel()
		<-state.done
		<-state.libraryDone
	}
	if state.queue != nil {
		_ = state.queue.db.Close()
	}
}

var errAccompanimentDeliveryUncertain = errors.New("accompaniment delivery status unknown")

func (app *BotApp) processAccompanimentJob(ctx context.Context, job accompanimentJob, mode int) error {
	queue := app.accompaniment.queue
	var result error
	switch job.state {
	case "submitting":
		result = mvsep.ErrSubmit
	case "delivering":
		result = errAccompanimentDeliveryUncertain
	case "queued", "polling":
		result = app.runAccompanimentJob(ctx, &job, mode)
	default:
		result = mvsep.ErrResult
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var persistFailure *accompanimentStateError
	if errors.As(result, &persistFailure) {
		return result
	}
	// A completed or ambiguous job must never send audio or upload twice.
	if err := queue.change(ctx, job, "finished"); err != nil {
		return err
	}
	text := accompanimentStatus(result, accompanimentTitle(job.file))
	message := &tb.Message{ID: job.message, Chat: &tb.Chat{ID: job.user}}
	if _, err := app.bot.Edit(message, text, &tb.ReplyMarkup{}); err != nil && ctx.Err() == nil && result != nil {
		_, _ = app.bot.Send(tb.ChatID(job.user), text)
	}
	return nil
}

type accompanimentStateError struct{ error }

type accompanimentService interface {
	Submit(context.Context, string) (string, error)
	Result(context.Context, string) (string, error)
	Download(context.Context, string, io.Writer) error
}

func (app *BotApp) runAccompanimentJob(ctx context.Context, job *accompanimentJob, mode int) error {
	return app.extractQueuedAccompaniment(ctx, job, mode, mvsep.New(app.cfg.Telegram.Accompaniment.APIKey))
}

func (app *BotApp) extractQueuedAccompaniment(ctx context.Context, job *accompanimentJob, mode int, client accompanimentService) error {
	queue := app.accompaniment.queue
	if job.started == 0 {
		job.started = time.Now().Unix()
	}
	deadline := time.Unix(job.started, 0).Add(45 * time.Minute)
	// A persisted start time may have passed while the worker was offline. Give
	// a resumed job a fresh bounded window instead of branding it as an invalid
	// source file immediately after restart.
	if time.Now().After(deadline) {
		deadline = time.Now().Add(45 * time.Minute)
	}
	workCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	dir, err := os.MkdirTemp(accompanimentTempRoot, "job-"+job.id+"-")
	if err != nil {
		return mvsep.ErrSource
	}
	keepOutput := false
	defer func() {
		if !keepOutput {
			_ = os.RemoveAll(dir)
		}
	}()
	if job.hash == "" {
		if app.cfg.Tidy == nil || app.cfg.Tidy.Mode != mode {
			return mvsep.ErrSource
		}
		source, err := web.CurrentLibraryAudioPathContext(workCtx, app.cfg, job.file)
		if err != nil {
			return mvsep.ErrSource
		}
		if mode == 2 {
			f, cleanup, err := web.MaterializeLibraryAudio(workCtx, app.cfg, job.file)
			if err != nil {
				return mvsep.ErrSource
			}
			defer cleanup()
			source = f
		}
		if err := queue.change(ctx, *job, "submitting"); err != nil {
			return &accompanimentStateError{err}
		}
		hash, err := client.Submit(workCtx, source)
		if err != nil {
			return err
		}
		job.hash = hash
		// Save the returned ID even if shutdown arrived just after submission.
		saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
		defer stop()
		if err := queue.change(saveCtx, *job, "polling"); err != nil {
			return &accompanimentStateError{err}
		}
	}
	message := &tb.Message{ID: job.message, Chat: &tb.Chat{ID: job.user}}
	_, _ = app.bot.Edit(message, "《"+accompanimentTitle(job.file)+"》正在等待 MVSep 分离。完成后会在私聊发送伴奏。", &tb.ReplyMarkup{})
	result, err := waitAccompaniment(workCtx, client, job.hash)
	if err != nil {
		return err
	}
	output := filepath.Join(dir, "accompaniment.mp3")
	f, err := os.Create(output)
	if err != nil {
		return mvsep.ErrResult
	}
	err = client.Download(workCtx, result, f)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return mvsep.ErrResult
	}
	if err := workCtx.Err(); err != nil {
		return err
	}
	if err := queue.change(ctx, *job, "delivering"); err != nil {
		return &accompanimentStateError{err}
	}
	audioFile, err := os.Open(output)
	if err != nil {
		return mvsep.ErrResult
	}
	defer audioFile.Close()
	// Close the reader on shutdown so an in-flight Telegram upload can stop.
	stop := context.AfterFunc(workCtx, func() { _ = audioFile.Close() })
	defer stop()
	audio := &tb.Audio{File: tb.FromReader(audioFile), FileName: "accompaniment.mp3",
		Title: accompanimentTitle(job.file) + "（伴奏）", Performer: job.file.Artist}
	_, err = app.bot.Send(tb.ChatID(job.user), audio)
	if err != nil {
		return errAccompanimentDeliveryUncertain
	}
	keepOutput = true
	app.notifyAccompanimentReady(*job, output)
	return nil
}

func (app *BotApp) notifyAccompanimentReady(job accompanimentJob, localPath string) {
	if app.cfg == nil || app.cfg.Tidy == nil || app.cfg.Telegram == nil || app.bot == nil {
		return
	}
	song := &music.SongInfo{
		SongName:    accompanimentTitle(job.file) + "（伴奏）",
		SongArtists: job.file.Artist,
		SongAlbum:   job.file.Album,
		FileExt:     "mp3",
		MusicSize:   accompanimentFileSize(localPath),
		SourceURL:   job.file.Path,
		MusicPath:   localPath,
		Tidy:        processor.DetermineTidyType(app.cfg),
	}
	token, markup := app.accompanimentActionMarkup(song, job.file.Path)
	if token == "" || markup == nil {
		return
	}
	text := "🎼 <b>" + utils.EscapeHTML(utils.TruncateString(accompanimentTitle(job.file), 80)) +
		"（伴奏）已提取</b>\n\n🎵 可直接播放上方音频，也可以删除临时文件或入库到曲库。"
	message, err := app.bot.Send(tb.ChatID(job.user), text, tb.ModeHTML, markup)
	if err != nil {
		utils.WarnWithFormat("[Telegram] 伴奏操作卡发送失败")
		return
	}
	action, _ := app.getMusicAction(token)
	action.userID, action.chatID = job.user, job.user
	action.origin = message
	action.markup = cloneMusicActionMarkup(markup)
	action.localPath = localPath
	app.storeMusicAction(token, action)
	app.setMusicActionMessages([]string{token}, message, markup, job.user, job.user)
}

func accompanimentFileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func waitAccompaniment(ctx context.Context, client accompanimentService, hash string) (string, error) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		result, err := client.Result(ctx, hash)
		if result != "" || err != nil {
			return result, err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func accompanimentStatus(err error, title string) string {
	switch {
	case err == nil:
		return "《" + title + "》的伴奏已发送。"
	case errors.Is(err, mvsep.ErrPremium):
		return "MVSep 账户允许使用付费积分。请关闭积分消费，再重新提交。"
	case errors.Is(err, mvsep.ErrAccount):
		return "无法确认 MVSep 免费设置，请检查 API token 和账户设置。"
	case errors.Is(err, mvsep.ErrQuota):
		return "MVSep 免费额度或队列暂不可用。额度重置或队列空闲后可以重试。"
	case errors.Is(err, mvsep.ErrSource):
		return "无法读取选中的歌曲版本，或文件超过 MVSep 免费档的 100 MB、10 分钟上限。"
	case errors.Is(err, context.DeadlineExceeded):
		return "等待 MVSep 超时。请先到 MVSep 查看队列，再决定是否重新提交。"
	case errors.Is(err, mvsep.ErrSubmit):
		return "未收到 MVSep 的提交确认。请先到 MVSep 查看队列，再决定是否重新提交。"
	case errors.Is(err, errAccompanimentDeliveryUncertain):
		return "无法确认 Telegram 是否发出了伴奏。请检查当前私聊，或到 MVSep 查看结果。"
	default:
		return "暂时无法取得伴奏，可到 MVSep 账户查看处理结果。"
	}
}
