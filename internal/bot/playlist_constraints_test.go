package bot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestPlaylistHardConstraintsRejectKnownViolationsAndUnknownRequiredFacts(t *testing.T) {
	q := aiPlaylistSemanticQuery{Constraints: playlistConstraints{Languages: []string{"中文"}, ExcludeArtists: []string{"陈奕迅"}, ExcludeLive: true, YearFrom: 1990, YearTo: 2000}}
	base := aiPlaylistCandidate{ID: "ok", Title: "Hello", Artist: "王菲", Language: "国语", Year: "1998"}
	for _, tc := range []struct {
		name   string
		change func(*aiPlaylistCandidate)
		want   bool
	}{
		{"match", func(c *aiPlaylistCandidate) {}, true},
		{"Cantonese is Chinese", func(c *aiPlaylistCandidate) { c.Language = "Cantonese" }, true},
		{"English", func(c *aiPlaylistCandidate) { c.Language = "English" }, false},
		{"unknown language", func(c *aiPlaylistCandidate) { c.Language = "" }, false},
		{"instrumental isn't Chinese vocals", func(c *aiPlaylistCandidate) { c.Language = "纯音乐" }, false},
		{"excluded collaboration", func(c *aiPlaylistCandidate) { c.Artist = "王菲 • 陈奕迅" }, false},
		{"partial name isn't same artist", func(c *aiPlaylistCandidate) { c.Artist = "陈奕" }, true},
		{"live title", func(c *aiPlaylistCandidate) { c.Title = "Hello (Live at Wembley)" }, false},
		{"live album", func(c *aiPlaylistCandidate) { c.Album = "巡回演唱会" }, false},
		{"word substring", func(c *aiPlaylistCandidate) { c.Title = "Livewire" }, true},
		{"unknown year", func(c *aiPlaylistCandidate) { c.Year = "" }, false},
		{"out of range", func(c *aiPlaylistCandidate) { c.Year = "2001" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			tc.change(&c)
			if got := candidateMeetsConstraints(c, q); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestPlaylistLimitsCountCollaborationsAndKeepExplicitFlow(t *testing.T) {
	pool := []aiPlaylistCandidate{{ID: "a", Title: "One", Artist: "A • B"}, {ID: "b", Title: "Two", Artist: "B"}, {ID: "c", Title: "Three", Artist: "A"}, {ID: "d", Title: "Four", Artist: "C"}}
	plan := aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "a"}, {ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}}
	q := aiPlaylistSemanticQuery{Constraints: playlistConstraints{Count: 2, MaxPerArtist: 1, Flow: "先热身再放松"}}
	got := enforcePlaylistConstraints(plan, pool, q, 20)
	if !reflect.DeepEqual(playlistPlanIDs(got), []string{"a", "d"}) {
		t.Fatalf("collaboration limits: %+v", got)
	}
	original := aiPlaylistPlan{Playlist: []aiPlaylistPlanItem{{ID: "c"}, {ID: "b"}, {ID: "a"}, {ID: "d"}}}
	got = preserveRequestedPlaylistFlow(got, original, q)
	if !reflect.DeepEqual(playlistPlanIDs(got), []string{"a", "d"}) {
		t.Fatal("flow changed")
	}
	short := explainPlaylistSize(aiPlaylistPlan{Playlist: got.Playlist, Intro: "十首歌，前两首热身最后两首放松"}, aiPlaylistSemanticQuery{Constraints: playlistConstraints{Count: 10}}, 12)
	if strings.Contains(short.Intro, "十首") || !strings.Contains(short.Intro, "2 首") {
		t.Fatalf("stale count promise: %s", short.Intro)
	}
}

func TestPlaylistRevisionNeverReintroducesRejectedTracks(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		switch calls {
		case 1:
			writeChatResponse(t, w, `{"playlist":[{"id":"keep","reason":"暖场"},{"id":"bad"}],"intro":"两首"}`)
		case 2:
			writeChatResponse(t, w, `{"drop":["bad"]}`)
		case 3:
			if strings.Contains(request.Messages[1].Content, `"id":"bad"`) {
				t.Error("rejected track in revision pool")
			}
			writeChatResponse(t, w, `{"playlist":[{"id":"keep","reason":"暖场"},{"id":"new","reason":"舒缓收尾"},{"id":"bad"}],"intro":"暖意衔接"}`)
		case 4:
			writeChatResponse(t, w, `{"drop":[]}`)
		default:
			t.Error("unbounded revision")
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	s := newSeedRecallService(t, server)
	s.config.PlaylistSize = 2
	pool := []aiPlaylistCandidate{{ID: "keep", Title: "Keep", Artist: "A"}, {ID: "bad", Title: "Bad", Artist: "B"}, {ID: "new", Title: "New", Artist: "C"}}
	plan, _, err := s.planPlaylistOrFallback(t.Context(), "2首温暖歌曲", aiPlaylistSemanticQuery{Constraints: playlistConstraints{Count: 2}}, pool, aiPlaylistCandidate{}, true)
	if err != nil || calls != 4 || !reflect.DeepEqual(playlistPlanIDs(plan), []string{"keep", "new"}) {
		t.Fatalf("revision calls=%d plan=%+v err=%v", calls, plan, err)
	}
}

func TestPlannerDoesNotInsertUnselectedSongsForArtistDiversity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeChatResponse(t, w, `{"playlist":[{"id":"a1"},{"id":"a2"},{"id":"a3"},{"id":"a4"}],"intro":"same artist"}`)
	}))
	defer server.Close()
	s := newSeedRecallService(t, server)
	s.config.PlaylistSize = 4
	pool := []aiPlaylistCandidate{{ID: "a1", Title: "One", Artist: "A"}, {ID: "a2", Title: "Two", Artist: "A"}, {ID: "a3", Title: "Three", Artist: "A"}, {ID: "a4", Title: "Four", Artist: "A"}, {ID: "bad", Title: "Irrelevant", Artist: "B"}}
	plan, err := s.planPlaylist(t.Context(), "安静", aiPlaylistSemanticQuery{}, pool)
	if err != nil || !reflect.DeepEqual(playlistPlanIDs(plan), []string{"a1", "a2", "a3", "a4"}) {
		t.Fatalf("unselected song inserted: %+v %v", plan, err)
	}
}

func TestQueryRejectsTruncatedJSONEvenIfItParses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{"choices": []any{map[string]any{"finish_reason": "length", "message": map[string]any{"content": `{"vector_query":"warm"}`}}}})
	}))
	defer server.Close()
	s := newSeedRecallService(t, server)
	if _, err := s.extractSemanticQuery(t.Context(), "温暖"); err == nil {
		t.Fatal("truncated intent accepted")
	}
}

func TestPlaylistRecallReadsRunConcurrentlyWithStableFusionAndEarlyLanguageFilter(t *testing.T) {
	var mu sync.Mutex
	started := 0
	allStarted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			writeChatResponse(t, w, `{"vector_query":"温暖中文音乐","vector_queries":["清爽吉他","明亮人声"],"constraints":{"languages":["中文"]}}`)
		case "/v1/embeddings":
			data := []any{}
			for i := 0; i < 3; i++ {
				data = append(data, map[string]any{"index": i, "embedding": testVector(float64(i + 1))})
			}
			writeJSON(t, w, map[string]any{"data": data})
		case "/query":
			var body struct {
				Vector []float32                  `json:"vector"`
				Filter map[string]json.RawMessage `json:"filter"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Filter["language"] == nil {
				t.Error("language filter missing before topK")
			}
			mu.Lock()
			started++
			if started == 3 {
				close(allStarted)
			}
			mu.Unlock()
			select {
			case <-allStarted:
			case <-r.Context().Done():
				return
			}
			id := []string{"a", "b", "c"}[int(body.Vector[0])-1]
			writeJSON(t, w, map[string]any{"matches": []any{map[string]any{"score": 0.8, "metadata": map[string]any{"id": id, "title": id, "artist": id, "language": "国语"}}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	s := newSeedRecallService(t, server)
	candidates, _, err := s.recallPlaylistCandidates(t.Context(), "温暖中文", nil)
	if err != nil || len(candidates) != 3 || candidates[0].ID != "a" || candidates[1].ID != "b" || candidates[2].ID != "c" {
		t.Fatalf("unstable fusion: %+v %v", candidates, err)
	}
}
