package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/core"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
	"go.senan.xyz/taglib"
)

func (app *BotApp) accompanimentArtwork(ctx context.Context, file *web.FileEntry) []byte {
	if file == nil {
		return nil
	}
	if library := app.accompanimentLibrary(); library != nil {
		id := library.Covers[libraryCoverPath(file.Path)]
		if web.ValidLibraryCoverID(id) {
			if cover, err := web.ReadLibraryArtwork(ctx, app.cfg.PlaylistOrganizer, id); err == nil {
				return cover
			}
		}
	}
	// Some library files have embedded artwork before Navidrome indexes them.
	if _, err := web.CurrentLibraryAudioPathContext(ctx, app.cfg, *file); err != nil {
		return nil
	}
	source, cleanup, err := web.MaterializeLibraryAudio(ctx, app.cfg, *file)
	if err != nil {
		return nil
	}
	if cleanup != nil {
		defer cleanup()
	}
	raw, err := taglib.ReadImage(source)
	if err != nil || len(raw) == 0 || len(raw) > 10<<20 {
		return nil
	}
	dim, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || dim.Width <= 0 || dim.Height <= 0 || int64(dim.Width)*int64(dim.Height) > 16_000_000 {
		return nil
	}
	cover, _ := utils.ResizeMusicCover(raw)
	return cover
}

// storeAccompanimentAudio copies the delivered track into the configured
// library. The original staging file remains available if storage fails.
func storeAccompanimentAudio(cfg *config.Config, song *music.SongInfo, source string, cover []byte) (destination string, deferred bool, err error) {
	if cfg == nil || cfg.Tidy == nil || song == nil {
		return "", false, fmt.Errorf("整理配置不可用")
	}
	if source == "" {
		return "", false, fmt.Errorf("伴奏文件不存在")
	}
	name := accompanimentLibraryFileName(song)
	// Keep the playable result intact while preparing tags and the final file name.
	dir, err := os.MkdirTemp(filepath.Dir(source), "ingest-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(dir)
	namedSource := filepath.Join(dir, name)
	if err := copyAccompanimentFile(source, namedSource); err != nil {
		return "", false, err
	}
	if err := music.WriteTags(song, namedSource); err != nil {
		return "", false, err
	}
	if len(cover) > 0 {
		if err := taglib.WriteImage(namedSource, cover); err != nil {
			return "", false, err
		}
	}
	switch cfg.Tidy.Mode {
	case 1:
		if strings.TrimSpace(cfg.Tidy.DistDir) == "" {
			return "", false, fmt.Errorf("本地整理目录未配置")
		}
		if err := os.MkdirAll(cfg.Tidy.DistDir, 0755); err != nil {
			return "", false, fmt.Errorf("创建曲库目录失败: %w", err)
		}
		dst := filepath.Join(cfg.Tidy.DistDir, name)
		if err := copyAccompanimentFile(namedSource, dst); err != nil {
			return "", false, err
		}
		return dst, false, nil
	case 2:
		if core.GlobalWebDAV == nil {
			return "", false, fmt.Errorf("WebDAV 未初始化")
		}
		remoteDir := path.Join(accompanimentDirectoryPart(song.SongArtists), accompanimentDirectoryPart(song.SongAlbum))
		item, err := core.GlobalWebDAV.UploadOrStage(namedSource, remoteDir)
		if errors.Is(err, core.ErrWebDAVDeferred) && item != nil {
			core.GlobalWebDAV.Outbox.SetPendingUploadMetadata(item.ID, song.SongName, song.SongArtists, song.SongAlbum)
			return path.Join(item.RemoteDir, item.FileName), true, nil
		}
		if err != nil {
			return "", false, fmt.Errorf("上传伴奏失败: %w", err)
		}
		return path.Join(remoteDir, name), false, nil
	default:
		return "", false, fmt.Errorf("不支持的整理模式: %d", cfg.Tidy.Mode)
	}
}

func accompanimentDirectoryPart(value string) string {
	value = strings.TrimSpace(utils.SanitizeFileName(value))
	if value == "." || value == ".." {
		return "_"
	}
	return value
}

func accompanimentLibraryFileName(song *music.SongInfo) string {
	if song == nil {
		return "accompaniment.mp3"
	}
	artist := strings.TrimSpace(song.SongArtists)
	title := strings.TrimSpace(song.SongName)
	if title == "" {
		return "accompaniment.mp3"
	}
	// Keep the pronunciation format used by the library while avoiding a
	// "（伴奏）（伴奏）" suffix when the caller already labelled the song.
	title = strings.TrimSuffix(title, "（伴奏）")
	title = strings.TrimSuffix(title, "(伴奏)")
	title = strings.TrimSpace(title)
	if artist != "" && !strings.HasPrefix(title, artist+" - ") {
		title = artist + " - " + title
	}
	return utils.SanitizeFileName(utils.TruncateString(title, 80)) + "（伴奏）.mp3"
}

func copyAccompanimentFile(source, destination string) error {
	if source == destination {
		return nil
	}
	info, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("读取伴奏文件失败: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("伴奏文件格式无效")
	}
	if _, err = os.Stat(destination); err == nil {
		return fmt.Errorf("目标文件已存在: %s", filepath.Base(destination))
	}
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("打开伴奏失败: %w", err)
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("创建曲库文件失败: %w", err)
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("复制伴奏失败: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("写入伴奏失败: %w", closeErr)
	}
	return nil
}
