package bot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
)

func playlistTheme(playlist aiPlaylist) string {
	if playlist.Theme != nil {
		return strings.TrimSpace(*playlist.Theme)
	}
	return strings.TrimSpace(playlist.Description)
}

func applyPlaylistThemes(ctx context.Context, catalog *playlistcatalog.Store, playlists []aiPlaylist) error {
	if catalog == nil {
		return nil
	}
	rows, err := catalog.Active(ctx)
	if err != nil {
		return fmt.Errorf("读取歌单说明失败: %w", err)
	}
	byID := make(map[string]string, len(rows))
	for _, row := range rows {
		byID[row.ID] = row.Desc
	}
	for index := range playlists {
		playlists[index].Theme = nil
		if theme, exists := byID[playlists[index].ID]; exists {
			playlists[index].Theme = &theme
		}
	}
	return nil
}

func syncManagementCatalog(ctx context.Context, catalog *playlistcatalog.Store, playlists []aiPlaylist) error {
	if catalog == nil {
		return nil
	}
	remotes := make([]playlistcatalog.Remote, 0, len(playlists))
	for _, playlist := range playlists {
		remotes = append(remotes, playlistcatalog.Remote{ID: playlist.ID, Name: playlist.Name, Comment: playlist.Description})
	}
	if len(remotes) == 0 {
		return nil
	}
	_, err := catalog.Apply(ctx, remotes, nil, time.Now())
	return err
}

func (s *aiPlaylistService) managementPlaylists(ctx context.Context) ([]aiPlaylist, error) {
	playlists, err := s.organizer.managementPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	if err := syncManagementCatalog(ctx, s.catalog, playlists); err != nil {
		return nil, fmt.Errorf("同步歌单目标失败: %w", err)
	}
	if err := applyPlaylistThemes(ctx, s.catalog, playlists); err != nil {
		return nil, err
	}
	return playlists, nil
}
