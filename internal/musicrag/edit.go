package musicrag

import (
	"context"
	"database/sql"
	"errors"
)

// ErrMetaIncomplete means genre, mood, language, and description are not all present.
// Embedding must not fall through to a classifier.
var ErrMetaIncomplete = errors.New("RAG 描述不完整，未重建向量")

// Get returns one row regardless of status.
func (s *Store) Get(ctx context.Context, id string) (Song, bool, error) {
	if s == nil || s.db == nil {
		return Song{}, false, errors.New("曲库索引不可用")
	}
	if !SafeID(id) {
		return Song{}, false, errors.New("歌曲 ID 无效")
	}
	row := s.db.QueryRowContext(ctx, `SELECT music_id,title,artist,album,year,url,music_created_at,genre,mood,language,description,status,error_message
		FROM music_rag WHERE music_id=?`, id)
	var song Song
	if err := row.Scan(&song.MusicID, &song.Title, &song.Artist, &song.Album, &song.Year, &song.URL, &song.CreatedAt, &song.Genre, &song.Mood, &song.Language, &song.Description, &song.Status, &song.Error); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Song{}, false, nil
		}
		return Song{}, false, err
	}
	return song, true, nil
}

// SaveFields upserts identity and description fields without changing status, URL, or other rows.
func (s *Store) SaveFields(ctx context.Context, song Song) error {
	if s == nil || s.db == nil {
		return errors.New("曲库索引不可用")
	}
	if !SafeID(song.MusicID) {
		return errors.New("歌曲 ID 无效")
	}
	indexWriteMu.Lock()
	defer indexWriteMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var before Song
	readErr := tx.QueryRowContext(ctx, `SELECT title,artist,album,year,genre,mood,language,description FROM music_rag WHERE music_id=?`, song.MusicID).Scan(&before.Title, &before.Artist, &before.Album, &before.Year, &before.Genre, &before.Mood, &before.Language, &before.Description)
	if readErr != nil && !errors.Is(readErr, sql.ErrNoRows) {
		return readErr
	}
	var fields []string
	for _, field := range []struct{ name, old, next string }{{"title", before.Title, song.Title}, {"artist", before.Artist, song.Artist}, {"album", before.Album, song.Album}, {"year", before.Year, song.Year}, {"genre", before.Genre, song.Genre}, {"mood", before.Mood, song.Mood}, {"language", before.Language, song.Language}, {"description", before.Description, song.Description}} {
		if field.old != field.next {
			fields = append(fields, field.name)
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO music_rag(music_id,title,artist,album,year,genre,mood,language,description,status,error_message)
		VALUES(?,?,?,?,?,?,?,?,?,'','')
		ON CONFLICT(music_id) DO UPDATE SET
			title=excluded.title, artist=excluded.artist, album=excluded.album, year=excluded.year,
			genre=excluded.genre, mood=excluded.mood, language=excluded.language, description=excluded.description`,
		song.MusicID, song.Title, song.Artist, song.Album, song.Year, song.Genre, song.Mood, song.Language, song.Description)
	if err != nil {
		return err
	}
	if err := lockFields(ctx, tx, song.MusicID, fields); err != nil {
		return err
	}
	return tx.Commit()
}

// EmbedConfirmed rebuilds one vector from fields that are already complete.
// It never calls a classifier. An incomplete description leaves vectors untouched.
func EmbedConfirmed(ctx context.Context, store *Store, embed Embedder, vectors Vectors, song Song) error {
	meta := Meta{Genre: song.Genre, Mood: song.Mood, Language: song.Language, Description: song.Description}
	if !meta.Complete() {
		return ErrMetaIncomplete
	}
	if embed == nil || vectors == nil {
		return errors.New("向量服务不可用")
	}
	current, found, err := store.Get(ctx, song.MusicID)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("歌曲索引不存在")
	}
	if current.Title != song.Title || current.Artist != song.Artist || current.Album != song.Album || current.Year != song.Year || current.Genre != song.Genre || current.Mood != song.Mood || current.Language != song.Language || current.Description != song.Description {
		return errors.New("歌曲资料已变化")
	}
	e, revision, _, err := store.enrichment(ctx, song.MusicID)
	if err != nil {
		return err
	}
	if e.Identity != IdentityHash(current) {
		e = Enrichment{Identity: IdentityHash(current)}
	}
	_, err = store.commitEnrichment(ctx, current, revision, e, embed, vectors)
	if err != nil {
		indexWriteMu.Lock()
		live, exists, readErr := store.Get(ctx, current.MusicID)
		_, liveRevision, _, revisionErr := store.enrichment(ctx, current.MusicID)
		if readErr == nil && revisionErr == nil && exists && live == current && liveRevision == revision {
			if current.Status == StatusReady {
				_ = store.SetError(ctx, song.MusicID, "向量更新失败，旧向量已保留")
			} else {
				_ = store.Mark(ctx, failedTagSong(current, errors.New("向量更新失败")))
			}
		}
		indexWriteMu.Unlock()
		return err
	}

	if len(e.Sources) == 0 {
		// A human-confirmed vector is ready for retrieval, but missing ancillary
		// evidence can still be supplemented by the next background round.
		_, err = store.db.ExecContext(ctx, `UPDATE music_rag_enrichment SET state='pending',next_run=0 WHERE music_id=? AND revision=?`, current.MusicID, revision+1)
	}
	return err
}

func failedTagSong(song Song, err error) Song {
	song.Status = StatusFailed
	song.Error = err.Error()
	return song
}
