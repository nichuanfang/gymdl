package monitor

import (
	"strings"

	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
)

func formatIngestionNotification(song *music.SongInfo) string {
	lines := []string{"🎉 <b>入库成功！</b>", "", "歌曲: " + utils.EscapeHTML(utils.TruncateString(song.SongName, 80))}
	if artist := strings.TrimSpace(song.SongArtists); artist != "" {
		lines = append(lines, "艺人: "+utils.EscapeHTML(utils.TruncateString(artist, 80)))
	}
	if album := strings.TrimSpace(song.SongAlbum); album != "" {
		lines = append(lines, "专辑: "+utils.EscapeHTML(utils.TruncateString(album, 80)))
	}
	if quality := utils.AudioQualityLine(song.FileExt, song.Bitrate, song.MusicSize); quality != "" {
		lines = append(lines, quality)
	}
	lines = append(lines, "", "入库状态: "+utils.EscapeHTML(tidyStorageLabel(song.Tidy)))
	return strings.Join(lines, "\n")
}
