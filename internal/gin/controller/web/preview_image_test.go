package web

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/musiccover"
)

type previewTransport func(*http.Request) (*http.Response, error)

func (f previewTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNetEasePreviewImageRetriesAlternateCDNAndCachesJPEG(t *testing.T) {
	const target = "/api/discovery/music-preview?image=netease&id=109951165566379710"
	dir := t.TempDir()
	oldClient, oldCache := neteasePreviewClient, neteasePreviewImages
	t.Cleanup(func() { neteasePreviewClient, neteasePreviewImages = oldClient, oldCache })
	neteasePreviewImages = newPreviewImages(dir, 10)
	var hosts []string
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 640, 480))); err != nil {
		t.Fatal(err)
	}
	neteasePreviewClient = &http.Client{Transport: previewTransport(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Hostname())
		if r.URL.Query().Get("param") != "500y500" {
			t.Errorf("unexpected CDN query %v", r.URL.Query())
		}
		if r.URL.Hostname() == "p2.music.126.net" {
			return nil, errors.New("CDN unavailable")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(pngData.Bytes()))}, nil
	})}
	router := gin.New()
	router.GET("/api/discovery/music-preview", HandleMusicPreview)
	request := func() {
		t.Helper()
		out := httptest.NewRecorder()
		router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, target, nil))
		assertPreviewJPEG(t, out, musiccover.Size)
	}
	request()
	neteasePreviewImages = newPreviewImages(dir, 10)
	request()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("cached images = %d, err = %v", len(entries), err)
	}
	earlier := time.Now().Add(-2 * previewImageTTL)
	if err := os.Chtimes(filepath.Join(dir, entries[0].Name()), earlier, earlier); err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 || hosts[0] != "p2.music.126.net" || hosts[1] != "p1.music.126.net" {
		t.Fatalf("CDN requests = %v", hosts)
	}
	neteasePreviewClient = &http.Client{Transport: previewTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("CDN unavailable")
	})}
	request()
}

func TestLibraryThumbnailPrewarmServesJPEGThroughPublicPreviewPath(t *testing.T) {
	oldCache, oldConfig := libraryPreviewImages, GetWebConfig()
	dir := t.TempDir()
	libraryPreviewImages = newPreviewImages(dir, 10)
	t.Cleanup(func() {
		libraryPreviewImages = oldCache
		SetWebConfig(oldConfig)
	})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/getCoverArt.view" || r.URL.Query().Get("id") != "al-album" {
			t.Errorf("unexpected Navidrome cover request")
		}
		w.Header().Set("Content-Type", "image/png")
		_ = png.Encode(w, image.NewNRGBA(image.Rect(0, 0, 160, 160)))
	}))
	defer upstream.Close()
	cfg := &config.PlaylistOrganizerConfig{NavidromeURL: upstream.URL, NavidromeUsername: "test", NavidromePassword: "test"}
	SetWebConfig(&config.Config{PlaylistOrganizer: cfg})
	if err := WarmLibraryThumbnail(t.Context(), cfg, "al-album"); err != nil {
		t.Fatal(err)
	}
	upstream.Close()
	libraryPreviewImages = newPreviewImages(dir, 10)
	router := gin.New()
	router.GET("/api/discovery/music-preview", HandleMusicPreview)
	out := httptest.NewRecorder()
	router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/api/discovery/music-preview?id=al-album&image=library", nil))
	assertPreviewJPEG(t, out, musiccover.LibraryPreviewSize)
	for _, invalid := range []string{"?image=library&id=../album", "?image=netease&id=0", "?image=netease&id=12&url=outside.example", "?image=netease&id=12&id=13"} {
		out := httptest.NewRecorder()
		router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/api/discovery/music-preview"+invalid, nil))
		if out.Code != http.StatusBadRequest {
			t.Errorf("invalid image request %q returned %d", invalid, out.Code)
		}
	}
}

func assertPreviewJPEG(t *testing.T, out *httptest.ResponseRecorder, size int) {
	t.Helper()
	if out.Code != http.StatusOK || out.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("preview = %d %q", out.Code, out.Header().Get("Content-Type"))
	}
	dim, err := jpeg.DecodeConfig(bytes.NewReader(out.Body.Bytes()))
	if err != nil || dim.Width != size || dim.Height != size {
		t.Fatalf("JPEG dimensions = %dx%d, err = %v", dim.Width, dim.Height, err)
	}
}
