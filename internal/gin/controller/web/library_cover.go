package web

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/musiccover"
	"github.com/nichuanfang/gymdl/utils"
)

func ValidLibraryCoverID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z') && !(char >= 'A' && char <= 'Z') && !(char >= '0' && char <= '9') && char != '-' && char != '_' {
			return false
		}
	}
	return true
}

// HandleLibraryCover proxies one Navidrome cover at the Telegram preview size.
// The song ID is not a credential, and the handler never forwards the caller's
// URL to Navidrome.
func HandleLibraryCover(c *gin.Context) {
	serveLibraryCover(c, c.Param("id"))
}

func serveLibraryCover(c *gin.Context, id string) {
	if !ValidLibraryCoverID(id) {
		c.Status(http.StatusBadRequest)
		return
	}
	cfg := GetWebConfig()
	if cfg == nil || cfg.PlaylistOrganizer == nil {
		c.Status(http.StatusNotFound)
		return
	}
	body, err := cacheLibraryThumbnail(c.Request.Context(), cfg.PlaylistOrganizer, id)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	servePreviewJPEG(c, body)
}

var libraryPreviewClient = &http.Client{
	Timeout: 4 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func WarmLibraryThumbnail(ctx context.Context, cfg *config.PlaylistOrganizerConfig, id string) error {
	_, err := cacheLibraryThumbnail(ctx, cfg, id)
	return err
}

// ReadLibraryArtwork retrieves the library cover at the size used for audio tags.
func ReadLibraryArtwork(ctx context.Context, cfg *config.PlaylistOrganizerConfig, id string) ([]byte, error) {
	body, _, err := navidromeCover(ctx, cfg, libraryPreviewClient, id, musiccover.Size)
	if err != nil {
		return nil, err
	}
	return encodePreviewJPEG(body, musiccover.Size)
}

func cacheLibraryThumbnail(ctx context.Context, cfg *config.PlaylistOrganizerConfig, id string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	key := fmt.Sprintf("%x:%s", sha256.Sum256([]byte(cfg.NavidromeURL+"\x00"+cfg.NavidromeUsername)), id)
	return libraryPreviewImages.get(ctx, key, musiccover.LibraryPreviewSize, func(ctx context.Context) ([]byte, error) {
		body, _, err := navidromeCover(ctx, cfg, libraryPreviewClient, id, musiccover.LibraryPreviewSize)
		if err != nil && ctx.Err() == nil {
			utils.DebugWithFormat("[Discovery] Navidrome thumbnail unavailable")
		}
		return body, err
	})
}

func navidromeCover(ctx context.Context, cfg *config.PlaylistOrganizerConfig, client *http.Client, id string, size int) ([]byte, string, error) {
	if cfg == nil || strings.TrimSpace(cfg.NavidromeURL) == "" || cfg.NavidromeUsername == "" || cfg.NavidromePassword == "" {
		return nil, "", fmt.Errorf("navidrome is not configured")
	}
	if !ValidLibraryCoverID(id) || size < 64 || size > 1000 {
		return nil, "", fmt.Errorf("invalid cover request")
	}
	if client == nil {
		client = http.DefaultClient
	}
	salt := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	sum := md5.Sum([]byte(cfg.NavidromePassword + salt))
	query := url.Values{
		"u": {cfg.NavidromeUsername}, "t": {fmt.Sprintf("%x", sum)}, "s": {salt},
		"v": {"1.16.1"}, "c": {"gymdl"}, "id": {id}, "size": {strconv.Itoa(size)},
	}
	endpoint := strings.TrimRight(cfg.NavidromeURL, "/") + "/rest/getCoverArt.view?" + query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("navidrome cover status %d", response.StatusCode)
	}
	contentType := response.Header.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(contentType), "image/") {
		return nil, "", fmt.Errorf("navidrome cover is not an image")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 2<<20+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) == 0 || len(body) > 2<<20 {
		return nil, "", fmt.Errorf("navidrome cover has an unexpected size")
	}
	return body, contentType, nil
}
