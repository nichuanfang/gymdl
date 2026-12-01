package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/disintegration/imaging"
	"github.com/gin-gonic/gin"
	"github.com/nichuanfang/gymdl/internal/musiccover"
	"github.com/nichuanfang/gymdl/internal/netease"
	"github.com/nichuanfang/gymdl/utils"
	"golang.org/x/sync/singleflight"
)

const (
	maxPreviewImageBytes = 2 << 20
	previewImageTTL      = 24 * time.Hour
)

var errInvalidPreviewImage = errors.New("invalid preview image")

// Keep separate limits so library prewarming cannot crowd out NetEase previews.
var neteasePreviewImages = newPreviewImages("data/web_state/netease-preview", 1024)
var libraryPreviewImages = newPreviewImages("data/web_state/library-preview", 4096)

type previewImages struct {
	dir       string
	maxFiles  int
	slots     chan struct{}
	flight    singleflight.Group
	mu        sync.Mutex
	writes    int
	nextSweep time.Time
}

func newPreviewImages(dir string, maxFiles int) *previewImages {
	return &previewImages{dir: dir, maxFiles: maxFiles, slots: make(chan struct{}, 4)}
}

func (c *previewImages) get(ctx context.Context, key string, size int, fetch func(context.Context) ([]byte, error)) ([]byte, error) {
	filename := filepath.Join(c.dir, fmt.Sprintf("%x.jpg", sha256.Sum256([]byte(key))))
	if body, fresh := readPreviewImage(filename); fresh {
		return body, nil
	}
	select {
	case result := <-c.flight.DoChan(key, func() (any, error) {
		stale, fresh := readPreviewImage(filename)
		if fresh {
			return stale, nil
		}
		select {
		case c.slots <- struct{}{}:
			defer func() { <-c.slots }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		raw, err := fetch(ctx)
		if err == nil {
			var body []byte
			body, err = encodePreviewJPEG(raw, size)
			if err == nil {
				c.save(filename, body)
				return body, nil
			}
		}
		if len(stale) != 0 {
			return stale, nil
		}
		return nil, err
	}):
		if result.Err != nil {
			return nil, result.Err
		}
		return result.Val.([]byte), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func readPreviewImage(filename string) ([]byte, bool) {
	info, err := os.Stat(filename)
	if err != nil || info.Size() <= 0 || info.Size() > maxPreviewImageBytes {
		return nil, false
	}
	body, err := os.ReadFile(filename)
	return body, err == nil && time.Since(info.ModTime()) < previewImageTTL
}

func (c *previewImages) save(filename string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.MkdirAll(c.dir, 0700); err != nil {
		return
	}
	if time.Now().After(c.nextSweep) || c.writes >= max(1, c.maxFiles/10) {
		c.prune()
		c.nextSweep = time.Now().Add(time.Minute)
		c.writes = 0
	}
	file, err := os.CreateTemp(c.dir, ".cover-*")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(body)
	if closeErr := file.Close(); writeErr == nil && closeErr == nil {
		if os.Rename(file.Name(), filename) == nil {
			c.writes++
		}
	}
}

func (c *previewImages) prune() {
	entries, err := os.ReadDir(c.dir)
	if err != nil || len(entries) < c.maxFiles {
		return
	}
	var images []os.FileInfo
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && filepath.Ext(info.Name()) == ".jpg" {
			images = append(images, info)
		}
	}
	sort.Slice(images, func(i, j int) bool { return images[i].ModTime().Before(images[j].ModTime()) })
	for _, image := range images[:max(0, len(images)-c.maxFiles*9/10)] {
		_ = os.Remove(filepath.Join(c.dir, image.Name()))
	}
}

func encodePreviewJPEG(raw []byte, size int) ([]byte, error) {
	dim, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || dim.Width <= 0 || dim.Height <= 0 || int64(dim.Width)*int64(dim.Height) > 4000000 {
		return nil, errInvalidPreviewImage
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidPreviewImage
	}
	if dim.Width != size || dim.Height != size {
		img = imaging.Fill(img, size, size, imaging.Center, imaging.Box)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 82}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

var neteasePreviewClient = &http.Client{
	Timeout: 2500 * time.Millisecond,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func handleNeteasePreviewImage(c *gin.Context, id string) {
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil || !netease.ValidSongID(id) {
		c.Status(http.StatusBadRequest)
		return
	}
	artwork := netease.CoverURLFromPictureID(number)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 6*time.Second)
	defer cancel()
	body, err := neteasePreviewImages.get(ctx, id, musiccover.Size, func(ctx context.Context) ([]byte, error) {
		return fetchNeteasePreviewImage(ctx, neteasePreviewClient, artwork)
	})
	if err != nil {
		utils.DebugWithFormat("[Discovery] NetEase preview image unavailable")
		c.Status(http.StatusBadGateway)
		return
	}
	servePreviewJPEG(c, body)
}

func fetchNeteasePreviewImage(ctx context.Context, client *http.Client, artwork string) ([]byte, error) {
	u, err := url.Parse(artwork)
	if err != nil {
		return nil, err
	}
	for _, host := range []string{"p2.music.126.net", "p1.music.126.net"} {
		u.Host = host
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		var body []byte
		if resp.StatusCode == http.StatusOK {
			body, err = io.ReadAll(io.LimitReader(resp.Body, maxPreviewImageBytes+1))
		}
		resp.Body.Close()
		if err == nil && len(body) > 0 && len(body) <= maxPreviewImageBytes {
			if _, _, err := image.DecodeConfig(bytes.NewReader(body)); err == nil {
				return body, nil
			}
		}
	}
	return nil, errInvalidPreviewImage
}

func servePreviewJPEG(c *gin.Context, body []byte) {
	c.Header("Cache-Control", "public, max-age=86400")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "image/jpeg", body)
}
