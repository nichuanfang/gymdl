package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/musicrag"
)

// playlistPreviewTransport only permits model requests and library reads. It
// fails closed even if a future preview path accidentally starts writing.
type playlistPreviewTransport struct{ base http.RoundTripper }

func (p playlistPreviewTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	allowed := r.Method == http.MethodGet
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case "/v1/chat/completions", "/v1/embeddings", "/chat/completions", "/embeddings", "/query", "/vectors/fetch", "/auth/login":
			allowed = true
		case "/api/StartActionAndWait":
			if r.GetBody == nil {
				break
			}
			body, err := r.GetBody()
			if err != nil {
				break
			}
			var action oliveTinActionRequest
			err = json.NewDecoder(body).Decode(&action)
			body.Close()
			allowed = err == nil && (action.ActionID == "check_missing_tracks" || action.ActionID == "playlist_tracks")
		}
	}
	if !allowed {
		return nil, fmt.Errorf("preview blocked a non-read operation")
	}
	return p.base.RoundTrip(r)
}

// Exercise the real conversation model and production playlist tool schemas.
// Every action is intercepted, so this cannot send messages or write playlists.
func TestAIPlaylistLiveNaturalLanguageRouting(t *testing.T) {
	configPath := os.Getenv("GYMDL_PLAYLIST_LIVE_CONFIG")
	if configPath == "" {
		t.Skip("explicit live config required")
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal("read live config failed")
	}
	var cfg config.Config
	if yaml.Unmarshal(data, &cfg) != nil || cfg.AI == nil {
		t.Fatal("invalid live config")
	}
	for _, tc := range []struct {
		text, operation string
		count           int
		terms           []string
	}{
		{"创建一张歌单，叫恋爱了，要8首甜甜的中文歌，不要苦情，不要现场版", "create", 8, []string{"甜", "中文", "不要苦情", "不要现场"}},
		{"先找6首雨夜开车听的粤语老歌，不要陈奕迅，先看看，别创建歌单", "suggest", 6, []string{"粤语", "陈奕迅", "雨夜"}},
		{"给夜间散步这张歌单补5首温柔的中文歌，保留原来的歌，不要现场版", "append", 5, []string{"温柔", "中文", "不要现场"}},
		{"创建一张歌单叫夏天的风，像这首歌 晴天 - 周杰伦，6首，不要周杰伦的歌，不要现场版", "create", 6, []string{"不要周杰伦", "不要现场"}},
	} {
		t.Run(tc.operation+fmt.Sprint(tc.count), func(t *testing.T) {
			store, err := aichat.OpenStore(filepath.Join(t.TempDir(), "chat.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			registry := aichat.NewSkillRegistry([]string{"../../skills"}, cfg.AI.EnabledSkills)
			app := &BotApp{}
			tools := app.aiTools()
			calls := 0
			for i := range tools {
				name := tools[i].Name
				tools[i].Run = func(ctx context.Context, args map[string]any) (string, error) {
					if name != "manage_playlist" {
						t.Errorf("unexpected action tool: %s", name)
						return `{"opened":false,"wrote":false}`, nil
					}
					calls++
					if stringArg(args, "operation") != tc.operation {
						t.Error("incorrect playlist operation")
					}
					if strings.Contains(tc.text, "像这首歌") && (stringArg(args, "seed_title") != "晴天" || stringArg(args, "seed_artist") != "周杰伦") {
						t.Error("reference track was not passed as structured seed identity")
					}
					n, err := playlistCount(args)
					if err != nil || n != tc.count {
						t.Errorf("explicit count not preserved: got %d want %d", n, tc.count)
					}
					request := playlistRequestFromTurn(ctx, stringArg(args, "request"), stringArg(args, "seed_title"))
					for _, term := range tc.terms {
						if !strings.Contains(request, term) {
							t.Errorf("request lost a constraint %q: %q", term, request)
						}
					}
					return `{"opened":true,"wrote":false,"confirm":"预览已打开，用户在卡片确认后才修改"}`, nil
				}
			}
			tools = append(tools, registry.Tool())
			engine, err := aichat.NewEngine(cfg.AI, store, aichat.HistorySource{}, registry, tools, nil)
			if err != nil {
				t.Fatal("engine initialization failed")
			}
			_, err = engine.Respond(withAIPlaylistUserRequest(t.Context(), tc.text), aichat.TurnInput{UserID: 1, ChatID: 1, Text: tc.text})
			if err != nil {
				t.Fatal("live conversation failed")
			}
			if calls != 1 {
				t.Errorf("playlist calls=%d want 1", calls)
			}
		})
	}
}

// TestAIPlaylistLivePreview is intentionally opt-in: it spends model tokens,
// uses a disposable SQLite snapshot, and never creates or changes a playlist.
func TestAIPlaylistLivePreview(t *testing.T) {
	configPath, dbPath := os.Getenv("GYMDL_PLAYLIST_LIVE_CONFIG"), os.Getenv("GYMDL_PLAYLIST_LIVE_DB")
	if configPath == "" || dbPath == "" {
		t.Skip("explicit live config and disposable database snapshot required")
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal("read live config failed")
	}
	var cfg config.Config
	if yaml.Unmarshal(data, &cfg) != nil || cfg.AI == nil || cfg.AIPlaylist == nil {
		t.Fatal("invalid live config")
	}
	playlistCfg := *cfg.AIPlaylist
	playlistCfg.PlaylistSize = 12
	if playlistCfg.CandidateCount < 150 {
		playlistCfg.CandidateCount = 150
	}
	if playlistCfg.EmbeddingModel == "" {
		playlistCfg.EmbeddingModel = "text-embedding-3-small"
	}
	if playlistCfg.PineconeNamespace == "" {
		playlistCfg.PineconeNamespace = "data-music"
	}
	organizer, err := newPlaylistOrganizerService(cfg.PlaylistOrganizer)
	if err != nil {
		t.Fatal("organizer initialization failed")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	var hosts map[string]string
	if raw := os.Getenv("GYMDL_PLAYLIST_LIVE_HOSTS"); raw != "" {
		if json.Unmarshal([]byte(raw), &hosts) != nil {
			t.Fatal("invalid live host map")
		}
	}
	dialer := &net.Dialer{Timeout: 20 * time.Second}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err == nil && hosts[host] != "" {
			address = net.JoinHostPort(hosts[host], port)
		}
		return dialer.DialContext(ctx, network, address)
	}
	client := &http.Client{Transport: playlistPreviewTransport{transport}, Timeout: 90 * time.Second}
	organizer.client = client
	service, err := newAIPlaylistServiceWithClient(cfg.AI, &playlistCfg, organizer, client, strings.TrimRight(playlistCfg.PineconeHost, "/"))
	if err != nil {
		t.Fatal("preview initialization failed")
	}
	store, err := musicrag.Open(dbPath)
	if err != nil {
		t.Fatal("snapshot initialization failed")
	}
	defer store.Close()
	service.stateTable = &musicRAGSink{store: store}
	cases := []struct {
		request, language string
		limit, maxArtist  int
		exclude           string
		yearFrom, yearTo  int
		allowEvidenceGap  bool
	}{
		{request: "下雨的深夜，一个人开车，想要12首粤语老歌，温柔但不要太伤感，不要现场版，不要陈奕迅，同一个歌手最多2首", language: "粤语", limit: 12, maxArtist: 2, exclude: "陈奕迅"},
		{request: "给我10首适合跑步的英文歌，前两首热身，中间逐渐提速，最后两首放松，不要现场版", language: "英语", limit: 10},
		{request: "睡前读书用，8首纯音乐，不要人声，也不要太激烈，钢琴和轻柔吉他都可以", limit: 8, allowEvidenceGap: true},
		{request: "今天工作很累，想听点温暖的中文歌，12首，不要失恋和苦情，不要现场，歌手丰富些", language: "中文", limit: 12},
		{request: "像这首歌 晴天 - 周杰伦\n六首中文歌，轻松一点，不要周杰伦，不要现场版", language: "中文", limit: 6, exclude: "周杰伦"},
		{request: "像这首歌 黑色毛衣 - 周杰伦\n6首中文歌，不要现场版", language: "中文", limit: 6},
		{request: "周末做饭时随便听听，别太吵，有点阳光和松弛感就好", limit: 12},
		{request: "想听八首1990到2000年之间的国语歌，不要现场版，同一歌手最多两首", language: "国语", limit: 8, maxArtist: 2, yearFrom: 1990, yearTo: 2000},
	}
	for _, tc := range cases {
		t.Run(tc.request, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), aiPlaylistRunTimeout)
			defer cancel()
			start := time.Now()
			draft, err := service.previewAIPlaylist(ctx, aiPlaylist{}, tc.request, nil)
			if err != nil {
				if tc.allowEvidenceGap && strings.Contains(err.Error(), "人工确认无人声") {
					t.Logf("RESULT duration=%s expected_evidence_gap=true", time.Since(start).Round(time.Second))
					return
				}
				diagnostic := err.Error()
				for _, secret := range []string{cfg.AI.ApiKey, cfg.AIPlaylist.EmbeddingAPIKey, cfg.AIPlaylist.PineconeAPIKey, cfg.PlaylistOrganizer.NavidromePassword} {
					if secret != "" {
						diagnostic = strings.ReplaceAll(diagnostic, secret, "[redacted]")
					}
				}
				diagnostic = regexp.MustCompile(`https?://[^\s"<>]+`).ReplaceAllString(diagnostic, "[endpoint]")
				t.Errorf("preview failed after %s: %s", time.Since(start).Round(time.Second), diagnostic)
				return
			}
			byID := map[string]aiPlaylistCandidate{}
			for _, c := range draft.Candidates {
				byID[c.ID] = c
			}
			t.Logf("RESULT candidates=%d selected=%d duration=%s intro=%s", len(draft.Candidates), len(draft.Plan.Playlist), time.Since(start).Round(time.Second), draft.Plan.Intro)
			if len(draft.Plan.Playlist) == 0 || len(draft.Plan.Playlist) > tc.limit {
				t.Errorf("selection count outside requested bounds: %d", len(draft.Plan.Playlist))
			}
			if tc.limit < playlistCfg.PlaylistSize && draft.Semantic.Constraints.Count != tc.limit {
				t.Errorf("natural-language count was not preserved: got=%d want=%d", draft.Semantic.Constraints.Count, tc.limit)
			}
			constraints := aiPlaylistSemanticQuery{Constraints: playlistConstraints{MaxPerArtist: tc.maxArtist, YearFrom: tc.yearFrom, YearTo: tc.yearTo}}
			if tc.language != "" {
				constraints.Constraints.Languages = []string{tc.language}
			}
			if tc.exclude != "" {
				constraints.Constraints.ExcludeArtists = []string{tc.exclude}
			}
			if !strings.Contains(tc.request, "随便听听") && !tc.allowEvidenceGap {
				constraints.Constraints.ExcludeLive = true
			}
			if verified := enforcePlaylistConstraints(draft.Plan, draft.Candidates, constraints, tc.limit); len(verified.Playlist) != len(draft.Plan.Playlist) {
				t.Error("output violates independently specified scenario constraints")
			}
			for i, item := range draft.Plan.Playlist {
				c := byID[item.ID]
				if strings.TrimSpace(item.Reason) == "" {
					t.Errorf("song %q has no request-specific reason", c.Title)
				}
				if tc.allowEvidenceGap && !candidateInstrumental(c) {
					t.Error("instrumental preview contains an unverified track")
				}
				t.Logf("%02d %s / %s [%s] — %s", i+1, c.Title, c.Artist, c.Language, item.Reason)
			}
		})
	}
}
