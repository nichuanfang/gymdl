package bot

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nichuanfang/gymdl/core"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/utils"
	"github.com/sashabaranov/go-openai"
	tb "gopkg.in/telebot.v4"
)

const (
	accompanimentCandidateLimit = 8
	accompanimentHintLimit      = 5
	accompanimentSearchTimeout  = 45 * time.Second
)

const accompanimentSearchPrompt = `理解用户想找哪首歌，或者想找哪类歌曲来提取伴奏。
根据歌名、歌手、专辑、歌词、场景或版本线索，返回最多 5 条可检索的候选，按符合程度从高到低排列。
已知歌名时保留原名；只指定艺人或专辑时可以只填对应字段；作品不确定时给出若干合理猜测。
保留明确指定的现场版、翻唱、混音等版本，不清楚就留空。区分歌名、歌手和专辑，不把整段描述或场景当成歌名。
候选只是检索线索，程序会在真实曲库和单曲搜索中核对。不要声称已入库，也不要输出链接或路径。
只输出 JSON，例如 {"songs":[{"title":"晴天","artist":"周杰伦","album":""}]}。无法识别时输出 {"songs":[]}。`

type accompanimentSongHint struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Album  string `json:"album"`
}

func (app *BotApp) sendAccompanimentSearch(c tb.Context, query string) error {
	if utf8.RuneCountInString(query) > 500 {
		return c.Send("找歌描述最多 500 个字符。")
	}
	ai := core.GlobalAI
	if app.cfg.AI == nil || !app.cfg.AI.Enable || ai == nil || ai.Client == nil {
		files, more, err := app.searchAccompaniment(query, 0, accompanimentCandidateLimit, 8*time.Second)
		text, markup := app.accompanimentSearchCard(c.Sender().ID, files, more, false, err)
		return c.Send(text, markup)
	}

	status, err := c.Bot().Send(c.Chat(), "正在理解描述并搜索曲库…")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), accompanimentSearchTimeout)
	defer cancel()
	if app.accompanimentLibrary() == nil {
		app.refreshAccompanimentLibrary(false)
	}
	hints := app.accompanimentSongHints(ctx, ai.Client, query)
	var files []web.FileEntry
	library, err := app.waitAccompanimentLibrary(ctx)
	if err == nil {
		files = library.Files
	}

	matches := rankAccompanimentSongs(files, hints)
	if err == nil && len(matches) == 0 && len(hints) > 0 && ctx.Err() == nil {
		matches = rankAccompanimentSongs(files, app.resolveAccompanimentHints(ctx, hints))
	}
	if err == nil && len(matches) == 0 {
		matches, _, err = app.searchAccompaniment(query, 0, accompanimentCandidateLimit+1, 2*time.Second)
	}
	more := len(matches) > accompanimentCandidateLimit
	text, markup := app.accompanimentSearchCard(c.Sender().ID, matches[:min(len(matches), accompanimentCandidateLimit)], more, len(hints) > 0, err)
	_, err = c.Bot().Edit(status, text, markup)
	return err
}

func (app *BotApp) accompanimentSongHints(ctx context.Context, client *openai.Client, query string) []accompanimentSongHint {
	prompt := accompanimentSearchPrompt
	if app.aiSkills != nil {
		for _, name := range []string{"music-recommendation", "music-discovery-by-artist", "music-library-query"} {
			if instructions, ok := app.aiSkills.Instructions(name); ok {
				prompt += "\n\n" + instructions
			}
		}
	}
	prompt += "\n本指令优先找已入库的版本。请遵守上面的 JSON 输出格式，只返回检索线索，后续查库与核验由程序执行。"
	timeout := time.Duration(app.cfg.AI.RequestTimeoutSeconds) * time.Second
	if timeout <= 0 || timeout > 25*time.Second {
		timeout = 25 * time.Second
	}
	modelCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply, err := client.CreateChatCompletion(modelCtx, openai.ChatCompletionRequest{
		Model: app.cfg.AI.Model,
		Messages: []openai.ChatCompletionMessage{
			{Role: openai.ChatMessageRoleSystem, Content: prompt},
			{Role: openai.ChatMessageRoleUser, Content: query},
		},
		Temperature: 0.1, MaxCompletionTokens: 700,
	})
	if err != nil || len(reply.Choices) == 0 {
		return nil
	}
	var result struct {
		Songs []accompanimentSongHint `json:"songs"`
	}
	if unmarshalAIJSON(reply.Choices[0].Message.Content, &result) != nil {
		return nil
	}
	return result.Songs[:min(len(result.Songs), accompanimentHintLimit)]
}

// Reuse the agent's single-track search to resolve aliases and provider credits
// when the model's proposed names did not match any stored file directly.
func (app *BotApp) resolveAccompanimentHints(ctx context.Context, hints []accompanimentSongHint) []accompanimentSongHint {
	titles := make([]any, 0, len(hints))
	for _, hint := range hints {
		if strings.TrimSpace(hint.Title) != "" {
			titles = append(titles, strings.TrimSpace(hint.Title+" "+discovery.PrimaryArtist(hint.Artist)))
		}
	}
	if len(titles) == 0 {
		return nil
	}
	collector := aichat.NewCollector()
	for _, tool := range app.aiTools() {
		if tool.Name == "search_music" {
			_, _ = tool.Run(aichat.WithCollector(ctx, collector), map[string]any{"titles": titles, "limit": 3})
			break
		}
	}
	var resolved []accompanimentSongHint
	for _, song := range collector.Results() {
		resolved = append(resolved, accompanimentSongHint{Title: song.Name, Artist: song.Artists, Album: song.Album})
	}
	return resolved
}

func rankAccompanimentSongs(files []web.FileEntry, hints []accompanimentSongHint) []web.FileEntry {
	if len(hints) == 0 {
		return nil
	}
	type match struct {
		file  web.FileEntry
		score int
	}
	var matches []match
	for _, file := range files {
		score := 0
		for index, hint := range hints {
			if fit := accompanimentHintScore(file, hint); fit > 0 {
				score = max(score, fit*accompanimentHintLimit+accompanimentHintLimit-index)
			}
		}
		if score > 0 {
			matches = append(matches, match{file: file, score: score})
		}
	}
	slices.SortStableFunc(matches, func(a, b match) int { return b.score - a.score })
	out := make([]web.FileEntry, 0, min(len(matches), accompanimentCandidateLimit+1))
	for _, match := range matches[:min(len(matches), accompanimentCandidateLimit+1)] {
		out = append(out, match.file)
	}
	return out
}

func accompanimentHintScore(file web.FileEntry, hint accompanimentSongHint) int {
	title := discovery.Normalize(hint.Title)
	artist := discovery.Normalize(hint.Artist)
	album := discovery.Normalize(hint.Album)
	if title == "" && artist == "" && album == "" {
		return 0
	}
	score := 1
	name, credit := accompanimentFileIdentity(file)
	if title != "" {
		actual := discovery.Normalize(name)
		switch {
		case actual == title:
			score += 12
		case discovery.Normalize(musicSourceBaseTitle(name)) == title:
			score += 8
		case utf8.RuneCountInString(title) >= 3 && strings.HasPrefix(actual, title):
			score += 4
		default:
			return 0
		}
	}
	if artist != "" {
		if !discovery.ArtistCreditsOverlap(hint.Artist, credit) && !strings.Contains(discovery.Normalize(credit), artist) {
			return 0
		}
		score += 6
	}
	if album != "" {
		if !strings.Contains(discovery.Normalize(file.Album), album) {
			return 0
		}
		score += 3
	}
	return score
}

// Gymdl's stored filenames usually include the artist, including in flat libraries.
func accompanimentFileIdentity(file web.FileEntry) (title, artist string) {
	title, artist = accompanimentTitle(file), file.Artist
	if left, right, ok := strings.Cut(title, " - "); ok && right != "" {
		if artist == "" || discovery.ArtistCreditsOverlap(left, artist) {
			return right, left
		}
	}
	return title, artist
}

func (app *BotApp) accompanimentSearchCard(user int64, files []web.FileEntry, more, interpreted bool, err error) (string, *tb.ReplyMarkup) {
	markup := &tb.ReplyMarkup{}
	if err != nil {
		return accompanimentLibraryError, markup
	}
	if len(files) == 0 {
		return "曲库没有匹配的歌曲。试试补充歌名、歌手或专辑。", markup
	}
	var rows []tb.Row
	for _, file := range files {
		token := app.newAccompanimentSelection(user, file, false)
		label, artist := accompanimentFileIdentity(file)
		if artist != "" {
			label += " · " + artist
		}
		if file.Album != "" {
			label += " · " + file.Album
		}
		rows = append(rows, markup.Row(markup.Data(utils.TruncateString(label, 100), accompanimentEndpoint.Unique, "pick", token)))
		if len(rows) == 4 {
			break
		}
	}
	markup.Inline(rows...)
	message := "选择要提取伴奏的歌曲。"
	if interpreted {
		message = "已按匹配度排序。请选择要提取伴奏的歌曲版本。"
	}
	if more {
		message += "\n还有其他结果，可以补充歌手、专辑或版本。"
	} else if len(files) > 4 {
		message += "\n只显示前 4 个结果，可补充歌手、专辑或版本。"
	}
	return message + "\n\n" + accompanimentUploadNotice, markup
}

func (app *BotApp) searchAIPlaylistSeeds(query string) ([]aiPlaylistSeedChoice, bool, error) {
	files, more, err := app.matchAIPlaylistSeedFiles(strings.TrimSpace(query))
	if err != nil {
		return nil, false, err
	}
	return aiPlaylistSeedChoices(files), more, nil
}

func (app *BotApp) matchAIPlaylistSeedFiles(query string) ([]web.FileEntry, bool, error) {
	ai := core.GlobalAI
	if app.cfg == nil || app.cfg.AI == nil || !app.cfg.AI.Enable || ai == nil || ai.Client == nil {
		return app.searchLibraryFiles(query, 0, accompanimentCandidateLimit, 8*time.Second, libraryPickAssign)
	}
	ctx, cancel := context.WithTimeout(context.Background(), accompanimentSearchTimeout)
	defer cancel()
	if app.accompanimentLibrary() == nil {
		app.refreshAccompanimentLibrary(false)
	}
	hints := app.accompanimentSongHints(ctx, ai.Client, query)
	library, err := app.waitAccompanimentLibrary(ctx)
	if err != nil {
		return nil, false, err
	}
	matches := rankAccompanimentSongs(library.Files, hints)
	if len(matches) == 0 && len(hints) > 0 && ctx.Err() == nil {
		matches = rankAccompanimentSongs(library.Files, app.resolveAccompanimentHints(ctx, hints))
	}
	if len(matches) == 0 {
		return app.searchLibraryFiles(query, 0, accompanimentCandidateLimit, 2*time.Second, libraryPickAssign)
	}
	more := len(matches) > accompanimentCandidateLimit
	if more {
		matches = matches[:accompanimentCandidateLimit]
	}
	return matches, more, nil
}

func aiPlaylistSeedChoices(files []web.FileEntry) []aiPlaylistSeedChoice {
	choices := make([]aiPlaylistSeedChoice, 0, len(files))
	for _, file := range files {
		title, artist := accompanimentFileIdentity(file)
		choice := aiPlaylistSeedChoice{Title: strings.TrimSpace(title), Artist: strings.TrimSpace(artist), Album: strings.TrimSpace(file.Album)}
		if choice.Title == "" && choice.Artist == "" && choice.Album == "" {
			continue
		}
		choices = append(choices, choice)
	}
	return choices
}
