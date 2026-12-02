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
	_, err := s.db.ExecContext(ctx, `INSERT INTO music_rag(music_id,title,artist,album,year,genre,mood,language,description,status,error_message)
		VALUES(?,?,?,?,?,?,?,?,?,'','')
		ON CONFLICT(music_id) DO UPDATE SET
			title=excluded.title, artist=excluded.artist, album=excluded.album, year=excluded.year,
			genre=excluded.genre, mood=excluded.mood, language=excluded.language, description=excluded.description`,
		song.MusicID, song.Title, song.Artist, song.Album, song.Year, song.Genre, song.Mood, song.Language, song.Description)
	if err != nil {
		return err
	}
	return nil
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
	if err := vectors.Delete(ctx, song.MusicID); err != nil {
		_ = store.Mark(ctx, failedTagSong(song, err))
		return err
	}
	text := DocumentText(song, meta)
	values, err := embed.Embed(ctx, text)
	if err != nil {
		_ = store.Mark(ctx, failedTagSong(song, err))
		return err
	}
	err = vectors.Upsert(ctx, song.MusicID, values, map[string]string{
		"id": song.MusicID, "year": song.Year, "title": song.Title, "artist": song.Artist,
		"genre": meta.Genre, "mood": meta.Mood, "language": meta.Language, "text": text,
	})
	if err != nil {
		_ = store.Mark(ctx, failedTagSong(song, err))
		return err
	}
	song.Status = StatusReady
	song.Error = ""
	return store.Mark(ctx, song)
}

func failedTagSong(song Song, err error) Song {
	song.Status = StatusFailed
	song.Error = err.Error()
	return song
}
