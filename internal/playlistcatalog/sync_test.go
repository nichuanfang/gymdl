package playlistcatalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
)

func TestSyncRejectsInvalidSnapshotsWithoutChangingCatalog(t *testing.T) {
	for _, payload := range []string{
		`{}`, `null`, `{"error":"expired"}`, `{"data":null}`, `{"items":null}`,
		`[{"id":"missing-name"}]`, `[{"id":"bad/id","name":"Bad"}]`,
		`[{"id":"same","name":"One"},{"id":"same","name":"Two"}]`,
	} {
		t.Run(payload, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/auth/login" {
					_, _ = w.Write([]byte(`{"token":"test-token"}`))
					return
				}
				_, _ = w.Write([]byte(payload))
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "catalog.sqlite3")
			store := testStoreAt(t, path)
			ctx := context.Background()
			if _, err := store.Apply(ctx, []Remote{{ID: "saved", Name: "Saved", Comment: "Handwritten"}}, nil, time.Unix(100, 0)); err != nil {
				t.Fatal(err)
			}
			_, err := Sync(ctx, &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "password"}, path, nil)
			if err == nil {
				t.Fatal("invalid snapshot was accepted")
			}
			rows, err := store.Active(ctx)
			if err != nil || len(rows) != 1 || rows[0].ID != "saved" || rows[0].Desc != "Handwritten" {
				t.Fatalf("catalog changed: %+v, %v", rows, err)
			}
			var stamp int64
			if err := store.db.QueryRow(`SELECT synced_at FROM playlist_catalog_state WHERE id=1`).Scan(&stamp); err != nil || stamp != 100 {
				t.Fatalf("sync timestamp changed: %d, %v", stamp, err)
			}
		})
	}
}

func TestDecodePlaylistsAcceptsOnlyExplicitLists(t *testing.T) {
	for _, payload := range []string{`[]`, `{"data":[]}`, `{"items":[]}`, `[{"id":"one","name":"One"}]`, `{"data":[{"id":"one","name":"One"}]}`, `{"items":[{"id":"one","name":"One"}]}`} {
		if _, err := decodePlaylists([]byte(payload)); err != nil {
			t.Errorf("valid list %s: %v", payload, err)
		}
	}
}
