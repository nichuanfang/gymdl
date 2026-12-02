package musicrag

import (
	"context"
	"sort"
	"strings"
)

// NameCount is one repeated label in the indexed library.
type NameCount struct {
	Name  string
	Count int
}

// Facets summarises labels already stored on ready rows. It does not infer a
// genre for a track that has none.
type Facets struct {
	Ready     int
	Untagged  int
	Genres    []NameCount
	Moods     []NameCount
	Languages []NameCount
}

// LibraryFacets counts genre, mood and language labels on successfully indexed
// tracks. A combined label such as "爵士,融合" counts once for each part.
func (s *Store) LibraryFacets(ctx context.Context, limit int) (Facets, error) {
	if limit <= 0 {
		limit = 8
	}
	rows, err := s.db.QueryContext(ctx, `SELECT genre, mood, language FROM music_rag WHERE status=?`, StatusReady)
	if err != nil {
		return Facets{}, err
	}
	defer rows.Close()
	var facets Facets
	genres, moods, languages := map[string]int{}, map[string]int{}, map[string]int{}
	for rows.Next() {
		var genre, mood, language string
		if err := rows.Scan(&genre, &mood, &language); err != nil {
			return Facets{}, err
		}
		facets.Ready++
		if len(addFacet(genres, genre)) == 0 {
			facets.Untagged++
		}
		addFacet(moods, mood)
		addFacet(languages, language)
	}
	if err := rows.Err(); err != nil {
		return Facets{}, err
	}
	facets.Genres = topCounts(genres, limit)
	facets.Moods = topCounts(moods, limit)
	facets.Languages = topCounts(languages, limit)
	return facets, nil
}

func addFacet(counts map[string]int, value string) []string {
	parts := make([]string, 0, 2)
	seen := map[string]bool{}
	for _, part := range splitFacet(value) {
		part = strings.TrimSpace(part)
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		counts[part]++
		parts = append(parts, part)
	}
	return parts
}

func splitFacet(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		switch r {
		case ',', '，', '/', '、', ';', '；':
			return true
		default:
			return false
		}
	})
}

func topCounts(counts map[string]int, limit int) []NameCount {
	out := make([]NameCount, 0, len(counts))
	for name, count := range counts {
		name = strings.TrimSpace(name)
		if name == "" || count == 0 {
			continue
		}
		out = append(out, NameCount{Name: name, Count: count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count == out[j].Count {
			return out[i].Name < out[j].Name
		}
		return out[i].Count > out[j].Count
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
