package music

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"go.senan.xyz/taglib"
)

// TagSnapshot is the editable text metadata of one audio file.
// TitleFromFilename is true when the file has no title tag and Title is the basename.
type TagSnapshot struct {
	Title             string
	Artist            string
	Album             string
	AlbumArtist       string
	Year              string
	Genre             string
	Lyrics            string
	TitleFromFilename bool
}

// ReadTagSnapshot reads tags without filling defaults or treating a filename as a stored title.
func ReadTagSnapshot(path string) (TagSnapshot, error) {
	tags, err := taglib.ReadTags(path)
	if err != nil {
		return TagSnapshot{}, err
	}
	snap := TagSnapshot{}
	if title, ok := firstTag(tags, taglib.Title); ok {
		snap.Title = title
	} else {
		snap.Title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		snap.TitleFromFilename = true
	}
	snap.Artist, _ = firstTag(tags, taglib.Artist)
	snap.Album, _ = firstTag(tags, taglib.Album)
	snap.AlbumArtist, _ = firstTag(tags, taglib.AlbumArtist)
	snap.Genre, _ = firstTag(tags, taglib.Genre)
	snap.Lyrics, _ = firstTag(tags, taglib.Lyrics)
	if date, ok := firstTag(tags, taglib.Date); ok {
		snap.Year = tagYear(date)
	}
	return snap, nil
}

// WriteTagFields writes only the supplied keys and leaves every other tag untouched.
// Keys are title, artist, album, album_artist, year, genre, and lyrics.
func WriteTagFields(path string, fields map[string]string) error {
	updates := map[string][]string{}
	for key, value := range fields {
		switch key {
		case "title":
			updates[taglib.Title] = []string{value}
		case "artist":
			updates[taglib.Artist] = []string{value}
		case "album":
			updates[taglib.Album] = []string{value}
		case "album_artist":
			updates[taglib.AlbumArtist] = []string{value}
		case "year":
			updates[taglib.Date] = []string{value}
		case "genre":
			updates[taglib.Genre] = []string{value}
		case "lyrics":
			updates[taglib.Lyrics] = []string{value}
		default:
			return fmt.Errorf("未知标签字段 %s", key)
		}
	}
	if len(updates) == 0 {
		return nil
	}
	if err := taglib.WriteTags(path, updates, 0); err != nil {
		return fmt.Errorf("写入标签失败: %w", err)
	}
	return nil
}

// TagFieldsMatch reports whether the file now contains each requested field.
func TagFieldsMatch(path string, fields map[string]string) error {
	snap, err := ReadTagSnapshot(path)
	if err != nil {
		return err
	}
	got := map[string]string{
		"title": snap.Title, "artist": snap.Artist, "album": snap.Album,
		"album_artist": snap.AlbumArtist, "year": snap.Year, "genre": snap.Genre, "lyrics": snap.Lyrics,
	}
	if fields["title"] != "" && snap.TitleFromFilename {
		return fmt.Errorf("歌名没有写进标签")
	}
	for key, want := range fields {
		if got[key] != want {
			return fmt.Errorf("标签 %s 读回不一致", key)
		}
	}
	return nil
}

func firstTag(tags map[string][]string, key string) (string, bool) {
	values := tags[key]
	if len(values) == 0 || strings.TrimSpace(values[0]) == "" {
		return "", false
	}
	return values[0], true
}

func tagYear(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 4 {
		if _, err := strconv.Atoi(value[:4]); err == nil && (len(value) == 4 || value[4] == '-' || value[4] == '/') {
			return value[:4]
		}
	}
	return value
}
