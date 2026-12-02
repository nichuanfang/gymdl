package bot

import (
	"context"
	"strings"

	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/musicrag"
)

// libraryProfileRAG is the indexed-label source for library_profile. Tests
// replace it so a missing library does not open the runtime database.
var libraryProfileRAG = openMusicRAG

func (app *BotApp) libraryProfileTool() aichat.Tool {
	return aichat.Tool{
		Name: "library_profile",
		Description: "看已预热曲库的构成：曲目数、艺人分布，以及已经写入的曲风、听感和语言。" +
			"曲风只来自检索标签，没有标签就不要猜。不要用下载登记，也不要用它判断某个主题有没有歌。组主题歌单用 draft_ai_playlist。",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
		Run: func(ctx context.Context, _ map[string]any) (string, error) {
			return app.libraryProfile(ctx), nil
		},
	}
}

func (app *BotApp) libraryProfile(ctx context.Context) string {
	files, ready := app.warmedLibraryFiles(ctx)
	if !ready {
		return toolJSON(map[string]any{
			"library_ready": false,
			"note":          "曲库还在预热。下载登记不是曲库，也不能用来判断主题歌单。",
		})
	}
	payload := map[string]any{
		"library_ready": true,
		"tracks":        len(files),
		"artists":       topFileArtists(files, 8),
	}
	store, err := libraryProfileRAG()
	if err != nil || store == nil {
		payload["labels_ready"] = false
		payload["note"] = "tracks 是已预热曲库的音频数量。曲风标签暂时读不到，不要编流派。下载登记不是曲库。"
		return toolJSON(payload)
	}
	facets, err := store.LibraryFacets(ctx, 8)
	if err != nil {
		payload["labels_ready"] = false
		payload["note"] = "tracks 是已预热曲库的音频数量。曲风标签暂时读不到，不要编流派。下载登记不是曲库。"
		return toolJSON(payload)
	}
	payload["labels_ready"] = true
	payload["labeled_tracks"] = facets.Ready
	payload["unlabeled_tracks"] = facets.Untagged
	payload["genres"] = nameCounts(facets.Genres)
	payload["moods"] = nameCounts(facets.Moods)
	payload["languages"] = nameCounts(facets.Languages)
	payload["note"] = "tracks 是已预热音频数量。曲风、听感、语言只统计已经写入的检索标签；未标注的不要猜。下载登记不是曲库，也不能用来判断主题歌单。"
	return toolJSON(payload)
}

func topFileArtists(files []web.FileEntry, limit int) []map[string]any {
	counts := map[string]int{}
	for _, file := range files {
		if file.IsDir {
			continue
		}
		artist := strings.TrimSpace(file.Artist)
		if artist == "" {
			continue
		}
		counts[artist]++
	}
	names := make([]musicrag.NameCount, 0, len(counts))
	for name, count := range counts {
		names = append(names, musicrag.NameCount{Name: name, Count: count})
	}
	sortNameCounts(names)
	if len(names) > limit {
		names = names[:limit]
	}
	return nameCounts(names)
}

func sortNameCounts(items []musicrag.NameCount) {
	for i := 1; i < len(items); i++ {
		item := items[i]
		j := i
		for j > 0 && nameCountLess(item, items[j-1]) {
			items[j] = items[j-1]
			j--
		}
		items[j] = item
	}
}

func nameCountLess(a, b musicrag.NameCount) bool {
	if a.Count == b.Count {
		return a.Name < b.Name
	}
	return a.Count > b.Count
}

func nameCounts(items []musicrag.NameCount) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, map[string]any{"name": item.Name, "tracks": item.Count})
	}
	return out
}
