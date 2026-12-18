package bot

import (
	"context"
	"strings"
)

func playlistExclusionFilter(ids []string) map[string]any {
	unique := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if safeNavidromeID(id) && !seen[id] {
			unique = append(unique, id)
			seen[id] = true
		}
	}
	if len(unique) == 0 {
		return nil
	}
	// Keep the complete exclusion set: truncating to 1000 silently loses recent
	// pages. The query request byte guard remains the final payload bound.
	return map[string]any{"id": map[string]any{"$nin": unique}}
}

func candidateInstrumental(candidate aiPlaylistCandidate) bool {
	if language, locked := candidate.Manual["language"]; locked {
		return isPureMusicLanguage(language)
	}
	if v := candidate.Verified["vocals"]; v != "" {
		return v == "instrumental"
	}
	if v := candidate.Verified["language"]; v != "" {
		return isPureMusicLanguage(v)
	}
	// Old inferred language labels alone cannot prove that a recording has no vocals.
	return false
}

func (s *aiPlaylistService) overlayCandidateEvidence(ctx context.Context, items []aiPlaylistCandidate) ([]aiPlaylistCandidate, error) {
	if s.stateTable == nil || s.stateTable.store == nil {
		return items, nil
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	rows, err := s.stateTable.store.RetrievalByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range items {
		row, ok := rows[items[i].ID]
		if !ok {
			if items[i].Provenance == "" {
				items[i].Provenance = "legacy_unverified"
			}
			continue
		}
		effective, e := row.Song, row.Evidence
		items[i].Verified = map[string]string{}
		for _, f := range e.Facts {
			items[i].Verified[f.Field] = f.Value
		}
		items[i].Title, items[i].Artist = effective.Title, effective.Artist
		items[i].Album, items[i].Year = effective.Album, effective.Year
		items[i].Manual = row.Manual
		items[i].Genre, items[i].Mood, items[i].Language = effective.Genre, effective.Mood, effective.Language
		items[i].Description = effective.Description
		if items[i].Provenance != "lexical_catalog" {
			items[i].Provenance = "legacy_unverified"
		}
		if len(items[i].Verified) > 0 {
			items[i].Provenance = "evidence_overlay"
		}
	}
	return items, nil
}

func evidencePreviewReason(candidate aiPlaylistCandidate) string {
	var parts []string
	for _, key := range []string{"mood", "genre", "instruments"} {
		if value := strings.TrimSpace(candidate.Verified[key]); value != "" {
			parts = append(parts, value)
		}
	}
	if len(parts) > 0 {
		return "资料：" + truncateAIPreviewValue(strings.Join(parts, " · "), 35)
	}
	return ""
}
