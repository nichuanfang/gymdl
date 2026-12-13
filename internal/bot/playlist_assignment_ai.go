package bot

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/musicinfo"
)

const maxPlaylistWebEvidenceRunes = 5000

func playlistWebSearchTool(tools []aichat.Tool) (aichat.Tool, string, bool) {
	return musicinfo.SearchTool(tools)
}

func runPlaylistWebSearch(ctx context.Context, tools []aichat.Tool, song unplaylistSong) (string, error) {
	return runWebSearchQuery(ctx, tools, playlistSongSearchQuery(song))
}

func runWebSearchQuery(ctx context.Context, tools []aichat.Tool, query string) (string, error) {
	return musicinfo.Search(ctx, tools, query)
}

func playlistSongSearchQuery(song unplaylistSong) string {
	parts := []string{displaySongValue(song.Title), displaySongValue(song.Artist)}
	if strings.TrimSpace(song.Album) != "" {
		parts = append(parts, displaySongValue(song.Album))
	}
	if comment := strings.TrimSpace(song.Comment); comment != "" {
		parts = append(parts, "library source", truncatePlaylistSearchReference(comment))
	}
	return strings.Join(parts, " ") + " song genre style mood"
}

func truncatePlaylistSearchReference(value string) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	runes := []rune(value)
	if len(runes) > 240 {
		return string(runes[:239]) + "…"
	}
	return value
}

func truncatePlaylistWebEvidence(value string) string {
	value = strings.TrimSpace(strings.ToValidUTF8(value, "�"))
	runes := []rune(value)
	if len(runes) <= maxPlaylistWebEvidenceRunes {
		return value
	}
	truncated := string(runes[:maxPlaylistWebEvidenceRunes])
	for !utf8.ValidString(truncated) {
		truncated = truncated[:len(truncated)-1]
	}
	return truncated + "…"
}
