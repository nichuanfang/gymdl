package bot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/musicinfo"
	"github.com/nichuanfang/gymdl/internal/musicrag"
)

const musicTagResultLimit = 8
const musicTagLyricLimit = 20000

var musicTagKeys = []string{"歌名", "艺人", "专辑", "专辑艺人", "年份", "流派", "歌词", "曲风", "听感", "语言", "介绍"}

func musicTagKeyAllowed(key string) bool {
	for _, name := range musicTagKeys {
		if key == name {
			return true
		}
	}
	return false
}

func musicTagFileKey(key string) (string, bool) {
	switch key {
	case "歌名":
		return "title", true
	case "艺人":
		return "artist", true
	case "专辑":
		return "album", true
	case "专辑艺人":
		return "album_artist", true
	case "年份":
		return "year", true
	case "流派":
		return "genre", true
	case "歌词":
		return "lyrics", true
	default:
		return "", false
	}
}

func filterMusicTagFiles(files []web.FileEntry, query string) (matched []web.FileEntry, more bool) {
	return filterMusicTagFilesPage(files, query, 0)
}

func filterMusicTagFilesPage(files []web.FileEntry, query string, offset int) (matched []web.FileEntry, more bool) {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(words) == 0 || offset < 0 {
		return nil, false
	}
	skipped := 0
	for _, file := range files {
		haystack := strings.ToLower(file.Name + " " + file.Artist + " " + file.Album)
		skip := false
		for _, word := range words {
			if !strings.Contains(haystack, word) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		if len(matched) == musicTagResultLimit {
			return matched, true
		}
		matched = append(matched, file)
	}
	return matched, false
}

func parseMusicTagEdit(text string) (key, value string, ok bool) {
	text = strings.TrimSpace(text)
	key, value, found := strings.Cut(text, "=")
	if !found || !musicTagKeyAllowed(strings.TrimSpace(key)) {
		return "", "", false
	}
	return strings.TrimSpace(key), strings.TrimSpace(value), true
}

func validateMusicTagValue(key, value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("不能清空标签，请写上新的内容")
	}
	switch key {
	case "年份":
		if len(value) != 4 {
			return errors.New("年份必须是四位数字")
		}
		for _, r := range value {
			if r < '0' || r > '9' {
				return errors.New("年份必须是四位数字")
			}
		}
	case "流派":
		if strings.ContainsAny(value, ",，") {
			return errors.New("文件流派只写一个；多个曲风请用「曲风=爵士,融合」")
		}
	case "歌词":
		if utf8.RuneCountInString(value) > musicTagLyricLimit {
			return errors.New("歌词太长")
		}
	}
	return nil
}

type musicTagProposal struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Evidence string `json:"evidence"`
}

func parseMusicTagProposals(raw, excerpt string) (confirmed map[string]string, pending []string) {
	confirmed = map[string]string{}
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	var payload struct {
		Fields []musicTagProposal `json:"fields"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &payload); err != nil {
		return confirmed, []string{"AI 没有返回可用的标签建议"}
	}
	excerpt = strings.TrimSpace(excerpt)
	for _, field := range payload.Fields {
		key := strings.TrimSpace(field.Key)
		value := strings.TrimSpace(field.Value)
		if !musicTagKeyAllowed(key) {
			continue
		}
		if err := validateMusicTagValue(key, value); err != nil {
			pending = append(pending, key+"："+err.Error())
			continue
		}
		evidence := strings.TrimSpace(field.Evidence)
		if utf8.RuneCountInString(evidence) < 4 || excerpt == "" || !strings.Contains(excerpt, evidence) {
			pending = append(pending, key+"："+value)
			continue
		}
		sonic := map[string]string{"曲风": "genre", "听感": "mood", "语言": "language", "介绍": "description"}[key]
		if sonic != "" && !musicinfo.SupportedValue(sonic, value, evidence) {
			pending = append(pending, key+"："+value)
			continue
		}
		confirmed[key] = value
	}
	return confirmed, pending
}

func musicTagFileFields(confirmed map[string]string) map[string]string {
	fields := map[string]string{}
	for key, value := range confirmed {
		name, ok := musicTagFileKey(key)
		if ok {
			fields[name] = value
		}
	}
	return fields
}

func overlayMusicTagRAG(song musicrag.Song, id string, confirmed map[string]string) musicrag.Song {
	song.MusicID = id
	if value, ok := confirmed["歌名"]; ok {
		song.Title = value
	}
	if value, ok := confirmed["艺人"]; ok {
		song.Artist = value
	}
	if value, ok := confirmed["专辑"]; ok {
		song.Album = value
	}
	if value, ok := confirmed["年份"]; ok {
		song.Year = value
	}
	if value, ok := confirmed["曲风"]; ok {
		song.Genre = value
	}
	if value, ok := confirmed["听感"]; ok {
		song.Mood = value
	}
	if value, ok := confirmed["语言"]; ok {
		song.Language = value
	}
	if value, ok := confirmed["介绍"]; ok {
		song.Description = value
	}
	return song
}

func musicTagRetrievalChanged(before, after musicrag.Song) bool {
	return before.Title != after.Title || before.Artist != after.Artist || before.Year != after.Year ||
		before.Genre != after.Genre || before.Mood != after.Mood || before.Language != after.Language ||
		before.Description != after.Description
}

type musicTagCommit struct {
	Confirmed map[string]string
	Existing  musicrag.Song
	HasRow    bool
	MusicID   string
	LookupErr error
	Write     func(fields map[string]string) error
	Store     *musicrag.Store
	Embed     musicrag.Embedder
	Vectors   musicrag.Vectors
}

type musicTagCommitResult struct {
	FileWritten bool
	RAGSong     musicrag.Song
	Notice      string
	RetryRAG    bool
}

func commitMusicTags(ctx context.Context, commit musicTagCommit) (musicTagCommitResult, error) {
	var result musicTagCommitResult
	fileFields := musicTagFileFields(commit.Confirmed)
	if len(fileFields) > 0 {
		if commit.Write == nil {
			return result, errors.New("无法写入曲库文件")
		}
		if err := commit.Write(fileFields); err != nil {
			return result, err
		}
		result.FileWritten = true
	}
	if commit.LookupErr != nil {
		if errors.Is(commit.LookupErr, web.ErrNavidromeAudioUnmatched) {
			result.Notice = "文件已更新，曲库编号对不上，RAG 未改。"
			if !result.FileWritten {
				result.Notice = "曲库编号对不上，RAG 未改。"
			}
			return result, nil
		}
		return result, commit.LookupErr
	}
	if strings.TrimSpace(commit.MusicID) == "" {
		result.Notice = "曲库编号对不上，RAG 未改。"
		return result, nil
	}
	next := overlayMusicTagRAG(commit.Existing, commit.MusicID, commit.Confirmed)
	if !commit.HasRow {
		next.MusicID = commit.MusicID
	}
	changed := musicTagRetrievalChanged(commit.Existing, next) || commit.Existing.Album != next.Album
	if changed {
		if commit.Store == nil {
			result.Notice = "文件已更新，RAG 索引不可用。"
			return result, nil
		}
		if err := commit.Store.SaveFields(ctx, next); err != nil {
			result.Notice = "文件已更新，RAG 没有保存。"
			result.RAGSong = next
			result.RetryRAG = musicrag.Meta{Genre: next.Genre, Mood: next.Mood, Language: next.Language, Description: next.Description}.Complete()
			return result, nil
		}
	}
	if commit.Store != nil {
		keys := map[string]string{"歌名": "title", "艺人": "artist", "专辑": "album", "年份": "year", "曲风": "genre", "听感": "mood", "语言": "language", "介绍": "description"}
		var locked []string
		for key := range commit.Confirmed {
			if field := keys[key]; field != "" {
				locked = append(locked, field)
			}
		}
		if len(locked) > 0 {
			if err := commit.Store.LockFields(ctx, next.MusicID, locked); err != nil {
				return result, err
			}
		}
	}
	meta := musicrag.Meta{Genre: next.Genre, Mood: next.Mood, Language: next.Language, Description: next.Description}
	if !musicTagRetrievalChanged(commit.Existing, next) {
		if result.FileWritten {
			result.Notice = "文件已更新。检索文本没有变化，未重建向量。"
		} else if len(commit.Confirmed) == 0 {
			result.Notice = "没有可写入的建议。"
		} else {
			result.Notice = "这些修改已经记下，检索文本没有变化。"
		}
		return result, nil
	}
	if !meta.Complete() {
		result.Notice = "文件已更新，描述不完整，未重建向量。"
		if !result.FileWritten {
			result.Notice = "描述不完整，未重建向量。"
		}
		result.RAGSong = next
		return result, nil
	}
	if err := musicrag.EmbedConfirmed(ctx, commit.Store, commit.Embed, commit.Vectors, next); err != nil {
		if errors.Is(err, musicrag.ErrMetaIncomplete) {
			result.Notice = "描述不完整，未重建向量。"
			return result, nil
		}
		result.Notice = "文件已保留，RAG 重建失败，可以重试。"
		result.RAGSong = next
		result.RetryRAG = true
		return result, nil
	}
	result.RAGSong = next
	result.Notice = "标签和这一首的 RAG 已更新。"
	return result, nil
}
