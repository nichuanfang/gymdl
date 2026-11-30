package web

import (
	"context"
	"crypto/md5"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nichuanfang/gymdl/config"
)

func TestNavidromeCoverRequestsThePreviewSizeAndRejectsNonImages(t *testing.T) {
	var gotSize string
	imageOK := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !imageOK {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("nope"))
			return
		}
		if r.URL.Path != "/rest/getCoverArt.view" {
			t.Errorf("path = %s", r.URL.Path)
		}
		query := r.URL.Query()
		gotSize = query.Get("size")
		sum := md5.Sum([]byte("secret" + query.Get("s")))
		if query.Get("u") != "user" || query.Get("t") != fmt.Sprintf("%x", sum) || query.Get("id") != "song-1" {
			t.Errorf("cover query = %s", query.Encode())
		}
		w.Header().Set("Content-Type", "image/png")
		_ = png.Encode(w, image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	}))
	defer server.Close()
	cfg := &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "secret"}
	body, contentType, err := navidromeCover(context.Background(), cfg, server.Client(), "song-1", 300)
	if err != nil {
		t.Fatal(err)
	}
	if gotSize != "300" || contentType != "image/png" || len(body) == 0 {
		t.Fatalf("size %s type %s bytes %d", gotSize, contentType, len(body))
	}
	imageOK = false
	if _, _, err := navidromeCover(context.Background(), cfg, server.Client(), "song-1", 300); err == nil {
		t.Fatal("non-image cover was accepted")
	}
	if _, _, err := navidromeCover(context.Background(), cfg, server.Client(), "../song", 300); err == nil {
		t.Fatal("unsafe id was accepted")
	}
}
