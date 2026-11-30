package bot

import (
	"image"
	_ "image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
)

func TestAssignmentReviewSpecimensUseProductionCards(t *testing.T) {
	specimens := assignmentReviewSpecimens("https://webapp.example.com")
	if len(specimens) < 14 {
		t.Fatalf("specimens = %d", len(specimens))
	}
	seen := map[string]bool{}
	for _, specimen := range specimens {
		text, markup, preview := specimen.card()
		if strings.TrimSpace(text) == "" {
			t.Fatalf("%s rendered an empty card", specimen.label)
		}
		if specimen.token != "" && (markup == nil || len(markup.InlineKeyboard) == 0) {
			t.Fatalf("%s has no buttons", specimen.label)
		}
		seen[specimen.label] = true
		if strings.Contains(specimen.label, "手动选歌单") || strings.Contains(specimen.label, "重发") {
			if !strings.Contains(preview, "platform=netease") || !strings.Contains(preview, "param%3D500y500") && !strings.Contains(preview, "param=500y500") {
				t.Fatalf("%s preview = %s", specimen.label, preview)
			}
		}
		if strings.Contains(specimen.label, "AI 建议") && preview != "" {
			t.Fatalf("loading card exposed a preview: %s", preview)
		}
	}
	for _, label := range []string{"首次读取", "写入失败与重试", "会话过期", "旧卡已停用"} {
		if !seen[label] {
			t.Fatalf("missing specimen %s", label)
		}
	}
}

func TestPlaylistAssignmentConfirmIsSingleUse(t *testing.T) {
	app := &BotApp{playlistAssignments: map[string]pendingPlaylistAssignment{
		"once": {token: "once", song: unplaylistSong{ID: "song-1"}, selectionComplete: true, selectedPlaylists: []string{"甲"}, expiresAt: time.Now().Add(time.Hour)},
	}}
	if _, ok := app.beginPlaylistAssignment("once"); !ok {
		t.Fatal("first confirmation did not start")
	}
	if _, ok := app.beginPlaylistAssignment("once"); ok {
		t.Fatal("duplicate confirmation started another write")
	}
}

func TestGeneratedPreviewPageServesADecodableCover(t *testing.T) {
	const cover = "https://p2.music.126.net/ZGffiDQZrGj5s_hnR1CNbg==/109951165566379710.jpg?param=500y500"
	preview := discoveryTrackPreviewURL(discovery.Track{
		Platform: "netease", ID: "186016", Title: "Get Up", Artist: "阿肆", Album: "预谋邂逅",
		CoverURL: cover, Duration: 200,
	}, "https://webapp.example.com", true)
	parsed, err := url.Parse(preview)
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/discovery/music-preview", web.HandleMusicPreview)
	request := httptest.NewRequest(http.MethodGet, parsed.Path+"?"+parsed.RawQuery, nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("generated preview status = %d body %s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	const imageURL = "https://p2.music.126.net/ZGffiDQZrGj5s_hnR1CNbg==/109951165566379710.jpg?param=500y500"
	if !strings.Contains(body, imageURL) || !strings.Contains(body, `content="500"`) {
		t.Fatalf("preview page did not expose the 500 image:\n%s", body)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	imageResponse, err := client.Get(imageURL)
	if err != nil {
		t.Fatal(err)
	}
	defer imageResponse.Body.Close()
	if imageResponse.StatusCode != http.StatusOK {
		t.Fatalf("cover status = %d", imageResponse.StatusCode)
	}
	decoded, _, err := image.Decode(imageResponse.Body)
	if err != nil {
		t.Fatal(err)
	}
	bounds := decoded.Bounds()
	if bounds.Dx() < 64 || bounds.Dy() < 64 {
		t.Fatalf("decoded cover is %dx%d", bounds.Dx(), bounds.Dy())
	}
}

func TestLibrarySongPreviewOmitsProviderArtwork(t *testing.T) {
	song := unplaylistSong{ID: "library-song", Title: "无封面", Artist: "验收"}
	preview := playlistAssignmentPreviewURL(song, "https://webapp.example.com")
	parsed, err := url.Parse(preview)
	if err != nil || parsed.Query().Get("platform") != "library" || parsed.Query().Get("id") != "library-song" {
		t.Fatalf("library preview = %q err=%v", preview, err)
	}
	missing := playlistAssignmentPreviewURL(unplaylistSong{ID: "not an id", Title: "无封面", Artist: "验收"}, "https://webapp.example.com")
	if missing != "" {
		t.Fatalf("unsafe library id produced %q", missing)
	}
	plain := pendingPlaylistAssignment{song: unplaylistSong{ID: "not an id", Title: "无封面", Artist: "验收"}, playlistAssist: true}
	text := formatPlaylistAssignment(plain)
	markup := playlistAssignmentMarkup(plain)
	if !strings.Contains(text, "无封面") || markup == nil || len(markup.InlineKeyboard) == 0 {
		t.Fatalf("card without a cover = %q buttons=%v", text, markup)
	}
}
