package music

import (
	"errors"
	"os/exec"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/processor"
)

/* ---------------------- 结构体与构造方法 ---------------------- */

type SpotifyProcessor struct {
	cfg     *config.Config
	tempDir string
	songs   []*SongInfo
}

// Init  初始化
func (p *SpotifyProcessor) Init(cfg *config.Config) {
	p.cfg = cfg
	p.songs = make([]*SongInfo, 0)
	p.tempDir = processor.BuildOutputDir(SpotifyTempDir)
}

/* ---------------------- 基础接口实现 ---------------------- */

func (p *SpotifyProcessor) Name() processor.LinkType {
	return processor.LinkSpotify
}

func (p *SpotifyProcessor) Songs() []*SongInfo {
	return p.songs
}

var ErrSpotifyUnsupported = errors.New("Spotify 下载暂未实现，请改发 QQ 音乐、网易云或其他已支持平台的链接")

/* ------------------------ 下载逻辑 ------------------------ */
func (p *SpotifyProcessor) DownloadMusic(url string, callback func(string)) error {
	return ErrSpotifyUnsupported
}

func (p *SpotifyProcessor) DownloadCommand(url string) *exec.Cmd {
	return nil
}

func (p *SpotifyProcessor) BeforeTidy() error {
	return ErrSpotifyUnsupported
}

func (p *SpotifyProcessor) NeedRemoveDRM() bool {
	return false
}

func (p *SpotifyProcessor) DRMRemove() error {
	return ErrSpotifyUnsupported
}

func (p *SpotifyProcessor) TidyMusic() error {
	return ErrSpotifyUnsupported
}

func (p *SpotifyProcessor) EncryptedExts() []string {
	return nil
}

func (p *SpotifyProcessor) DecryptedExts() []string {
	return nil
}

/* ------------------------ 拓展方法 ------------------------ */
