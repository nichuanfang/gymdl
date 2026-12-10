package playlistcatalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
)

func TestDescriptionWriteIsConfirmedAndPreservesOtherMetadata(t *testing.T) {
	for _, failure := range []string{"", "conflict", "put", "verify", "marker", "dynamic", "unchanged"} {
		t.Run(failure, func(t *testing.T) {
			store := testStore(t)
			initial := Remote{ID: "one", Name: "One", Comment: "Old"}
			if _, err := store.Apply(t.Context(), []Remote{initial}, nil, time.Now()); err != nil {
				t.Fatal(err)
			}
			current := editablePlaylist{ID: "one", Name: "One", Comment: "Old", Public: true}
			switch failure {
			case "conflict":
				current.Comment = "Edited elsewhere"
			case "marker":
				current.Comment = "gymdl-managed:token"
			case "dynamic":
				current.Sync = true
			case "unchanged":
				current.Comment = "New"
			}
			if failure == "marker" {
				if _, err := store.Apply(t.Context(), []Remote{{ID: "one", Name: "One", Comment: current.Comment}}, nil, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			puts, gets := 0, 0
			var mu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Path == "/auth/login" {
					_, _ = w.Write([]byte(`{"token":"test"}`))
					return
				}
				if r.URL.Path != "/api/playlist/one" || r.Header.Get("X-Nd-Authorization") != "Bearer test" {
					http.NotFound(w, r)
					return
				}
				switch r.Method {
				case http.MethodGet:
					gets++
					if failure == "verify" && puts > 0 {
						http.Error(w, "unavailable", 503)
						return
					}
					_ = json.NewEncoder(w).Encode(current)
				case http.MethodPut:
					puts++
					var body editablePlaylist
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if body.ID != "one" || body.Name != "One" || !body.Public || body.Comment != "New" {
						t.Errorf("metadata changed: %+v", body)
					}
					if failure == "put" {
						http.Error(w, "unavailable", 503)
						return
					}
					current.Comment = body.Comment
					_ = json.NewEncoder(w).Encode(current)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			cfg := &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "test"}
			err := store.WriteDescription(t.Context(), cfg, "one", "Old", "New")
			success := failure == "" || failure == "unchanged"
			if (err == nil) != success {
				t.Fatalf("success=%t err=%v", success, err)
			}
			want := "Old"
			if success {
				want = "New"
			}
			if desc, err := store.Description(t.Context(), "one"); err != nil || desc != want {
				t.Fatalf("description=%q err=%v", desc, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if success && failure != "unchanged" && (puts != 1 || gets != 2) {
				t.Fatalf("unconfirmed write: puts=%d gets=%d", puts, gets)
			}
			if (failure == "conflict" || failure == "marker" || failure == "dynamic" || failure == "unchanged") && puts != 0 {
				t.Fatal("unexpected remote write")
			}
		})
	}
}

func TestDescriptionValidationAndStaleRevisionDoNotWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.sqlite3")
	store := testStoreAt(t, path)
	if _, err := store.Apply(t.Context(), []Remote{{ID: "one", Name: "One", Comment: "Saved"}}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; http.Error(w, "unexpected", 500) }))
	defer server.Close()
	cfg := &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "test"}
	for _, tc := range []struct{ previous, next string }{{"Saved", strings.Repeat("字", 201)}, {"Stale", "New"}} {
		if err := store.WriteDescription(t.Context(), cfg, "one", tc.previous, tc.next); err == nil {
			t.Fatal("invalid write accepted")
		}
	}
	if calls != 0 {
		t.Fatal("validation contacted Navidrome")
	}
}

func TestFirstRefreshMigratesExistingBotDescriptionsThenReadsRemote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.sqlite3")
	store := testStoreAt(t, path)
	if _, err := store.Apply(t.Context(), []Remote{{ID: "one", Name: "One", Comment: "old"}, {ID: "two", Name: "Two", Comment: "old"}}, nil, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDesc(t.Context(), "one", "Bot description"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDesc(t.Context(), "two", "Bot wins conflict"); err != nil {
		t.Fatal(err)
	}
	remote := map[string]string{"one": "", "two": "Different Navidrome"}
	puts := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/login" {
			_, _ = w.Write([]byte(`{"token":"test"}`))
			return
		}
		if r.URL.Path == "/api/playlist" {
			_ = json.NewEncoder(w).Encode([]map[string]string{{"id": "one", "name": "One", "comment": remote["one"]}, {"id": "two", "name": "Two", "comment": remote["two"]}})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/playlist/")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": map[string]string{"one": "One", "two": "Two"}[id], "comment": remote[id], "public": true})
		case http.MethodPut:
			var body struct {
				Comment string `json:"comment"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			puts[id]++
			remote[id] = body.Comment
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": map[string]string{"one": "One", "two": "Two"}[id], "comment": remote[id], "public": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "secret"}
	if _, err := Sync(t.Context(), cfg, path, nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"one": "Bot description", "two": "Bot wins conflict"} {
		if remote[id] != want {
			t.Fatalf("migration %s=%q want %q", id, remote[id], want)
		}
	}
	if puts["one"] != 1 || puts["two"] != 1 {
		t.Fatalf("migration writes=%v", puts)
	}
	remote["one"] = "Edited in Navidrome"
	if _, err := Sync(t.Context(), cfg, path, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Description(t.Context(), "one"); err != nil || got != "Edited in Navidrome" {
		t.Fatalf("scheduled refresh=%q err=%v", got, err)
	}
	if puts["one"] != 1 {
		t.Fatalf("one-time migration repeated: %v", puts)
	}
}
