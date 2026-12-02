package web

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/core"
)

// ErrLibraryAudioUpload means the rewritten file did not replace the remote object.
// The remote bytes may be incomplete, so callers must not update derived indexes.
var ErrLibraryAudioUpload = errors.New("曲库文件上传失败，远程文件可能不完整")

// RewriteLibraryAudio checks the scanned version, then applies mutate to that file.
// Local libraries are changed in place. WebDAV files are rewritten on a temporary copy
// and uploaded back to the same path; a failed upload is not queued elsewhere.
func RewriteLibraryAudio(ctx context.Context, cfg *config.Config, file FileEntry, mutate func(localPath string) error) error {
	if cfg == nil || cfg.Tidy == nil {
		return fmt.Errorf("整理目录尚未配置")
	}
	if _, err := CurrentLibraryAudioPathContext(ctx, cfg, file); err != nil {
		return err
	}
	if cfg.Tidy.Mode != 2 {
		full, err := localSafePath(cfg.Tidy.DistDir, file.Path)
		if err != nil {
			return err
		}
		return mutate(full)
	}
	local, cleanup, err := MaterializeLibraryAudio(ctx, cfg, file)
	if err != nil {
		return err
	}
	if cleanup != nil {
		defer cleanup()
	}
	if err := mutate(local); err != nil {
		return err
	}
	remote, err := remoteSafePath(webDAVDirectory(cfg), file.Path)
	if err != nil {
		return err
	}
	if core.GlobalWebDAV == nil || core.GlobalWebDAV.Client == nil {
		return fmt.Errorf("WebDAV 未初始化")
	}
	body, err := os.Open(local)
	if err != nil {
		return err
	}
	defer body.Close()
	if err := core.GlobalWebDAV.ClientWithContext(ctx).WriteStream(remote, body, 0o644); err != nil {
		return ErrLibraryAudioUpload
	}
	return nil
}
