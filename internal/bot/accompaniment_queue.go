package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/mvsep"
	"github.com/nichuanfang/gymdl/internal/storage"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	"go.senan.xyz/taglib"
	tb "gopkg.in/telebot.v4"
)

type accompanimentQueue struct {
	db *sql.DB
}

func (q *accompanimentQueue) statusCounts(ctx context.Context) (queued, processing, attention int, err error) {
	rows, err := q.db.QueryContext(ctx, `SELECT state, remote_hash, COUNT(*) FROM accompaniment_jobs WHERE state != 'finished' GROUP BY state, remote_hash`)
	if err != nil {
		return 0, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var remoteHash string
		var count int
		if err := rows.Scan(&state, &remoteHash, &count); err != nil {
			return 0, 0, 0, err
		}
		switch {
		case state == "queued":
			queued += count
		case state == "polling" || (state == "submitting" && remoteHash != ""):
			processing += count
		default:
			attention += count
		}
	}
	return queued, processing, attention, rows.Err()
}

type accompanimentJob struct {
	id, state, hash                        string
	user                                   int64
	message                                int
	file                                   web.FileEntry
	started                                int64
	sourceTitle, sourceArtist, sourceAlbum string
	sourceYear                             int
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
	Mode         int    `json:"mode"`
	SourceTitle  string `json:"source_title,omitempty"`
	SourceArtist string `json:"source_artist,omitempty"`
	SourceAlbum  string `json:"source_album,omitempty"`
	SourceYear   int    `json:"source_year,omitempty"`
}

func (q *accompanimentQueue) next(ctx context.Context) (accompanimentJob, int, error) {
	var job accompanimentJob
	var data []byte
	err := q.db.QueryRowContext(ctx, `SELECT id, user_id, message_id, file_json, state, remote_hash, started
		FROM accompaniment_jobs
		WHERE state = 'queued' OR state = 'polling' OR (state = 'submitting' AND remote_hash != '')
		ORDER BY (state != 'queued') DESC, created, id LIMIT 1`).
		Scan(&job.id, &job.user, &job.message, &data, &job.state, &job.hash, &job.started)
	if err != nil {
		return job, 0, err
	}
	file, err := decodeAccompanimentFile(data)
	if err != nil {
		return job, 0, err
	}
	applyAccompanimentFile(&job, file)
	return job, file.Mode, nil
}

func (q *accompanimentQueue) get(ctx context.Context, id string) (accompanimentJob, error) {
	job, data, err := q.scanJob(ctx, `SELECT id, user_id, message_id, file_json, state, remote_hash, started
		FROM accompaniment_jobs WHERE id=?`, id)
	if err != nil {
		return job, err
	}
	file, err := decodeAccompanimentFile(data)
	if err != nil {
		return job, err
	}
	applyAccompanimentFile(&job, file)
	return job, nil
}

func (q *accompanimentQueue) uncertain(ctx context.Context) ([]accompanimentJob, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT id, user_id, message_id, file_json, state, remote_hash, started
		FROM accompaniment_jobs WHERE state='submitting' AND remote_hash='' ORDER BY created, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []accompanimentJob
	for rows.Next() {
		var job accompanimentJob
		var data []byte
		if err := rows.Scan(&job.id, &job.user, &job.message, &data, &job.state, &job.hash, &job.started); err != nil {
			return nil, err
		}
		file, err := decodeAccompanimentFile(data)
		if err != nil {
			return nil, err
		}
		applyAccompanimentFile(&job, file)
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (q *accompanimentQueue) scanJob(ctx context.Context, query string, args ...any) (accompanimentJob, []byte, error) {
	var job accompanimentJob
	var data []byte
	err := q.db.QueryRowContext(ctx, query, args...).Scan(&job.id, &job.user, &job.message, &data, &job.state, &job.hash, &job.started)
	return job, data, err
}

func (q *accompanimentQueue) saveSourceTags(ctx context.Context, job accompanimentJob, mode int) error {
	data, err := json.Marshal(accompanimentFile{
		FileEntry: job.file, Mode: mode,
		SourceTitle: job.sourceTitle, SourceArtist: job.sourceArtist, SourceAlbum: job.sourceAlbum, SourceYear: job.sourceYear,
	})
	if err != nil {
		return err
	}
	_, err = q.db.ExecContext(ctx, `UPDATE accompaniment_jobs SET file_json=? WHERE id=?`, data, job.id)
	return err
}

func decodeAccompanimentFile(data []byte) (accompanimentFile, error) {
	var file accompanimentFile
	err := json.Unmarshal(data, &file)
	return file, err
}

func applyAccompanimentFile(job *accompanimentJob, file accompanimentFile) {
	job.file = file.FileEntry
	job.sourceTitle = file.SourceTitle
	job.sourceArtist = file.SourceArtist
	job.sourceAlbum = file.SourceAlbum
	job.sourceYear = file.SourceYear
}

func (q *accompanimentQueue) change(ctx context.Context, job accompanimentJob, state string) error {
	_, err := q.db.ExecContext(ctx, `UPDATE accompaniment_jobs SET state=?, remote_hash=?, started=? WHERE id=?`,
		state, job.hash, job.started, job.id)
	return err
}

func (app *BotApp) initAccompaniment() {
	enabled := app.accompanimentEnabled()
	if enabled {
		if err := os.MkdirAll(accompanimentTempRoot, 0755); err != nil {
			utils.WarnWithFormat("[Telegram] 伴奏暂存目录初始化失败")
			return
		}
		purgeAccompanimentStaging(accompanimentTempRoot, time.Now().Add(-musicActionTTL))
	}
	if !enabled && !app.libraryIndexEnabled() {
		return
	}
	queue, err := openAccompanimentQueue(storage.DefaultDatabasePath)
	if err != nil {
		utils.WarnWithFormat("[Telegram] 伴奏队列初始化失败")
		return
	}
	if enabled {
		app.accompaniment.queue = queue
		app.accompaniment.wake = make(chan struct{}, 1)
	} else {
		app.accompaniment.libraryDB = queue.db
	}
	app.restoreAccompanimentLibrary()
}

func (app *BotApp) libraryIndexEnabled() bool {
	if app.cfg == nil || app.cfg.Tidy == nil {
		return false
	}
	if app.cfg.Tidy.Mode == 2 {
		return app.cfg.WebDAV != nil && strings.TrimSpace(app.cfg.WebDAV.WebDAVUrl) != ""
	}
	return strings.TrimSpace(app.cfg.Tidy.DistDir) != ""
}

func (app *BotApp) accompanimentLibraryDB() *sql.DB {
	if app.accompaniment.queue != nil {
		return app.accompaniment.queue.db
	}
	return app.accompaniment.libraryDB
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
	if state.queue == nil && state.libraryDB == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	state.cancel = cancel
	state.libraryCtx = ctx
	state.libraryDone = make(chan struct{})
	go func() {
		defer close(state.libraryDone)
		app.runAccompanimentLibrary(ctx)
	}()
	if state.queue == nil || !app.accompanimentEnabled() {
		state.done = make(chan struct{})
		close(state.done)
		return
	}
	state.done = make(chan struct{})
	go func() {
		defer close(state.done)
		client := mvsep.New(app.cfg.Telegram.Accompaniment.APIKey)
		app.replayUncertainAccompaniment(ctx)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			job, mode, err := state.queue.next(ctx)
			if err == nil {
				if err := app.processAccompanimentJob(ctx, job, mode, client); err == nil {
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
	} else if state.libraryDB != nil {
		_ = state.libraryDB.Close()
	}
}

var errAccompanimentDeliveryUncertain = errors.New("accompaniment delivery status unknown")
var errAccompanimentCardUpdate = errors.New("accompaniment completion card update failed")

func (app *BotApp) processAccompanimentJob(ctx context.Context, job accompanimentJob, mode int, client accompanimentService) error {
	queue := app.accompaniment.queue
	var result error
	switch job.state {
	case "submitting":
		if job.hash == "" {
			return app.presentUncertainAccompaniment(ctx, job, mvsep.ErrSubmitUncertain)
		}
		result = app.extractQueuedAccompaniment(ctx, &job, mode, client)
	case "delivering":
		// A legacy job may have already sent an audio message.
		result = errAccompanimentDeliveryUncertain
	case "queued", "polling":
		result = app.extractQueuedAccompaniment(ctx, &job, mode, client)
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
	if accompanimentSubmitUncertain(result) {
		return app.presentUncertainAccompaniment(ctx, job, result)
	}
	// A completed or rejected job must never submit the source twice.
	if err := queue.change(ctx, job, "finished"); err != nil {
		return err
	}
	if result == nil {
		return nil
	}
	app.editAccompanimentFailure(job, result)
	return nil
}

func (app *BotApp) replayUncertainAccompaniment(ctx context.Context) {
	if app.accompaniment.queue == nil {
		return
	}
	jobs, err := app.accompaniment.queue.uncertain(ctx)
	if err != nil || ctx.Err() != nil {
		return
	}
	for _, job := range jobs {
		_ = app.presentUncertainAccompaniment(ctx, job, mvsep.ErrSubmitUncertain)
	}
}

func (app *BotApp) presentUncertainAccompaniment(ctx context.Context, job accompanimentJob, cause error) error {
	if job.state != "submitting" {
		job.hash = ""
		if err := app.accompaniment.queue.change(ctx, job, "submitting"); err != nil {
			return &accompanimentStateError{err}
		}
		job.state = "submitting"
	}
	app.editAccompanimentFailure(job, cause)
	return nil
}

type accompanimentStateError struct{ error }

type accompanimentService interface {
	Submit(context.Context, string) (string, error)
	Result(context.Context, string) (string, error)
	Download(context.Context, string, io.Writer) error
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
		if title, artist, album, year := readAccompanimentSourceTags(source); title != "" || artist != "" || album != "" || year > 0 {
			job.sourceTitle, job.sourceArtist, job.sourceAlbum, job.sourceYear = title, artist, album, year
			if err := queue.saveSourceTags(ctx, *job, mode); err != nil {
				return &accompanimentStateError{err}
			}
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
	_, _ = app.bot.Edit(message, "《"+accompanimentTitle(job.file)+"》正在等待 MVSep 分离。完成后会更新此卡片。", &tb.ReplyMarkup{})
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
	if err := app.updateAccompanimentReady(*job, message, output); err != nil {
		return err
	}
	keepOutput = true
	return nil
}

func (app *BotApp) updateAccompanimentReady(job accompanimentJob, message *tb.Message, localPath string) error {
	title, artist, album := accompanimentMetadata(job)
	song := &music.SongInfo{
		SongName:    accompanimentStoredTitle(title),
		SongArtists: artist,
		SongAlbum:   album,
		Year:        job.sourceYear,
		FileExt:     "mp3",
		MusicSize:   accompanimentFileSize(localPath),
		SourceURL:   job.file.Path,
		MusicPath:   localPath,
		Tidy:        "LOCAL", // The extracted file is staged locally in both library modes.
	}
	token, markup := app.accompanimentActionMarkup(song, job.file.Path)
	if token == "" || markup == nil {
		return mvsep.ErrResult
	}
	text := "🎼 <b>" + utils.EscapeHTML(utils.TruncateString(song.SongName, 80)) +
		"已提取</b>\n\n可点「播放」试听，或将伴奏入库。"
	app.setMusicActionMessages([]string{token}, message, markup, job.user, job.user)
	app.musicActionMu.Lock()
	action := app.musicActions[token]
	action.accompanimentSource = &job.file
	app.musicActions[token] = action
	app.musicActionMu.Unlock()
	if _, err := app.bot.Edit(message, text, tb.ModeHTML, markup); err != nil {
		app.musicActionMu.Lock()
		delete(app.musicActions, token)
		app.musicActionMu.Unlock()
		utils.WarnWithFormat("[Telegram] Could not update the accompaniment completion card")
		return errAccompanimentCardUpdate
	}
	return nil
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

func accompanimentStatus(err error) string {
	switch {
	case errors.Is(err, errAccompanimentCardUpdate):
		return "伴奏已提取，但无法更新操作卡片。你可以到 MVSep 查看结果。"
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
	case errors.Is(err, mvsep.ErrSubmit), errors.Is(err, mvsep.ErrSubmitUncertain):
		return accompanimentSubmitText(err)
	case errors.Is(err, errAccompanimentDeliveryUncertain):
		return "无法确认 Telegram 是否发出了伴奏。请检查当前私聊，或到 MVSep 查看结果。"
	default:
		return "暂时无法取得伴奏，可到 MVSep 账户查看处理结果。"
	}
}

func readAccompanimentSourceTags(path string) (title, artist, album string, year int) {
	tags, err := taglib.ReadTags(path)
	if err != nil {
		return "", "", "", 0
	}
	first := func(key string) string {
		values := tags[key]
		if len(values) == 0 {
			return ""
		}
		return strings.TrimSpace(values[0])
	}
	title = first(taglib.Title)
	if title == filepath.Base(path) {
		title = ""
	}
	return title, first(taglib.Artist), first(taglib.Album), accompanimentYear(first(taglib.Date))
}

func accompanimentYear(raw string) int {
	raw = strings.TrimSpace(raw)
	if len(raw) < 4 {
		return 0
	}
	year, err := strconv.Atoi(raw[:4])
	if err != nil || year < 1000 || year > 9999 {
		return 0
	}
	return year
}

func accompanimentMetadata(job accompanimentJob) (title, artist, album string) {
	title, artist = accompanimentFileIdentity(job.file)
	album = strings.TrimSpace(job.file.Album)
	if value := strings.TrimSpace(job.sourceTitle); value != "" {
		title = value
	}
	if value := strings.TrimSpace(job.sourceArtist); value != "" {
		artist = value
	}
	if value := strings.TrimSpace(job.sourceAlbum); value != "" {
		album = value
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = strings.TrimSpace(accompanimentTitle(job.file))
	}
	return title, strings.TrimSpace(artist), strings.TrimSpace(album)
}

func accompanimentStoredTitle(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "伴奏"
	}
	if strings.HasSuffix(title, "（伴奏）") || strings.HasSuffix(title, "(伴奏)") {
		return title
	}
	return title + "（伴奏）"
}

func accompanimentSubmitUncertain(err error) bool {
	if errors.Is(err, mvsep.ErrSubmitUncertain) {
		return true
	}
	failure := mvsep.SubmitFailure(err)
	return failure != nil && failure.Kind == "uncertain"
}

func accompanimentSubmitText(err error) string {
	if accompanimentSubmitUncertain(err) {
		return "上传时没有收到 MVSep 的任务编号，这首歌可能已经在对方队列里。我不会自动重传，避免重复占用免费额度。如果队列里没有它，再点下面的按钮。"
	}
	text := "MVSep 拒绝了这次提交。"
	if failure := mvsep.SubmitFailure(err); failure != nil && strings.TrimSpace(failure.Message) != "" {
		text += "原因：" + strings.TrimSpace(failure.Message) + "。"
	}
	return text + "可以重新提取这首。"
}

func accompanimentRetryMarkup(jobID, label string) *tb.ReplyMarkup {
	markup := &tb.ReplyMarkup{}
	button := markup.Data(label, accompanimentEndpoint.Unique, "retry", jobID)
	markup.Inline(markup.Row(button))
	return markup
}

func (app *BotApp) editAccompanimentFailure(job accompanimentJob, err error) {
	if app.bot == nil || job.message == 0 || job.user == 0 {
		return
	}
	title, _, _ := accompanimentMetadata(job)
	text := accompanimentStatus(err)
	label := ""
	if errors.Is(err, mvsep.ErrSubmit) || accompanimentSubmitUncertain(err) {
		text = "《" + utils.TruncateString(title, 80) + "》已选中。" + accompanimentSubmitText(err)
		label = "重新提取这首"
		if accompanimentSubmitUncertain(err) {
			label = "确认队列没有，重新提交"
		}
	}
	message := &tb.Message{ID: job.message, Chat: &tb.Chat{ID: job.user}}
	var markup *tb.ReplyMarkup
	if label != "" {
		markup = accompanimentRetryMarkup(job.id, label)
	} else {
		markup = &tb.ReplyMarkup{}
	}
	if _, editErr := app.bot.Edit(message, text, markup); editErr != nil {
		_, _ = app.bot.Send(tb.ChatID(job.user), text, markup)
	}
}
