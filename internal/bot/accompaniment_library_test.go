package bot

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/discovery"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
)

func TestAccompanimentLibrarySurvivesRestartAndFailedRefresh(t *testing.T) {
	root := filepath.Join(t.TempDir(), "music")
	filename := filepath.Join(root, "Artist", "Album", "First.flac")
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	navidrome := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/search3.view" {
			t.Errorf("unexpected request path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"song","path":"/music/Artist/Album/First.flac","coverArt":"al-album"}]}}}`)
	}))
	defer navidrome.Close()
	cfg := &config.Config{
		Tidy: &config.TidyConfig{Mode: 1, DistDir: root},
		PlaylistOrganizer: &config.PlaylistOrganizerConfig{
			NavidromeURL: navidrome.URL, NavidromeUsername: "test", NavidromePassword: "test",
		},
	}
	dbPath := filepath.Join(t.TempDir(), "queue.sqlite")
	queue, err := openAccompanimentQueue(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	app := &BotApp{cfg: cfg}
	app.accompaniment.queue = queue
	if _, err := app.waitAccompanimentLibrary(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := queue.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, root+"-offline"); err != nil {
		t.Fatal(err)
	}
	navidrome.Close()
	restarted := &BotApp{cfg: cfg}
	queue, err = openAccompanimentQueue(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer queue.db.Close()
	restarted.accompaniment.queue = queue
	restarted.restoreAccompanimentLibrary()
	got := restarted.accompanimentLibrary()
	if got == nil || len(got.Files) != 1 || got.Covers["Artist/Album/First.flac"] != "al-album" {
		t.Fatalf("restored snapshot = %#v", got)
	}
	if result := <-restarted.refreshAccompanimentLibrary(true); result.Err == nil {
		t.Fatal("refresh unexpectedly succeeded with the library offline")
	}
	if cached, err := restarted.waitAccompanimentLibrary(t.Context()); err != nil || cached != got {
		t.Fatalf("last successful snapshot was replaced: %v, %v", cached, err)
	}
}

func TestAccompanimentCoverPathsPreferExactAndRejectAmbiguousSuffixes(t *testing.T) {
	files := []web.FileEntry{{Path: "Artist/Album/First.flac"}, {Path: "Artist/Album/Second.flac"}, {Path: "Artist/Album/Third.flac"}}
	songs := []discovery.NavidromeAudio{
		{Path: "Artist/Album/First.flac", ID: "first", CoverArt: "album-1"},
		{Path: "/other/Artist/Album/First.flac", ID: "other-first"},
		{Path: "/music/Artist/Album/Second.flac", ID: "second"},
		{Path: "/music/Artist/Album/Third.flac", ID: "third"},
		{Path: "/other/Artist/Album/Third.flac", ID: "other-third"},
	}
	got := matchAccompanimentCovers(files, songs)
	if len(got) != 2 || got[files[0].Path] != "album-1" || got[files[1].Path] != "second" {
		t.Fatalf("cover mapping = %v", got)
	}
}

func TestAccompanimentCoverMatchesRenamedFileWithVerifiedMetadata(t *testing.T) {
	files := []web.FileEntry{
		{Path: "disk/Artist/Album/Artist - First.flac", Name: "Artist - First.flac", Artist: "Artist", Album: "Album", Size: 100},
		{Path: "disk/Other/Album/Other - Second.flac", Name: "Other - Second.flac", Artist: "Other", Album: "Album", Size: 200},
		{Path: "disk/Artist/Album/Third.mp3", Name: "Third.mp3", Artist: "Artist", Album: "Album", Size: 300},
		{Path: "disk/Artist/Album/Fourth.flac", Name: "Fourth.flac", Artist: "Artist", Album: "Album", Size: 400},
	}
	songs := []discovery.NavidromeAudio{
		{Path: "Artist/Album/01 - First.flac", CoverArt: "mf-first", Artist: "Artist", Album: "Album", Title: "First", Size: 100},
		{Path: "Artist/Album/02 - Second.flac", CoverArt: "mf-second", Artist: "Artist", Album: "Album", Title: "Second", Size: 200},
		{Path: "Artist/Album/03 - Third.flac", CoverArt: "mf-third", Artist: "Artist", Album: "Album", Title: "Third", Size: 300},
		{Path: "Artist/Album/04 - Fourth.flac", CoverArt: "mf-fourth", Artist: "Artist", Album: "Album", Title: "Fourth", Size: 400},
		{Path: "Artist/Album/05 - Fifth.flac", CoverArt: "mf-fifth", Artist: "Artist", Album: "Album", Title: "Fifth", Size: 400},
	}
	got := matchAccompanimentCovers(files, songs)
	if len(got) != 1 || got[files[0].Path] != "mf-first" {
		t.Fatalf("cover mapping = %v", got)
	}
}
