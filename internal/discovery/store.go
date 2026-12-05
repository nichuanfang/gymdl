package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nichuanfang/gymdl/internal/storage"
)

type Store struct{ db *sql.DB }

func Open(path string) (*Store, error) {
	db, err := storage.Open(path)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS discovery_bindings(user_id INTEGER NOT NULL,chat_id INTEGER NOT NULL,platform TEXT NOT NULL,account TEXT NOT NULL,paused INTEGER NOT NULL DEFAULT 0,paused_by_user INTEGER NOT NULL DEFAULT 0,last_sync INTEGER NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',PRIMARY KEY(user_id,platform));
 CREATE TABLE IF NOT EXISTS discovery_favorites(user_id INTEGER NOT NULL,platform TEXT NOT NULL,account TEXT NOT NULL,track_id TEXT NOT NULL,track_json TEXT NOT NULL,active INTEGER NOT NULL DEFAULT 1,PRIMARY KEY(user_id,platform,account,track_id));
 CREATE TABLE IF NOT EXISTS discovery_jobs(id TEXT PRIMARY KEY,user_id INTEGER NOT NULL,chat_id INTEGER NOT NULL,identity TEXT NOT NULL,track_json TEXT NOT NULL,state TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,next_run INTEGER NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',updated INTEGER NOT NULL,result TEXT NOT NULL DEFAULT '',source_platform TEXT NOT NULL DEFAULT '',source_account TEXT NOT NULL DEFAULT '',notified INTEGER NOT NULL DEFAULT 0,stored_file_json TEXT NOT NULL DEFAULT 'null',UNIQUE(user_id,identity));
 CREATE INDEX IF NOT EXISTS discovery_job_ready ON discovery_jobs(state,next_run);
 CREATE TABLE IF NOT EXISTS discovery_preferences(user_id INTEGER NOT NULL,identity TEXT NOT NULL,shown INTEGER NOT NULL DEFAULT 0,dismissed INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(user_id,identity));
 CREATE INDEX IF NOT EXISTS discovery_preference_user ON discovery_preferences(user_id,dismissed,shown);
 CREATE TABLE IF NOT EXISTS discovery_cards(token TEXT PRIMARY KEY,user_id INTEGER NOT NULL,chat_id INTEGER NOT NULL,payload TEXT NOT NULL,expires INTEGER NOT NULL);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err = s.ensureBindingPauseColumn(); err != nil {
		db.Close()
		return nil, err
	}
	exists, err := s.hasColumn("discovery_jobs", "stored_file_json")
	if err == nil && !exists {
		_, err = db.Exec(`ALTER TABLE discovery_jobs ADD COLUMN stored_file_json TEXT NOT NULL DEFAULT 'null'`)
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("prepare stored discovery file metadata: %w", err)
	}
	if err = s.ensureTastePool(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// ensureBindingPauseColumn upgrades older databases in place. It is idempotent
// and repairs rows from the older boolean-only pause state.
func (s *Store) ensureBindingPauseColumn() error {
	exists, err := s.hasColumn("discovery_bindings", "paused_by_user")
	if err != nil {
		return fmt.Errorf("inspect discovery binding pause state: %w", err)
	}
	if !exists {
		if _, err = s.db.Exec(`ALTER TABLE discovery_bindings ADD COLUMN paused_by_user INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add discovery binding pause state: %w", err)
		}
	}
	if _, err = s.db.Exec(`UPDATE discovery_bindings
SET paused_by_user=CASE WHEN paused=1 AND paused_by_user=0 AND trim(last_error)='' THEN 1 ELSE paused_by_user END,
    paused=CASE WHEN paused=1 AND paused_by_user=0 AND trim(last_error)<>'' THEN 0 ELSE paused END
WHERE paused=1 AND paused_by_user=0`); err != nil {
		return fmt.Errorf("migrate discovery binding pause state: %w", err)
	}
	return nil
}

func (s *Store) hasColumn(table, column string) (bool, error) {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) Close() error { return s.db.Close() }
func token() string           { return uuid.NewString()[:8] + uuid.NewString()[:8] }
func (s *Store) Bindings(ctx context.Context, user int64) ([]Binding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id,chat_id,platform,account,paused,paused_by_user,last_sync,last_error FROM discovery_bindings WHERE (?=0 OR user_id=?) ORDER BY platform`, user, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		var b Binding
		if err = rows.Scan(&b.User, &b.Chat, &b.Platform, &b.Account, &b.Paused, &b.PausedByUser, &b.LastSync, &b.Error); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func validSnapshot(s Snapshot) error {
	if !s.Complete || s.Account == "" || (s.Platform != "netease" && s.Platform != "qq" && s.Platform != "youtube") {
		return fmt.Errorf("收藏快照不完整，未更新基线")
	}
	ids := map[string]bool{}
	for _, t := range s.Tracks {
		if t.ID == "" || t.Platform != s.Platform || ids[t.ID] {
			return fmt.Errorf("收藏分页重复或歌曲身份缺失，未更新基线")
		}
		ids[t.ID] = true
	}
	return nil
}

// Apply atomically records the whole snapshot and queues only new favourites.
// Rebinding is explicit and makes a new baseline; it never imports the backlog.
// The returned tracks are only the favorites newly queued by this call.
func (s *Store) Apply(ctx context.Context, user, chat int64, snap Snapshot, bind bool) (int, []Track, error) {
	if err := validSnapshot(snap); err != nil {
		return 0, nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	var account string
	var paused, pausedByUser bool
	err = tx.QueryRowContext(ctx, `SELECT account,paused,paused_by_user FROM discovery_bindings WHERE user_id=? AND platform=?`, user, snap.Platform).Scan(&account, &paused, &pausedByUser)
	if !bind {
		if err != nil {
			return 0, nil, fmt.Errorf("请先绑定收藏账号")
		}
		if paused || pausedByUser {
			return 0, nil, fmt.Errorf("该来源已暂停")
		}
		if account != snap.Account {
			return 0, nil, fmt.Errorf("收藏账号已变化，请重新预览并绑定；原基线保留")
		}
	}
	known := map[string]bool{}
	if !bind {
		rows, e := tx.QueryContext(ctx, `SELECT track_id FROM discovery_favorites WHERE user_id=? AND platform=? AND account=? AND active=1`, user, snap.Platform, snap.Account)
		if e != nil {
			return 0, nil, e
		}
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return 0, nil, e
			}
			known[id] = true
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return 0, nil, e
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE discovery_favorites SET active=0 WHERE user_id=? AND platform=? AND account=?`, user, snap.Platform, snap.Account); err != nil {
		return 0, nil, err
	}
	count := 0
	var fresh []Track
	now := time.Now().Unix()
	for _, t := range snap.Tracks {
		if !t.Verified {
			var previous string
			if e := tx.QueryRowContext(ctx, `SELECT track_json FROM discovery_favorites WHERE user_id=? AND platform=? AND account=? AND track_id=?`, user, snap.Platform, snap.Account, t.ID).Scan(&previous); e == nil {
				var old Track
				if json.Unmarshal([]byte(previous), &old) == nil && (old.Verified || old.NonMusic) {
					t = old
				}
			}
		}
		t.Favorite = true
		t.CardAction = ""
		t.IngestID = ""
		t.IngestNote = ""
		data, e := json.Marshal(t)
		if e != nil {
			return 0, nil, e
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO discovery_favorites(user_id,platform,account,track_id,track_json,active) VALUES(?,?,?,?,?,1) ON CONFLICT(user_id,platform,account,track_id) DO UPDATE SET track_json=excluded.track_json,active=1`, user, snap.Platform, snap.Account, t.ID, string(data)); err != nil {
			return 0, nil, err
		}
		if !bind && !known[t.ID] {
			queued := t
			queued.InlineResult = true
			raw, e := json.Marshal(queued)
			if e != nil {
				return 0, nil, e
			}
			e = enqueueFavoriteTx(ctx, tx, user, chat, queued, raw, now, snap.Account).Scan(&t.IngestID)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return 0, nil, e
			}
			if e == nil {
				count++
				fresh = append(fresh, t)
			}
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO discovery_bindings(user_id,chat_id,platform,account,paused,paused_by_user,last_sync,last_error) VALUES(?,?,?,?,0,0,?,'') ON CONFLICT(user_id,platform) DO UPDATE SET chat_id=excluded.chat_id,account=excluded.account,paused=0,paused_by_user=0,last_sync=excluded.last_sync,last_error=''`, user, chat, snap.Platform, snap.Account, now)
	if err != nil {
		return 0, nil, err
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, err
	}
	return count, fresh, nil
}

func enqueueFavoriteTx(ctx context.Context, tx *sql.Tx, user, chat int64, t Track, data []byte, now int64, account string) *sql.Row {
	// A song that already finished can be liked again. Other jobs stay as they are.
	return tx.QueryRowContext(ctx, `INSERT INTO discovery_jobs(id,user_id,chat_id,identity,track_json,state,updated,source_platform,source_account) VALUES(?,?,?,?,?,'queued',?,?,?) ON CONFLICT(user_id,identity) DO UPDATE SET chat_id=excluded.chat_id,track_json=excluded.track_json,state='queued',attempts=0,next_run=0,last_error='',updated=excluded.updated,result='',source_platform=excluded.source_platform,source_account=excluded.source_account,notified=0,stored_file_json='null' WHERE discovery_jobs.state='completed' RETURNING id`, token(), user, chat, Identity(t), string(data), now, t.Platform, account)
}

func enqueueTx(ctx context.Context, tx *sql.Tx, user, chat int64, t Track, now int64) (sql.Result, error) {
	data, err := json.Marshal(t)
	if err != nil {
		return nil, err
	}
	return tx.ExecContext(ctx, `INSERT INTO discovery_jobs(id,user_id,chat_id,identity,track_json,state,updated,source_platform) VALUES(?,?,?,?,?,'queued',?,?) ON CONFLICT(user_id,identity) DO NOTHING`, token(), user, chat, Identity(t), string(data), now, t.Platform)
}

func (s *Store) Enqueue(ctx context.Context, user, chat int64, t Track) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = enqueueTx(ctx, tx, user, chat, t, time.Now().Unix()); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE discovery_jobs SET source_account='',state=CASE WHEN state IN ('failed','ignored') THEN 'queued' ELSE state END,next_run=0 WHERE user_id=? AND identity=?`, user, Identity(t)); err != nil {
		return "", err
	}
	var id string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM discovery_jobs WHERE user_id=? AND identity=?`, user, Identity(t)).Scan(&id); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (s *Store) Pause(ctx context.Context, user int64, platform string, pause bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE discovery_bindings SET paused=?,paused_by_user=?,last_error='' WHERE user_id=? AND platform=?`, pause, pause, user, platform)
	return err
}

// SourceError records a read failure without changing a user's pause choice.
// The bool return reports whether the message changed.
func (s *Store) SourceError(ctx context.Context, b Binding, message string) (bool, error) {
	var old string
	if err := s.db.QueryRowContext(ctx, `SELECT last_error FROM discovery_bindings WHERE user_id=? AND platform=?`, b.User, b.Platform).Scan(&old); err != nil {
		return false, err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE discovery_bindings SET last_error=? WHERE user_id=? AND platform=?`, message, b.User, b.Platform)
	return old != message, err
}

func (s *Store) ActiveFavoriteTracks(ctx context.Context, user int64, platform, account string) (map[string]Track, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT track_id, track_json FROM discovery_favorites WHERE user_id=? AND platform=? AND account=? AND active=1`, user, platform, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Track{}
	for rows.Next() {
		var id, raw string
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var track Track
		if err = json.Unmarshal([]byte(raw), &track); err != nil {
			return nil, err
		}
		if track.ID == "" {
			track.ID = id
		}
		out[id] = track
	}
	return out, rows.Err()
}

func (s *Store) isActiveFavorite(ctx context.Context, user int64, track Track) (bool, error) {
	var active bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM discovery_favorites f JOIN discovery_bindings b
		ON f.user_id=b.user_id AND f.platform=b.platform AND f.account=b.account
		WHERE f.user_id=? AND f.platform=? AND f.track_id=? AND f.active=1
	)`, user, track.Platform, track.ID).Scan(&active)
	return active, err
}

func (s *Store) Favorites(ctx context.Context, user int64) ([]Track, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.track_json,f.active FROM discovery_favorites f JOIN discovery_bindings b ON f.user_id=b.user_id AND f.platform=b.platform AND f.account=b.account WHERE f.user_id=?`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tracks []Track
	for rows.Next() {
		var raw string
		var active bool
		if err = rows.Scan(&raw, &active); err != nil {
			return nil, err
		}
		var t Track
		if err = json.Unmarshal([]byte(raw), &t); err != nil {
			return nil, err
		}
		t.Favorite = active
		tracks = append(tracks, t)
	}
	return tracks, rows.Err()
}

const (
	ExcludedDismissed = "dismissed"
	ExcludedShown     = "shown"
	ExcludedPending   = "pending"
	ExcludedQueued    = "queued"
	ExcludedOther     = "other"
)

// Exclusions keeps the reason a song is hidden. The old boolean-only view made
// a short batch look like a failed search instead of "already seen".
func (s *Store) Exclusions(ctx context.Context, user int64) (map[string]string, error) {
	return s.exclusions(ctx, user, false)
}

func (s *Store) exclusions(ctx context.Context, user int64, hidePending bool) (map[string]string, error) {
	exclusions, _, err := s.exclusionsWithShown(ctx, user, hidePending, true)
	return exclusions, err
}

func shownCutoff(now time.Time) int64 {
	return now.Add(-30 * 24 * time.Hour).Unix()
}

// exclusionsWithShown returns the same hard exclusions used by recommendations
// and the last time each identity was shown. Exposure is ordering metadata:
// unseen tracks go first, then least recently shown tracks.
func (s *Store) exclusionsWithShown(ctx context.Context, user int64, hidePending, includeShown bool) (map[string]string, map[string]int64, error) {
	out := map[string]string{}
	shownAt := map[string]int64{}
	cutoff := shownCutoff(time.Now())
	rows, err := s.db.QueryContext(ctx, `SELECT identity,dismissed,shown FROM discovery_preferences WHERE user_id=?`, user)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var identity string
		var dismissed bool
		var shown int64
		if err = rows.Scan(&identity, &dismissed, &shown); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if shown > 0 {
			shownAt[identity] = shown
		}
		switch {
		case dismissed:
			out[identity] = ExcludedDismissed
		case includeShown && shown > cutoff:
			out[identity] = ExcludedShown
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()
	// Live previews can still show songs after a NAS outage. The bot's
	// candidate pool and taste recommendation skip songs awaiting upload or
	// confirmation while their existing jobs remain actionable.
	jobs, err := s.db.QueryContext(ctx, `SELECT identity,state FROM discovery_jobs WHERE user_id=? AND
		(state IN ('queued','running','completed','owned','ignored') OR (? AND state IN ('pending_upload','needs_confirmation')))`, user, hidePending)
	if err != nil {
		return nil, nil, err
	}
	defer jobs.Close()
	for jobs.Next() {
		var identity, state string
		if err = jobs.Scan(&identity, &state); err != nil {
			return nil, nil, err
		}
		reason := ExcludedQueued
		switch state {
		case PendingUpload, NeedsConfirmation:
			reason = ExcludedPending
		case Ignored:
			reason = ExcludedDismissed
		}
		// A service row can map to the same preferred title as a user's
		// dismissal. Keep the more specific permanent decision in that case.
		if existing, exists := out[identity]; !exists || reason == ExcludedPending || (reason == ExcludedDismissed && existing != ExcludedDismissed) {
			out[identity] = reason
		}
	}
	if err := jobs.Err(); err != nil {
		return nil, nil, err
	}
	return out, shownAt, nil
}

func (s *Store) Excluded(ctx context.Context, user int64) (map[string]bool, error) {
	reasons, err := s.Exclusions(ctx, user)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(reasons))
	for key := range reasons {
		out[key] = true
	}
	return out, nil
}

func (s *Store) Preference(ctx context.Context, user int64, t Track, dismiss bool) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO discovery_preferences(user_id,identity,shown,dismissed) VALUES(?,?,?,?) ON CONFLICT(user_id,identity) DO UPDATE SET shown=excluded.shown,dismissed=MAX(dismissed,excluded.dismissed)`, user, Identity(t), time.Now().Unix(), dismiss)
	return err
}

// RestorePreference clears a permanent dismissal and the short display window
// so a song can be offered again. It intentionally does not delete queue jobs.
func (s *Store) RestorePreference(ctx context.Context, user int64, t Track) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM discovery_preferences WHERE user_id=? AND identity=?`, user, Identity(t))
	return err
}

// JobCounts returns state counts without the 100-row display limit.
func (s *Store) JobCounts(ctx context.Context, user int64) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT state,COUNT(*) FROM discovery_jobs WHERE (?=0 OR user_id=?) GROUP BY state`, user, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var state string
		var count int
		if err = rows.Scan(&state, &count); err != nil {
			return nil, err
		}
		out[state] = count
	}
	return out, rows.Err()
}

func (s *Store) SaveCard(ctx context.Context, c Card) (Card, error) {
	c.Token = token()
	c.Expires = time.Now().Add(30 * time.Minute).Unix()
	if c.Managed {
		c.Expires = time.Now().Add(7 * 24 * time.Hour).Unix()
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO discovery_cards VALUES(?,?,?,?,?)`, c.Token, c.User, c.Chat, string(raw), c.Expires)
	if err != nil {
		return c, err
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM discovery_cards WHERE expires<?`, time.Now().Add(-24*time.Hour).Unix())
	return c, nil
}

func (s *Store) ReplaceCard(ctx context.Context, c Card) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE discovery_cards SET payload=? WHERE token=? AND user_id=? AND chat_id=? AND expires>?`, string(raw), c.Token, c.User, c.Chat, time.Now().Unix())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("按钮已过期或不属于当前会话，请重新发送指令")
	}
	return nil
}

func (s *Store) Card(ctx context.Context, tok string, user, chat int64) (Card, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM discovery_cards WHERE token=? AND user_id=? AND chat_id=? AND expires>?`, tok, user, chat, time.Now().Unix()).Scan(&raw)
	if err != nil {
		return Card{}, fmt.Errorf("按钮已过期或不属于当前会话，请重新发送指令")
	}
	var c Card
	err = json.Unmarshal([]byte(raw), &c)
	return c, err
}

func (s *Store) FavoriteBatchOverview(ctx context.Context, user, chat int64, messageID int) (Card, error) {
	var payload string
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM discovery_cards
		WHERE user_id=? AND chat_id=? AND expires>? AND json_extract(payload,'$.message_id')=?
		AND json_extract(payload,'$.view')='overview' AND json_extract(payload,'$.Kind')=?
		ORDER BY rowid DESC LIMIT 1`, user, chat, time.Now().Unix(), messageID, FavoriteBatchKind).Scan(&payload)
	if err != nil {
		return Card{}, err
	}
	var card Card
	err = json.Unmarshal([]byte(payload), &card)
	return card, err
}

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var raw, stored string
	err := row.Scan(&j.ID, &j.User, &j.Chat, &raw, &j.State, &j.Attempts, &j.Next, &j.Error, &j.Updated, &j.Result, &stored, &j.SourceAccount)
	if err != nil {
		return j, err
	}
	if err = json.Unmarshal([]byte(raw), &j.Track); err != nil {
		return j, err
	}
	return j, json.Unmarshal([]byte(stored), &j.File)
}

const jobColumns = `id,user_id,chat_id,track_json,state,attempts,next_run,last_error,updated,result,stored_file_json,source_account`

func (s *Store) Job(ctx context.Context, id string) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM discovery_jobs WHERE id=?`, id))
}

// ChangedSongCards finds persisted cards that need to be repainted, including
// after a restart. Closed views never compete with their replacement message.
func (s *Store) ChangedSongCards(ctx context.Context) ([]Card, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT payload FROM discovery_cards AS c
		WHERE expires>? AND json_extract(payload,'$.managed')=1
		AND json_extract(payload,'$.message_id')>0
		AND COALESCE(json_extract(payload,'$.view'),'') NOT IN ('closed','overview')
		AND (json_extract(payload,'$.dirty')=1 OR EXISTS (
			SELECT 1 FROM json_each(c.payload,'$.Tracks') AS t
			LEFT JOIN discovery_jobs AS j ON j.id=json_extract(t.value,'$.ingest_id') AND j.user_id=c.user_id AND j.chat_id=c.chat_id
			WHERE json_extract(t.value,'$.ingest_id') IS NOT NULL
			AND (j.id IS NULL OR j.state!=COALESCE(json_extract(t.value,'$.card_action'),'') OR j.updated!=COALESCE(json_extract(t.value,'$.ingest_updated'),0))
		))`, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cards []Card
	for rows.Next() {
		var payload string
		var card Card
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(payload), &card); err != nil {
			return nil, err
		}
		cards = append(cards, card)
	}
	return cards, rows.Err()
}

func (s *Store) RecoverSongCardSearches(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE discovery_cards
		SET payload=json_set(payload,'$.searching',json('false'),'$.dirty',json('true'),'$.notice','')
		WHERE expires>? AND json_extract(payload,'$.searching')=1`,
		time.Now().Unix())
	return err
}

func (s *Store) Jobs(ctx context.Context, user int64, unnotified bool) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM discovery_jobs WHERE (?=0 OR user_id=?) AND (?=0 OR (notified=0 AND state NOT IN ('queued','running'))) ORDER BY updated DESC LIMIT 100`, user, user, unnotified)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, e := scanJob(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// FailedJobs reads failure rows directly, so the failure detail view is not
// limited to the newest 100 jobs that the card overview happens to load.
func (s *Store) FailedJobs(ctx context.Context, user int64, offset, limit int) ([]Job, int, error) {
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM discovery_jobs WHERE user_id=? AND state='failed'`, user).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM discovery_jobs WHERE user_id=? AND state='failed' ORDER BY updated DESC,id LIMIT ? OFFSET ?`, user, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]Job, 0, limit)
	for rows.Next() {
		j, e := scanJob(rows)
		if e != nil {
			return nil, 0, e
		}
		out = append(out, j)
	}
	return out, total, rows.Err()
}

// ReviewJobs paginates actionable queue rows independently of the card overview.
func (s *Store) ReviewJobs(ctx context.Context, user int64, state, platform, query string, offset, limit int) ([]Job, int, error) {
	if user <= 0 || (state != Failed && state != NeedsConfirmation) {
		return nil, 0, errors.New("invalid review queue scope")
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	query = strings.TrimSpace(query)
	const filter = ` FROM discovery_jobs WHERE user_id=? AND state=?
 AND (?='' OR json_extract(track_json,'$.platform')=?)
 AND (?='' OR instr(lower(COALESCE(json_extract(track_json,'$.title'),'') || ' ' || COALESCE(json_extract(track_json,'$.artist'),'') || ' ' || last_error),lower(?))>0)`
	args := []any{user, state, platform, platform, query, query}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+filter, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+filter+` ORDER BY updated DESC,id LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	jobs := make([]Job, 0, limit)
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, 0, err
		}
		jobs = append(jobs, job)
	}
	return jobs, total, rows.Err()
}

func (s *Store) Claim(ctx context.Context, allowAuto bool) (Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM discovery_jobs j WHERE state='queued' AND next_run<=? AND (source_account='' OR (? AND EXISTS(SELECT 1 FROM discovery_bindings b WHERE b.user_id=j.user_id AND b.platform=j.source_platform AND b.account=j.source_account AND b.paused=0))) ORDER BY updated LIMIT 1`, time.Now().Unix(), allowAuto))
	if err != nil {
		return j, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE discovery_jobs SET state='running',attempts=attempts+1,updated=?,notified=0 WHERE id=?`, time.Now().Unix(), j.ID)
	if err != nil {
		return j, err
	}
	j.Attempts++
	j.State = Running
	return j, tx.Commit()
}

func (s *Store) Finish(ctx context.Context, j Job, state, message, result string, next int64) error {
	data, err := json.Marshal(j.Track)
	if err != nil {
		return err
	}
	stored, err := json.Marshal(j.File)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE discovery_jobs SET track_json=?,state=?,last_error=?,result=?,next_run=?,updated=?,notified=0,stored_file_json=? WHERE id=?`, string(data), state, message, result, next, time.Now().Unix(), string(stored), j.ID)
	return err
}

func (s *Store) completePending(ctx context.Context, j Job) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE discovery_jobs SET state='completed',last_error='',next_run=0,updated=?,notified=0
		WHERE id=? AND state='pending_upload' AND updated=?`, time.Now().Unix(), j.ID, j.Updated)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s *Store) Recover(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE discovery_jobs SET state='queued',next_run=0 WHERE state='running'`)
	return err
}

func (s *Store) Retry(ctx context.Context, user int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE discovery_jobs SET state='queued',attempts=0,next_run=0,last_error='',notified=0,source_account='' WHERE user_id=? AND state='failed'`, user)
	return err
}

// RetryJob requeues one failed job. The state predicate makes repeated taps
// harmless and prevents a stale card from overwriting a newer job state.
func (s *Store) RetryJob(ctx context.Context, id string, user int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE discovery_jobs SET state='queued',attempts=0,next_run=0,last_error='',notified=0,source_account='' WHERE id=? AND user_id=? AND state='failed'`, id, user)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RetryJobWithSource requeues a failed job only if it still matches the
// source and state seen before the alternate lookup.
func (s *Store) RetryJobWithSource(ctx context.Context, job Job, alternate Track) (bool, error) {
	original, err := json.Marshal(job.Track)
	if err != nil {
		return false, err
	}
	alternate.SourceCard = job.Track.SourceCard
	alternate.TasteRecommended = job.Track.TasteRecommended
	alternate.InlineResult = job.Track.InlineResult
	payload, err := json.Marshal(alternate)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE discovery_jobs
		SET track_json=?,state='queued',attempts=0,next_run=0,last_error='',result='',notified=0,source_account='',updated=?,stored_file_json='null'
		WHERE id=? AND user_id=? AND chat_id=? AND state='failed' AND updated=? AND attempts=? AND track_json=?`,
		string(payload), time.Now().Unix(), job.ID, job.User, job.Chat, job.Updated, job.Attempts, string(original))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// QueuedJobID returns the still-queued import for this recording, or "" when
// none is waiting. A running or finished row is not cancellable from the
// fresh-favorite card.
func (s *Store) QueuedJobID(ctx context.Context, user int64, identity string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM discovery_jobs WHERE user_id=? AND identity=? AND state=?`, user, identity, Queued).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// CancelQueued removes a job only while it is still queued. A worker that has
// already claimed it, or a finished row, is left untouched.
func (s *Store) CancelQueued(ctx context.Context, id string, user int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM discovery_jobs WHERE id=? AND user_id=? AND state=?`, id, user, Queued)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DismissFailedJob records an explicit user decision for one failed song.
// Favorites polling and rediscover both already exclude ignored jobs.
func (s *Store) DismissFailedJob(ctx context.Context, id string, user int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE discovery_jobs SET state='ignored',last_error='',notified=1,updated=? WHERE id=? AND user_id=? AND state='failed'`, time.Now().Unix(), id, user)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) NotifyDone(ctx context.Context, id string, updated int64, state string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE discovery_jobs SET notified=1 WHERE id=? AND updated=? AND state=?`, id, updated, state)
	return err
}

func (s *Store) ResolveJob(ctx context.Context, id string, user int64, accept bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	if err = tx.QueryRowContext(ctx, `SELECT track_json FROM discovery_jobs WHERE id=? AND user_id=? AND state='needs_confirmation'`, id, user).Scan(&raw); err != nil {
		return errors.New("此待确认任务已处理或不存在")
	}
	var t Track
	if err = json.Unmarshal([]byte(raw), &t); err != nil {
		return err
	}
	t.Approved = accept
	data, _ := json.Marshal(t)
	state := Ignored
	if accept {
		state = Queued
	}
	_, err = tx.ExecContext(ctx, `UPDATE discovery_jobs SET track_json=?,state=?,attempts=0,next_run=0,last_error='',notified=0,source_account='' WHERE id=? AND user_id=?`, string(data), state, id, user)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// TakeCard makes a baseline confirmation single-use, including across restarts.
func (s *Store) TakeCard(ctx context.Context, tok string, user, chat int64) (Card, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `DELETE FROM discovery_cards WHERE token=? AND user_id=? AND chat_id=? AND expires>? RETURNING payload`, tok, user, chat, time.Now().Unix()).Scan(&raw)
	if err != nil {
		return Card{}, fmt.Errorf("确认已处理或过期，请重新预览")
	}
	var c Card
	err = json.Unmarshal([]byte(raw), &c)
	return c, err
}

func (s *Store) AdoptIdentity(ctx context.Context, j Job) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var other string
	err = tx.QueryRowContext(ctx, `SELECT id FROM discovery_jobs WHERE user_id=? AND identity=?`, j.User, Identity(j.Track)).Scan(&other)
	if err == nil && other != j.ID {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE discovery_jobs SET identity=? WHERE id=?`, Identity(j.Track), j.ID)
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) RememberFavorite(ctx context.Context, user int64, t Track) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE discovery_favorites SET track_json=? WHERE user_id=? AND platform=? AND track_id=?`, string(data), user, t.Platform, t.ID)
	return err
}

func (s *Store) PendingJobs(ctx context.Context, user int64) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM discovery_jobs WHERE (?=0 OR user_id=?) AND state='pending_upload' ORDER BY updated`, user, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		j, e := scanJob(rows)
		if e != nil {
			return nil, e
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// ConfirmationAt returns one needs_confirmation job in oldest-first order.
// index is clamped into range. total is zero when nothing is waiting.
func (s *Store) ConfirmationAt(ctx context.Context, user int64, index int) (Job, int, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM discovery_jobs WHERE user_id=? AND state='needs_confirmation'`, user).Scan(&total); err != nil {
		return Job{}, 0, 0, err
	}
	if total == 0 {
		return Job{}, 0, 0, nil
	}
	if index < 0 {
		index = 0
	}
	if index >= total {
		index = total - 1
	}
	job, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM discovery_jobs WHERE user_id=? AND state='needs_confirmation' ORDER BY updated,id LIMIT 1 OFFSET ?`, user, index))
	if err != nil {
		return Job{}, 0, total, err
	}
	return job, index, total, nil
}
