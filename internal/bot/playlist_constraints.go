package bot

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/nichuanfang/gymdl/internal/discovery"
)

// playlistConstraints keeps exact listener restrictions separate from positive
// semantic recall text. Unknown metadata never proves a required fact.
type playlistConstraints struct {
	Count          int      `json:"count,omitempty"`
	Languages      []string `json:"languages,omitempty"`
	ExcludeArtists []string `json:"exclude_artists,omitempty"`
	OnlyArtists    []string `json:"only_artists,omitempty"`
	ExcludeLive    bool     `json:"exclude_live,omitempty"`
	MaxPerArtist   int      `json:"max_per_artist,omitempty"`
	YearFrom       int      `json:"year_from,omitempty"`
	YearTo         int      `json:"year_to,omitempty"`
	Flow           string   `json:"flow,omitempty"`
	Requirements   []string `json:"requirements,omitempty"`
}

func playlistTarget(semantic aiPlaylistSemanticQuery, configured int) int {
	if count := semantic.Constraints.Count; count > 0 {
		return min(count, configured)
	}
	return configured
}

func playlistRecallFilter(q aiPlaylistSemanticQuery, excludedIDs []string) map[string]any {
	filter := playlistExclusionFilter(excludedIDs)
	if filter == nil {
		filter = map[string]any{}
	}
	if q.PreferInstrumental {
		for k, v := range instrumentalMetadataFilter() {
			filter[k] = v
		}
	} else if len(q.Constraints.Languages) > 0 {
		aliases := map[string][]string{
			"国语": {"国语", "普通话", "汉语", "Mandarin", "mandarin", "Mandarin Chinese", "zh", "zh-CN"},
			"粤语": {"粤语", "广东话", "Cantonese", "cantonese", "yue"},
			"中文": {"中文", "华语", "Chinese", "chinese", "闽南语", "台语", "客家话"},
			"英语": {"英语", "英文", "English", "english", "en"},
			"日语": {"日语", "日文", "Japanese", "japanese", "ja"},
			"韩语": {"韩语", "韩文", "Korean", "korean", "ko"},
		}
		languages := []string{}
		for _, language := range q.Constraints.Languages {
			family := playlistLanguageFamily(language)
			if variants, ok := aliases[family]; ok {
				languages = append(languages, variants...)
			} else {
				languages = append(languages, language)
			}
			if family == "中文" {
				languages = append(languages, aliases["国语"]...)
				languages = append(languages, aliases["粤语"]...)
			}
		}
		filter["language"] = map[string]any{"$in": languages}
	}
	// Versions, release years and artist collaborations are checked against the
	// current local catalog after recall; old remote metadata can omit them.
	return filter
}

func playlistArtistMatches(artist, wanted string) bool {
	wanted = discovery.Normalize(wanted)
	if wanted == "" {
		return false
	}
	if discovery.Normalize(artist) == wanted {
		return true
	}
	// A collaboration must not bypass an excluded performer. Avoid substring
	// matches, which would incorrectly equate e.g. "陈奕" and "陈奕迅".
	for _, part := range playlistPerformers(artist) {
		if discovery.Normalize(part) == wanted {
			return true
		}
	}
	return false
}

func playlistPerformers(artist string) []string {
	artist = strings.NewReplacer("feat.", "&", "Feat.", "&", " featuring ", "&", "、", "&", "/", "&", ";", "&", "；", "&", "，", "&", ",", "&", " + ", "&", " × ", "&", " • ", "&", " · ", "&").Replace(artist)
	out := []string{}
	seen := map[string]bool{}
	for _, part := range strings.Split(artist, "&") {
		key := discovery.Normalize(part)
		if key != "" && !seen[key] {
			out = append(out, key)
			seen[key] = true
		}
	}
	return out
}

func playlistLanguageFamily(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "国语", "普通话", "汉语", "mandarin", "mandarin chinese", "zh", "zh-cn":
		return "国语"
	case "粤语", "广东话", "cantonese", "yue":
		return "粤语"
	case "中文", "华语", "chinese":
		return "中文"
	case "英语", "英文", "english", "en":
		return "英语"
	case "日语", "日文", "japanese", "ja":
		return "日语"
	case "韩语", "韩文", "korean", "ko":
		return "韩语"
	}
	return strings.ToLower(strings.TrimSpace(value))
}

func playlistLanguageMatches(actual, wanted string) bool {
	a, w := playlistLanguageFamily(actual), playlistLanguageFamily(wanted)
	if a == "" || w == "" {
		return false
	}
	if w == "中文" {
		return a == "中文" || a == "国语" || a == "粤语" || strings.Contains(a, "闽南") || strings.Contains(a, "台语") || strings.Contains(a, "客家")
	}
	return a == w
}

func candidateLive(candidate aiPlaylistCandidate) bool {
	for _, value := range []string{candidate.Title, candidate.Album} {
		lower := strings.ToLower(value)
		if strings.Contains(lower, "现场") || strings.Contains(lower, "演唱会") || strings.Contains(lower, "音乐会版") || strings.Contains(lower, "演唱會") || strings.Contains(lower, "現場") {
			return true
		}
		for _, token := range strings.FieldsFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) }) {
			if token == "live" {
				return true
			}
		}
	}
	return false
}

func candidateMeetsConstraints(candidate aiPlaylistCandidate, q aiPlaylistSemanticQuery) bool {
	c := q.Constraints
	if q.PreferInstrumental && !candidateInstrumental(candidate) {
		return false
	}
	for _, artist := range c.ExcludeArtists {
		if playlistArtistMatches(candidate.Artist, artist) {
			return false
		}
	}
	if len(c.OnlyArtists) > 0 {
		matched := false
		for _, artist := range c.OnlyArtists {
			matched = matched || playlistArtistMatches(candidate.Artist, artist)
		}
		if !matched {
			return false
		}
	}
	if c.ExcludeLive && candidateLive(candidate) {
		return false
	}
	if len(c.Languages) > 0 && !q.PreferInstrumental {
		matched := false
		for _, language := range c.Languages {
			matched = matched || playlistLanguageMatches(candidate.Language, language)
		}
		if !matched {
			return false
		}
	}
	if c.YearFrom > 0 || c.YearTo > 0 {
		year, err := strconv.Atoi(strings.TrimSpace(candidate.Year))
		if err != nil || year == 0 || c.YearFrom > 0 && year < c.YearFrom || c.YearTo > 0 && year > c.YearTo {
			return false
		}
	}
	return true
}

func enforcePlaylistConstraints(plan aiPlaylistPlan, candidates []aiPlaylistCandidate, q aiPlaylistSemanticQuery, limit int) aiPlaylistPlan {
	byID := map[string]aiPlaylistCandidate{}
	for _, c := range candidates {
		byID[c.ID] = c
	}
	counts := map[string]int{}
	kept := make([]aiPlaylistPlanItem, 0, len(plan.Playlist))
	seen := map[string]bool{}
	for _, item := range plan.Playlist {
		c, ok := byID[item.ID]
		if !ok || seen[item.ID] || !candidateMeetsConstraints(c, q) {
			continue
		}
		artists := playlistPerformers(c.Artist)
		// Check every named performer, including collaborations.
		if q.Constraints.MaxPerArtist > 0 {
			tooMany := false
			for _, artist := range artists {
				if counts[artist] >= q.Constraints.MaxPerArtist {
					tooMany = true
				}
			}
			if tooMany {
				continue
			}
		}
		for _, artist := range artists {
			counts[artist]++
		}
		seen[item.ID] = true
		kept = append(kept, item)
	}
	plan.Playlist = kept
	return validateAIPlaylistPlan(plan, candidates, playlistTarget(q, limit))
}

func explainPlaylistSize(plan aiPlaylistPlan, q aiPlaylistSemanticQuery, limit int) aiPlaylistPlan {
	requested := q.Constraints.Count
	if requested <= 0 {
		return plan
	}
	if len(plan.Playlist) < requested {
		note := fmt.Sprintf("要求 %d 首，本次符合条件 %d 首", requested, len(plan.Playlist))
		if requested > limit {
			note += fmt.Sprintf("（单次上限 %d 首）", limit)
		}
		// A critic can remove tracks after the model wrote its introduction.
		// Replace stale count/position promises rather than appending a correction
		// to an introduction that still claims a full-length energy arc.
		plan.Intro = note + "；保留原主题和限制，未用不匹配歌曲凑数。以下顺序参考曲库听感资料编排。"
	}
	return plan
}

func preserveRequestedPlaylistFlow(guarded, original aiPlaylistPlan, q aiPlaylistSemanticQuery) aiPlaylistPlan {
	if strings.TrimSpace(q.Constraints.Flow) == "" {
		return guarded
	}
	kept := map[string]aiPlaylistPlanItem{}
	for _, item := range guarded.Playlist {
		kept[item.ID] = item
	}
	guarded.Playlist = nil
	for _, item := range original.Playlist {
		if existing, ok := kept[item.ID]; ok {
			guarded.Playlist = append(guarded.Playlist, existing)
			delete(kept, item.ID)
		}
	}
	return guarded
}
