package musicrag

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nichuanfang/gymdl/internal/musicinfo"
)

const enrichmentVersion = 1

var ErrEvidenceUnavailable = errors.New("歌曲资料渠道暂不可用")
var indexWriteMu sync.Mutex

// Enrichment is a separate evidence overlay. Legacy fields are never rewritten.
type Enrichment struct {
	RetrievedAt int64              `json:"retrieved_at"`
	Version     int                `json:"version"`
	Identity    string             `json:"identity"`
	Sources     []musicinfo.Source `json:"sources"`
	Facts       []musicinfo.Fact   `json:"facts"`
}

type EvidenceLookup func(context.Context, Song) ([]musicinfo.Source, error)
type FactExtractor func(context.Context, Song, []musicinfo.Source) ([]musicinfo.Fact, error)

type EnrichmentStats struct{ Attempted, Enriched, Unverified, Failed, Embedded int }

type enrichmentJob struct {
	Song     Song
	Attempts int
	State    string
}

func (s *Store) ensureEnrichment() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS music_rag_enrichment (
 music_id TEXT PRIMARY KEY, identity TEXT NOT NULL, revision INTEGER NOT NULL DEFAULT 0,
 version INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT '', attempts INTEGER NOT NULL DEFAULT 0,
 next_run INTEGER NOT NULL DEFAULT 0, attempted_at INTEGER NOT NULL DEFAULT 0,
 payload TEXT NOT NULL DEFAULT '{}', staged_payload TEXT NOT NULL DEFAULT '{}', document_hash TEXT NOT NULL DEFAULT '',
 last_error TEXT NOT NULL DEFAULT '', indexed_at INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS music_rag_field_locks (
 music_id TEXT NOT NULL, field TEXT NOT NULL, PRIMARY KEY(music_id,field));
 CREATE INDEX IF NOT EXISTS idx_music_rag_enrichment_due ON music_rag_enrichment(next_run,attempted_at);`)
	return err
}

// IdentityHash binds evidence to the current library recording metadata.
func IdentityHash(song Song) string {
	raw, _ := json.Marshal([]string{song.Title, song.Artist, song.Album, song.Year})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (s *Store) enrichment(ctx context.Context, id string) (Enrichment, int64, string, error) {
	var raw, identity, hash string
	var revision int64
	err := s.db.QueryRowContext(ctx, `SELECT identity,revision,payload,document_hash FROM music_rag_enrichment WHERE music_id=?`, id).Scan(&identity, &revision, &raw, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Enrichment{}, 0, "", nil
	}
	if err != nil {
		return Enrichment{}, 0, "", err
	}
	var result Enrichment
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return result, 0, "", err
	}
	result.Identity = identity
	return result, revision, hash, nil
}

// lockFields must run inside the same transaction as a confirmed field edit.
func lockFields(ctx context.Context, tx *sql.Tx, id string, fields []string) error {
	for _, field := range fields {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO music_rag_field_locks(music_id,field) VALUES(?,?)`, id, field); err != nil {
			return err
		}
	}
	var song Song
	if err := tx.QueryRowContext(ctx, `SELECT title,artist,album,year FROM music_rag WHERE music_id=?`, id).Scan(&song.Title, &song.Artist, &song.Album, &song.Year); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO music_rag_enrichment(music_id,identity,revision,state) VALUES(?,?,1,'pending')
 ON CONFLICT(music_id) DO UPDATE SET revision=revision+1,state='pending',next_run=0,staged_payload='{}'`, id, IdentityHash(song))
	return err
}

// LockFields marks explicit human choices, including an explicit empty value.
func (s *Store) LockFields(ctx context.Context, id string, fields []string) error {
	if !SafeID(id) {
		return errors.New("歌曲 ID 无效")
	}
	indexWriteMu.Lock()
	defer indexWriteMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockFields(ctx, tx, id, fields); err != nil {
		return err
	}
	return tx.Commit()
}

// ManualFields returns only explicit field names and their current values.
func (s *Store) ManualFields(ctx context.Context, song Song) (map[string]string, error) {
	locks, err := s.fieldLocks(ctx, song.MusicID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for key, value := range map[string]string{"genre": song.Genre, "mood": song.Mood, "language": song.Language, "description": song.Description} {
		if locks[key] {
			out[key] = value
		}
	}
	return out, nil
}

func (s *Store) fieldLocks(ctx context.Context, id string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT field FROM music_rag_field_locks WHERE music_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]bool{}
	for rows.Next() {
		var field string
		if err := rows.Scan(&field); err != nil {
			return nil, err
		}
		result[field] = true
	}
	return result, rows.Err()
}

// EffectiveSong adds evidence only into unknown fields. Conflicting legacy and
// manually confirmed values remain authoritative, with provenance kept separate.
func (s *Store) EffectiveSong(ctx context.Context, song Song) (Song, Enrichment, error) {
	e, _, _, err := s.enrichment(ctx, song.MusicID)
	if err != nil {
		return song, e, err
	}
	if e.Identity != IdentityHash(song) {
		return song, Enrichment{}, nil
	}
	locks, err := s.fieldLocks(ctx, song.MusicID)
	if err != nil {
		return song, e, err
	}
	song = overlayFacts(song, e.Facts, locks)
	e.Facts = usableFacts(song, e.Facts, locks)
	return song, e, nil
}

func overlayFacts(song Song, facts []musicinfo.Fact, locks map[string]bool) Song {
	for _, f := range facts {
		if locks[f.Field] || f.Field == "vocals" && locks["language"] {
			continue
		}
		switch f.Field {
		case "genre":
			if strings.TrimSpace(song.Genre) == "" {
				song.Genre = f.Value
			}
		case "mood":
			if strings.TrimSpace(song.Mood) == "" {
				song.Mood = f.Value
			}
		case "language":
			if strings.TrimSpace(song.Language) == "" {
				song.Language = f.Value
			}
		case "description":
			if strings.TrimSpace(song.Description) == "" {
				song.Description = f.Value
			}
		}
	}
	return song
}

func usableFacts(song Song, facts []musicinfo.Fact, locks map[string]bool) []musicinfo.Fact {
	var out []musicinfo.Fact
	for _, f := range facts {
		if locks[f.Field] || f.Field == "vocals" && locks["language"] {
			continue
		}
		existing := ""
		switch f.Field {
		case "genre":
			existing = song.Genre
		case "mood":
			existing = song.Mood
		case "language":
			existing = song.Language
		case "description":
			existing = song.Description
		}
		if existing != "" && existing != f.Value {
			continue
		}
		out = append(out, f)
	}
	return out
}

func enrichedDocument(song Song, e Enrichment) string {
	e.Facts = append([]musicinfo.Fact(nil), e.Facts...)
	sort.Slice(e.Facts, func(i, j int) bool { return e.Facts[i].Field < e.Facts[j].Field })
	text := DocumentText(song, Meta{Genre: song.Genre, Mood: song.Mood, Language: song.Language, Description: song.Description})
	for _, f := range e.Facts {
		if f.Field == "instruments" || f.Field == "vocals" || f.Field == "bpm" {
			text += " " + f.Field + ":" + f.Value
		}
	}
	return text
}

func vectorMetadata(song Song, e Enrichment, text string) map[string]string {
	meta := map[string]string{"id": song.MusicID, "year": song.Year, "title": song.Title, "artist": song.Artist, "genre": song.Genre, "mood": song.Mood, "language": song.Language, "text": text, "provenance": "legacy_unverified"}
	facts := map[string]string{}
	for _, f := range e.Facts {
		facts[f.Field] = f.Value
	}
	if len(facts) > 0 {
		data, _ := json.Marshal(facts)
		meta["verified_fields"] = string(data)
		if vocals := facts["vocals"]; vocals != "" {
			meta["vocals"] = vocals
		}
		meta["provenance"] = "evidence_overlay"
	}
	return meta
}

func (s *Store) enrichmentJobs(ctx context.Context, limit int, now time.Time) ([]enrichmentJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.music_id,m.title,m.artist,m.album,m.year,m.url,m.music_created_at,m.genre,m.mood,m.language,m.description,m.status,m.error_message,coalesce(e.attempts,0),coalesce(e.state,'')
 FROM music_rag m LEFT JOIN music_rag_enrichment e ON e.music_id=m.music_id
 WHERE e.music_id IS NULL OR (e.state!='ready' AND e.next_run<=?) OR (e.version<? AND e.next_run<=?)
 ORDER BY CASE WHEN m.status!=? THEN 0 WHEN e.state='pending' THEN 0 WHEN e.state='failed' THEN 1 ELSE 2 END,
 coalesce(e.attempted_at,0),m.music_id LIMIT ?`, now.Unix(), enrichmentVersion, now.Unix(), StatusReady, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []enrichmentJob
	for rows.Next() {
		var j enrichmentJob
		v := &j.Song
		if err := rows.Scan(&v.MusicID, &v.Title, &v.Artist, &v.Album, &v.Year, &v.URL, &v.CreatedAt, &v.Genre, &v.Mood, &v.Language, &v.Description, &v.Status, &v.Error, &j.Attempts, &j.State); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func retryDelay(attempt int) time.Duration {
	switch attempt {
	case 0:
		return 30 * time.Minute
	case 1:
		return 2 * time.Hour
	case 2:
		return 12 * time.Hour
	default:
		return 24 * time.Hour
	}
}

func (s *Store) finishAttempt(ctx context.Context, song Song, revision int64, state string, attempts int, next time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO music_rag_enrichment(music_id,identity,version,state,attempts,next_run,attempted_at,last_error) VALUES(?,?,?,?,?,?,?,?)
 ON CONFLICT(music_id) DO UPDATE SET version=excluded.version,state=excluded.state,attempts=excluded.attempts,next_run=excluded.next_run,attempted_at=excluded.attempted_at,last_error=excluded.last_error WHERE revision=?`, song.MusicID, IdentityHash(song), enrichmentVersion, state, attempts, next.Unix(), time.Now().Unix(), state, revision)
	return err
}

// EnrichPending processes at most limit distinct tracks. Lookup/extraction are
// injected, so the worker never invokes a model without attributable sources.
var enrichmentWorkerMu sync.Mutex

func EnrichPending(ctx context.Context, store *Store, lookup EvidenceLookup, extract FactExtractor, embed Embedder, vectors Vectors, limit int) (EnrichmentStats, error) {
	var stats EnrichmentStats
	if !enrichmentWorkerMu.TryLock() {
		return stats, nil
	}
	defer enrichmentWorkerMu.Unlock()
	if limit <= 0 {
		return stats, nil
	}
	jobs, err := store.enrichmentJobs(ctx, limit, time.Now())
	if err != nil {
		return stats, err
	}
	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		song := job.Song
		_, revision, _, err := store.enrichment(ctx, song.MusicID)
		if err != nil {
			return stats, err
		}
		stats.Attempted++
		var staged string
		err = store.db.QueryRowContext(ctx, `SELECT staged_payload FROM music_rag_enrichment WHERE music_id=?`, song.MusicID).Scan(&staged)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return stats, err
		}
		err = nil
		var saved Enrichment
		_ = json.Unmarshal([]byte(staged), &saved)
		sources, facts := saved.Sources, saved.Facts
		if saved.Identity != IdentityHash(song) || len(facts) == 0 {
			searchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			sources, err = lookup(searchCtx, song)
			cancel()
			if errors.Is(err, ErrEvidenceUnavailable) {
				return stats, ErrEvidenceUnavailable
			}
			sources = matchingSources(song, sources)
			if err == nil && len(sources) > 0 {
				extractCtx, stop := context.WithTimeout(ctx, 60*time.Second)
				facts, err = extract(extractCtx, song, sources)
				stop()
			}
		}
		sources = matchingSources(song, sources)
		facts = musicinfo.ValidateFacts(facts, sources)

		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		if err != nil {
			stats.Failed++
			if e := store.finishAttempt(ctx, song, revision, "failed", job.Attempts+1, time.Now().Add(retryDelay(job.Attempts))); e != nil {
				return stats, e
			}
			continue
		}
		if len(facts) == 0 {
			// New/changed tracks can still be indexed from their literal library
			// metadata. Unknown sonic fields stay empty; no classifier is called.
			if song.Status != StatusReady || job.State == "pending" {
				existing, _, _, readErr := store.enrichment(ctx, song.MusicID)
				if readErr != nil {
					return stats, readErr
				}
				if existing.Identity != IdentityHash(song) {
					existing = Enrichment{Identity: IdentityHash(song)}
				}
				if len(existing.Sources) == 0 {
					existing.Sources = sources
					existing.RetrievedAt = time.Now().Unix()
					existing.Version = enrichmentVersion
				}
				embedded, writeErr := store.commitEnrichment(ctx, song, revision, existing, embed, vectors)
				if writeErr != nil {
					stats.Failed++
					if e := store.finishAttempt(ctx, song, revision, "failed", job.Attempts+1, time.Now().Add(retryDelay(job.Attempts))); e != nil {
						return stats, e
					}
					continue
				}
				if embedded {
					stats.Embedded++
				}
				revision++
			}
			if len(sources) > 0 {
				raw, _ := json.Marshal(Enrichment{Identity: IdentityHash(song), Sources: sources, RetrievedAt: time.Now().Unix(), Version: enrichmentVersion})
				if _, e := store.db.ExecContext(ctx, `INSERT INTO music_rag_enrichment(music_id,identity,staged_payload) VALUES(?,?,?) ON CONFLICT(music_id) DO UPDATE SET staged_payload=excluded.staged_payload WHERE revision=?`, song.MusicID, IdentityHash(song), string(raw), revision); e != nil {
					return stats, e
				}
			}
			stats.Unverified++
			if e := store.finishAttempt(ctx, song, revision, "unverified", 0, time.Now().Add(30*24*time.Hour)); e != nil {
				return stats, e
			}
			continue
		}
		embedded, err := store.commitEnrichment(ctx, song, revision, Enrichment{Identity: IdentityHash(song), Sources: sources, Facts: facts, RetrievedAt: time.Now().Unix(), Version: enrichmentVersion}, embed, vectors)
		if err != nil {
			stats.Failed++
			if e := store.finishAttempt(ctx, song, revision, "failed", job.Attempts+1, time.Now().Add(retryDelay(job.Attempts))); e != nil {
				return stats, e
			}
			continue
		}
		stats.Enriched++
		if embedded {
			stats.Embedded++
		}
	}
	return stats, nil
}

func (s *Store) commitEnrichment(ctx context.Context, expected Song, revision int64, e Enrichment, embed Embedder, vectors Vectors) (bool, error) {
	current, found, err := s.Get(ctx, expected.MusicID)
	if err != nil {
		return false, err
	}
	if !found || current != expected {
		return false, errors.New("歌曲资料已变化")
	}
	_, liveRevision, oldHash, err := s.enrichment(ctx, current.MusicID)
	if err != nil {
		return false, err
	}
	if liveRevision != revision {
		return false, errors.New("歌曲资料版本已变化")
	}
	locks, err := s.fieldLocks(ctx, current.MusicID)
	if err != nil {
		return false, err
	}
	effective := overlayFacts(current, e.Facts, locks)
	e.Facts = usableFacts(effective, e.Facts, locks)
	document := enrichedDocument(effective, e)
	metadata := vectorMetadata(effective, e, document)
	if err := addManualMetadata(ctx, s, current, metadata); err != nil {
		return false, err
	}
	hashBytes, _ := json.Marshal(metadata)
	hash := fmt.Sprintf("%x", sha256.Sum256(hashBytes))
	// Stage attributed facts before a remote embedding. A retry reuses these
	// sources and does not repeat web/model calls. The published overlay stays
	// untouched until the new vector was accepted.
	staged, _ := json.Marshal(e)
	result, err := s.db.ExecContext(ctx, `INSERT INTO music_rag_enrichment(music_id,identity,staged_payload) VALUES(?,?,?)
 ON CONFLICT(music_id) DO UPDATE SET staged_payload=excluded.staged_payload WHERE revision=?`, current.MusicID, e.Identity, string(staged), revision)
	if err != nil {
		return false, err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return false, errors.New("歌曲资料版本已变化")
	}
	embedded := oldHash != hash
	var values []float32
	if embedded {
		embedCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		values, err = embed.Embed(embedCtx, document)
		cancel()
		if err != nil {
			return false, errors.New("歌曲向量生成失败")
		}
	}
	// Expensive lookup/model/embedding work does not block human edits. Only
	// publication is serialized, and both identity and revision are rechecked.
	indexWriteMu.Lock()
	defer indexWriteMu.Unlock()
	live, found, err := s.Get(ctx, current.MusicID)
	if err != nil {
		return false, err
	}
	if !found || live != current {
		return false, errors.New("歌曲资料已变化")
	}
	_, liveRevision, _, err = s.enrichment(ctx, current.MusicID)
	if err != nil {
		return false, err
	}
	if liveRevision != revision {
		return false, errors.New("歌曲资料版本已变化")
	}
	if embedded {
		upsertCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = vectors.Upsert(upsertCtx, current.MusicID, values, metadata)
		cancel()
		if err != nil {
			return false, errors.New("歌曲向量写入失败")
		}
	}

	raw, err := json.Marshal(e)
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO music_rag_enrichment(music_id,identity,revision,version,state,attempts,next_run,attempted_at,payload,document_hash,indexed_at) VALUES(?,?,?,?,'ready',0,0,?,?,?,?)
 ON CONFLICT(music_id) DO UPDATE SET identity=excluded.identity,revision=excluded.revision,version=excluded.version,state='ready',attempts=0,next_run=0,attempted_at=excluded.attempted_at,payload=excluded.payload,document_hash=excluded.document_hash,indexed_at=excluded.indexed_at,last_error='',staged_payload='{}'`, current.MusicID, e.Identity, revision+1, enrichmentVersion, time.Now().Unix(), string(raw), hash, time.Now().Unix())
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE music_rag SET status=?,error_message='' WHERE music_id=?`, StatusReady, current.MusicID)
	if err != nil {
		return false, err
	}
	return embedded, tx.Commit()
}

func addManualMetadata(ctx context.Context, store *Store, song Song, metadata map[string]string) error {
	manual, err := store.ManualFields(ctx, song)
	if err != nil {
		return err
	}
	if len(manual) > 0 {
		raw, _ := json.Marshal(manual)
		metadata["manual_fields"] = string(raw)
	}
	return nil
}

// RetrievalRow separates inherited prose from evidence and human confirmation.
type RetrievalRow struct {
	Song     Song
	Evidence Enrichment
	Manual   map[string]string
}

// RetrievalByIDs loads overlays and locks in bounded batches rather than doing
// several SQLite reads per candidate on the playlist click path.
func (s *Store) RetrievalByIDs(ctx context.Context, ids []string) (map[string]RetrievalRow, error) {
	songs, err := s.ReadyByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	result := make(map[string]RetrievalRow, len(songs))
	for id, song := range songs {
		result[id] = RetrievalRow{Song: song}
	}
	for start := 0; start < len(ids); start += 400 {
		batch := ids[start:min(start+400, len(ids))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, `SELECT m.music_id,coalesce(e.identity,''),coalesce(e.payload,'{}'),coalesce(group_concat(l.field), '')
  FROM music_rag m LEFT JOIN music_rag_enrichment e ON e.music_id=m.music_id
  LEFT JOIN music_rag_field_locks l ON l.music_id=m.music_id WHERE m.music_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")+`) GROUP BY m.music_id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, identity, raw, fields string
			if err := rows.Scan(&id, &identity, &raw, &fields); err != nil {
				rows.Close()
				return nil, err
			}
			row, ok := result[id]
			if !ok {
				continue
			}
			locks := map[string]bool{}
			for _, field := range strings.Split(fields, ",") {
				if field != "" {
					locks[field] = true
				}
			}
			if identity == IdentityHash(row.Song) {
				if err := json.Unmarshal([]byte(raw), &row.Evidence); err != nil {
					rows.Close()
					return nil, err
				}
				row.Evidence.Identity = identity
			}
			row.Song = overlayFacts(row.Song, row.Evidence.Facts, locks)
			row.Evidence.Facts = usableFacts(row.Song, row.Evidence.Facts, locks)
			row.Manual = map[string]string{}
			for key, value := range map[string]string{"genre": row.Song.Genre, "mood": row.Song.Mood, "language": row.Song.Language, "description": row.Song.Description} {
				if locks[key] {
					row.Manual[key] = value
				}
			}
			result[id] = row
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// EnrichmentCoverage reports progress without exposing titles or source data.
func (s *Store) EnrichmentCoverage(ctx context.Context) (total, ready, unverified, failed int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(e.state='ready'),0),coalesce(sum(e.state='unverified'),0),coalesce(sum(e.state='failed'),0)
 FROM music_rag m LEFT JOIN music_rag_enrichment e ON e.music_id=m.music_id`).Scan(&total, &ready, &unverified, &failed)
	return
}

func matchingSources(song Song, sources []musicinfo.Source) []musicinfo.Source {
	out := make([]musicinfo.Source, 0, len(sources))
	for _, source := range sources {
		if musicinfo.MatchesIdentity(source.Text, musicinfo.Identity{Title: song.Title, Artist: song.Artist, Album: song.Album}) {
			out = append(out, source)
		}
	}
	return out
}
