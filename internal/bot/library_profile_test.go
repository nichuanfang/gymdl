package bot

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/musicrag"
)

func TestLibraryProfileUsesFilesAndIndexedLabels(t *testing.T) {
	store, err := musicrag.Open(filepath.Join(t.TempDir(), "rag.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Enqueue(t.Context(), musicrag.Song{MusicID: "song-a", Status: musicrag.StatusReady, Genre: "爵士,融合"}); err != nil {
		t.Fatal(err)
	}
	previous := libraryProfileRAG
	libraryProfileRAG = func() (*musicrag.Store, error) { return store, nil }
	t.Cleanup(func() { libraryProfileRAG = previous })

	app := &BotApp{}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Files: []web.FileEntry{
		{Name: "a.flac", Artist: "周杰伦"},
		{Name: "b.flac", Artist: "周杰伦"},
		{Name: "c.flac", Artist: "陈奕迅"},
	}}
	raw := app.libraryProfile(t.Context())
	for _, want := range []string{`"tracks":3`, "周杰伦", "爵士", "融合", `"labels_ready":true`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("profile missing %q: %s", want, raw)
		}
	}
	if strings.Contains(raw, "下载登记") && strings.Contains(raw, `"tracks":0`) {
		t.Fatalf("profile used the download registry: %s", raw)
	}
}

func TestLibraryProfileOmitsGenresWhenLabelsAreUnavailable(t *testing.T) {
	previous := libraryProfileRAG
	libraryProfileRAG = func() (*musicrag.Store, error) { return nil, errors.New("closed") }
	t.Cleanup(func() { libraryProfileRAG = previous })
	app := &BotApp{}
	app.accompaniment.library = &accompanimentLibrarySnapshot{Files: []web.FileEntry{{Name: "a.flac", Artist: "周杰伦"}}}
	raw := app.libraryProfile(t.Context())
	if !strings.Contains(raw, `"labels_ready":false`) || !strings.Contains(raw, `"tracks":1`) || strings.Contains(raw, "爵士") {
		t.Fatalf("profile invented labels: %s", raw)
	}
}
