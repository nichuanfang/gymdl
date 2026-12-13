package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/musicrag"
)

func TestPlaylistPreviewExcludesOldTracksInsideVectorQuery(t *testing.T) {
	excluded := []string{"old-a", "old-b"}
	queries := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			var request struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			if strings.Contains(request.Messages[0].Content, "vector_query") {
				writeChatResponse(t, w, `{"vector_query":"温暖爵士","prefer_instrumental":false}`)
			} else if strings.Contains(request.Messages[0].Content, "质检") {
				writeChatResponse(t, w, `{"drop":[]}`)
			} else {
				writeChatResponse(t, w, `{"playlist":[{"id":"fresh"}],"intro":"新的爵士候选"}`)
			}
		case "/v1/embeddings":
			writeJSON(t, w, map[string]any{"data": []any{map[string]any{"index": 0, "embedding": make([]float32, 1536)}}})
		case "/query":
			queries++
			var body struct {
				Filter struct {
					ID struct {
						NotIn []string `json:"$nin"`
					} `json:"id"`
				} `json:"filter"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body.Filter.ID.NotIn) != 2 {
				t.Errorf("exclusion missing before topK: %+v", body)
				writeJSON(t, w, map[string]any{"matches": []any{map[string]any{"score": 0.9, "metadata": map[string]any{"id": "old-a", "title": "旧歌"}}}})
				return
			}
			writeJSON(t, w, map[string]any{"matches": []any{map[string]any{"score": 0.9, "metadata": map[string]any{"id": "fresh", "title": "新歌", "artist": "乙", "language": "国语"}}}})
		case "/api/StartActionAndWait":
			writeJSON(t, w, map[string]any{"logEntry": map[string]any{"exitCode": 0, "stdout": "[]"}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	organizer, err := newPlaylistOrganizerService(&config.PlaylistOrganizerConfig{OliveTinURL: server.URL, NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "key"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := newAIPlaylistServiceWithClient(&config.AIConfig{BaseUrl: server.URL + "/v1", ApiKey: "key", Model: "model", RequestTimeoutSeconds: 5}, &config.AIPlaylistConfig{PineconeNamespace: "ns", PineconeAPIKey: "key", EmbeddingModel: "model", CandidateCount: 2, PlaylistSize: 2}, organizer, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := service.previewAIPlaylist(context.Background(), aiPlaylist{}, "温暖爵士", excluded)
	if err != nil || len(draft.Plan.Playlist) != 1 || draft.Plan.Playlist[0].ID != "fresh" || queries != 1 {
		t.Fatalf("draft=%+v err=%v queries=%d", draft, err, queries)
	}
}

func TestPlaylistExclusionsKeepMoreThanOneThousandTracks(t *testing.T) {
	ids := make([]string, 1200)
	for i := range ids {
		ids[i] = fmt.Sprintf("song-%d", i)
	}
	filter := playlistExclusionFilter(append(ids, ids[0], "bad id"))
	got := filter["id"].(map[string]any)["$nin"].([]string)
	if len(got) != 1200 {
		t.Fatalf("exclusion truncated: %d", len(got))
	}
}

func TestCandidateInstrumentalRequiresEvidenceWhenProvenanceKnown(t *testing.T) {
	for _, tc := range []struct {
		name      string
		candidate aiPlaylistCandidate
		want      bool
	}{
		{"genre alone", aiPlaylistCandidate{Genre: "Ambient", Provenance: "legacy_unverified"}, false},
		{"legacy inference", aiPlaylistCandidate{Language: "纯音乐", Provenance: "legacy_unverified"}, false},
		{"supported", aiPlaylistCandidate{Verified: map[string]string{"vocals": "instrumental"}, Provenance: "evidence_overlay"}, true},
		{"vocal contradiction", aiPlaylistCandidate{Language: "纯音乐", Verified: map[string]string{"vocals": "vocal"}}, false},
		{"manual vocal wins", aiPlaylistCandidate{Verified: map[string]string{"vocals": "instrumental"}, Manual: map[string]string{"language": "国语"}}, false},
		{"manual instrumental", aiPlaylistCandidate{Manual: map[string]string{"language": "纯音乐"}}, true},
		{"manual cleared", aiPlaylistCandidate{Language: "纯音乐", Verified: map[string]string{"vocals": "instrumental"}, Manual: map[string]string{"language": ""}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := candidateInstrumental(tc.candidate); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestCandidateOverlayRemovesRemoteEvidenceAfterManualChange(t *testing.T) {
	store, err := musicrag.Open(filepath.Join(t.TempDir(), "rag.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	song := musicrag.Song{MusicID: "a", Title: "歌曲", Artist: "艺人", Language: "国语", Status: musicrag.StatusReady}
	if err := store.Enqueue(ctx, song); err != nil {
		t.Fatal(err)
	}
	if err := store.LockFields(ctx, "a", []string{"language"}); err != nil {
		t.Fatal(err)
	}
	service := &aiPlaylistService{stateTable: newMusicRAGSink(store)}
	items, err := service.overlayCandidateEvidence(ctx, []aiPlaylistCandidate{{ID: "a", Language: "纯音乐", Verified: map[string]string{"vocals": "instrumental"}}})
	if err != nil || candidateInstrumental(items[0]) || items[0].Manual["language"] != "国语" {
		t.Fatalf("overlay=%+v err=%v", items, err)
	}
}

func TestFusedScorePreservesRawSimilarity(t *testing.T) {
	fused := fusePlaylistCandidates([][]aiPlaylistCandidate{{{ID: "shared", VectorScore: 0.9, Similarity: 0.9}}, {{ID: "shared", VectorScore: 0.8, Similarity: 0.8}}})
	if len(fused) != 1 || fused[0].Similarity != 0.9 || fused[0].FusionScore <= 0 || fused[0].VectorScore != fused[0].FusionScore {
		t.Fatal(fused)
	}
}
