package bot

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/core"
	"github.com/nichuanfang/gymdl/processor/music"
	"github.com/nichuanfang/gymdl/utils"
)

// storeAccompanimentAudio copies the delivered track into the configured
// library. The Telegram audio remains available even if this operation fails.
func storeAccompanimentAudio(cfg *config.Config, song *music.SongInfo, source string) (string, error) {
	if cfg == nil || cfg.Tidy == nil || song == nil {
		return "", fmt.Errorf("整理配置不可用")
	}
	if source == "" {
		return "", fmt.Errorf("伴奏文件不存在")
	}
	name := accompanimentLibraryFileName(song)
	switch cfg.Tidy.Mode {
	case 1:
		if strings.TrimSpace(cfg.Tidy.DistDir) == "" {
			return "", fmt.Errorf("本地整理目录未配置")
		}
		if err := os.MkdirAll(cfg.Tidy.DistDir, 0755); err != nil {
			return "", fmt.Errorf("创建曲库目录失败: %w", err)
		}
		dst := filepath.Join(cfg.Tidy.DistDir, name)
		if err := copyAccompanimentFile(source, dst); err != nil {
			return "", err
		}
		return dst, nil
	case 2:
		if core.GlobalWebDAV == nil {
			return "", fmt.Errorf("WebDAV 未初始化")
		}
		remoteDir := path.Join(utils.SanitizeFileName(song.SongArtists), utils.SanitizeFileName(song.SongAlbum))
		pending, err := core.GlobalWebDAV.UploadOrStage(source, remoteDir)
		if err != nil && err != core.ErrWebDAVDeferred {
			return "", fmt.Errorf("上传伴奏失败: %w", err)
		}
		if err == core.ErrWebDAVDeferred && pending != nil && core.GlobalWebDAV.Outbox != nil {
			core.GlobalWebDAV.Outbox.SetPendingUploadMetadata(pending.ID, song.SongName, song.SongArtists, song.SongAlbum)
			return path.Join(remoteDir, name), nil
		}
		return path.Join(remoteDir, name), nil
	default:
		return "", fmt.Errorf("不支持的整理模式: %d", cfg.Tidy.Mode)
	}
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
	name := title + "（伴奏）"
	if artist != "" {
		name = artist + " - " + title + "（伴奏）"
	}
	name = utils.SanitizeFileName(utils.TruncateString(name, 180))
	if filepath.Ext(name) == "" {
		ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(song.FileExt), "."))
		if ext == "" {
			ext = "mp3"
		}
		name += "." + ext
	}
	return name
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
