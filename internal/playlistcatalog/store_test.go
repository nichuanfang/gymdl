package playlistcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
)

func TestApplyKeepsEditedDescriptionsAndRetiresMissingPlaylists(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seeds := []config.PlaylistInfo{{Name: "中文", Desc: "中文歌曲"}, {Name: "英文", Desc: "英文歌曲"}}
	first, err := store.Apply(ctx, []Remote{
		{ID: "zh", Name: "中文", Comment: "旧备注"},
		{ID: "ai", Name: "[AI] 夜色", Comment: "gymdl-ai-playlist-create:abc"},
		{ID: "bad", Name: "不要,这个"},
		{ID: "trash", Name: "回收站"},
		{ID: "holder", Name: "歌单"},
		{ID: "fresh", Name: "新歌单", Comment: "来自备注"},
	}, seeds, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if first.Added != 2 {
		t.Fatalf("added = %d, want the two usable playlists", first.Added)
	}
	rows, err := store.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Name != "中文" || rows[0].Desc != "中文歌曲" || rows[1].Name != "新歌单" || rows[1].Desc != "来自备注" {
		t.Fatalf("active = %#v", rows)
	}
	if err = store.SetDesc(ctx, "zh", "改过的描述"); err != nil {
		t.Fatal(err)
	}
	second, err := store.Apply(ctx, []Remote{{ID: "zh", Name: "中文流行", Comment: "不要覆盖描述"}, {ID: "en", Name: "英文"}}, seeds, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if second.Added != 1 || second.Updated != 1 || second.Inactive != 1 {
		t.Fatalf("second sync = %+v", second)
	}
	rows, err = store.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Playlist{}
	for _, row := range rows {
		byName[row.Name] = row
	}
	if byName["中文流行"].Desc != "改过的描述" || byName["英文"].Desc != "英文歌曲" || len(rows) != 2 {
		t.Fatalf("descriptions were not preserved: %#v", rows)
	}
	synced, err := store.Synced(ctx)
	if err != nil || !synced {
		t.Fatalf("synced = %v err=%v", synced, err)
	}
}

func TestLastSyncedAtReportsZeroAndMostRecentCompleteSync(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	if got, err := store.LastSyncedAt(ctx); err != nil || !got.IsZero() {
		t.Fatalf("unsynced timestamp = %v, %v", got, err)
	}
	stamp := time.Unix(1_700_000_000, 0)
	if _, err := store.Apply(ctx, []Remote{{ID: "one", Name: "One"}}, nil, stamp); err != nil {
		t.Fatal(err)
	}
	if got, err := store.LastSyncedAt(ctx); err != nil || !got.Equal(stamp) {
		t.Fatalf("last sync = %v, %v; want %v", got, err, stamp)
	}
	if synced, err := store.Synced(ctx); err != nil || !synced {
		t.Fatalf("Synced compatibility = %v, %v", synced, err)
	}
}

func TestSetDescRejectsLongTextAndInactiveRows(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.Apply(ctx, []Remote{{ID: "zh", Name: "中文"}}, nil, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Apply(ctx, nil, nil, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDesc(ctx, "zh", "回来"); err == nil {
		t.Fatal("inactive playlist accepted a description")
	}
	if _, err := store.Apply(ctx, []Remote{{ID: "zh", Name: "中文"}}, nil, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDesc(ctx, "zh", strings.Repeat("字", 201)); err == nil {
		t.Fatal("overlong description accepted")
	}
}

func TestSnapshotsPreserveDescriptionsUnlessRefreshIsRequested(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	initial := []Remote{{ID: "updated", Name: "Updated", Comment: "Old"}, {ID: "cleared", Name: "Cleared", Comment: "Old"}, {ID: "marker", Name: "Managed", Comment: "Human note"}}
	if _, err := store.Apply(ctx, initial, nil, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDesc(ctx, "updated", "Local edit"); err != nil {
		t.Fatal(err)
	}
	remote := []Remote{{ID: "updated", Name: "Updated", Comment: "New Navidrome description"}, {ID: "cleared", Name: "Cleared"}, {ID: "marker", Name: "Managed", Comment: "gymdl-ai-playlist-create:token"}, {ID: "new", Name: "New", Comment: "New note"}}
	if _, err := store.Apply(ctx, remote, nil, time.Unix(200, 0)); err != nil {
		t.Fatal(err)
	}
	if desc, err := store.Description(ctx, "updated"); err != nil || desc != "Local edit" {
		t.Fatalf("automatic sync replaced local edit: %q, %v", desc, err)
	}
	if _, err := store.ApplyWithDescriptions(ctx, remote, time.Unix(300, 0)); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"updated": "New Navidrome description", "cleared": "", "marker": "Human note", "new": "New note"} {
		if got, err := store.Description(ctx, id); err != nil || got != want {
			t.Errorf("manual sync %s: %q, want %q; %v", id, got, want, err)
		}
	}
	remote[0].Comment = "Should roll back"
	remote[1].Comment = strings.Repeat("x", 201)
	if _, err := store.ApplyWithDescriptions(ctx, remote, time.Unix(400, 0)); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Description(ctx, "cleared"); err != nil || got != "" {
		t.Fatalf("long remote description should not corrupt the editable description: %q %v", got, err)
	}
	if got, err := store.Description(ctx, "updated"); err != nil || got != "Should roll back" {
		t.Fatalf("other playlist was not refreshed: %q %v", got, err)
	}
}

func TestScheduledSyncReadsNavidromeDescriptions(t *testing.T) {
	remoteComment := "线上备注"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/login":
			_, _ = w.Write([]byte(`{"token":"nd-token"}`))
		case "/api/playlist":
			if r.Header.Get("X-Nd-Authorization") != "Bearer nd-token" {
				http.Error(w, "no token", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`[{"id":"zh","name":"中文","comment":"` + remoteComment + `"},{"id":"ai","name":"[AI] 夜色","comment":"gymdl-ai"}]`))
		case "/api/playlist/zh":
			if r.Method == http.MethodPut {
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				remoteComment = body["comment"]
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "zh", "name": "中文", "comment": remoteComment})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "gymdl.sqlite3")
	ctx := context.Background()
	organizer := &config.PlaylistOrganizerConfig{NavidromeURL: server.URL, NavidromeUsername: "user", NavidromePassword: "secret"}
	if _, err := Sync(ctx, organizer, path, []config.PlaylistInfo{{Name: "中文", Desc: "yaml 描述"}}); err != nil {
		t.Fatal(err)
	}
	store := testStoreAt(t, path)
	if err := store.SetDesc(ctx, "zh", "手写描述"); err != nil {
		t.Fatal(err)
	}
	remoteComment = "Navidrome 后续修改"
	if _, err := Sync(ctx, organizer, path, []config.PlaylistInfo{{Name: "中文", Desc: "yaml 描述"}}); err != nil {
		t.Fatal(err)
	}
	store = testStoreAt(t, path)
	rows, err := store.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Desc != "Navidrome 后续修改" || rows[0].Name != "中文" {
		t.Fatalf("sync did not import Navidrome description: %#v", rows)
	}
}

func TestFunctionalPlaylistsStayOutOfTheEditor(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO playlist_catalog(id,name,description,comment,active,synced_at,updated_at) VALUES('trash','回收站','', '',1,1,1),('holder','歌单','', '',1,1,1),('zh','中文','', '',1,1,1)`); err != nil {
		t.Fatal(err)
	}
	rows, err := store.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "中文" {
		t.Fatalf("functional playlists were offered: %#v", rows)
	}
	if err = store.SetDesc(ctx, "trash", "不该写"); err == nil {
		t.Fatal("trash playlist accepted a description")
	}
	if _, err = store.Apply(ctx, []Remote{{ID: "zh", Name: "中文"}, {ID: "trash", Name: "回收站"}, {ID: "holder", Name: "歌单"}}, nil, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	var active int
	if err = store.db.QueryRowContext(ctx, `SELECT active FROM playlist_catalog WHERE id='trash'`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Fatal("trash playlist stayed active after sync")
	}
}

func testStoreAt(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "gymdl.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestApplySharesDatabaseWithBackgroundWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.sqlite3")
	catalog := testStoreAt(t, path)
	writer := testStoreAt(t, path)
	ctx := t.Context()
	remotes := make([]Remote, 30)
	for i := range remotes {
		remotes[i] = Remote{ID: fmt.Sprintf("p%d", i), Name: fmt.Sprintf("Playlist %d", i)}
	}
	if _, err := catalog.Apply(ctx, remotes, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		<-start
		for range 500 {
			if _, err := writer.db.ExecContext(ctx, `UPDATE playlist_catalog_state SET synced_at=synced_at+1 WHERE id=1`); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	close(start)
	var applyErr error
	for range 30 {
		if _, applyErr = catalog.Apply(ctx, remotes, nil, time.Now()); applyErr != nil {
			break
		}
	}
	writerErr := <-done
	if applyErr != nil || writerErr != nil {
		t.Fatalf("catalog sync conflicted with background writes: sync=%v writer=%v", applyErr, writerErr)
	}
}

func TestApplyRollsBackStampAndRowsOnFailure(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	if _, err := store.Apply(ctx, []Remote{{ID: "old", Name: "Old"}}, nil, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER reject_catalog_insert BEFORE INSERT ON playlist_catalog WHEN NEW.id='blocked' BEGIN SELECT RAISE(ABORT, 'rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Apply(ctx, []Remote{{ID: "new", Name: "New"}, {ID: "blocked", Name: "Blocked"}}, nil, time.Unix(200, 0)); err == nil {
		t.Fatal("sync unexpectedly succeeded")
	}
	var stamp int64
	if err := store.db.QueryRowContext(ctx, `SELECT synced_at FROM playlist_catalog_state WHERE id=1`).Scan(&stamp); err != nil || stamp != 100 {
		t.Fatalf("failed sync changed stamp: %d %v", stamp, err)
	}
	rows, err := store.Active(ctx)
	if err != nil || len(rows) != 1 || rows[0].ID != "old" {
		t.Fatalf("failed sync partially changed catalog: %+v %v", rows, err)
	}
}
