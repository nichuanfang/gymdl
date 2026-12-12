package bot

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/internal/playlistcatalog"
)

func TestPlaylistCatalogFreshUsesShortTTL(t *testing.T) {
	catalog, err := playlistcatalog.Open(filepath.Join(t.TempDir(), "catalog.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()

	now := time.Unix(1_800_000_000, 0)
	if playlistCatalogFresh(context.Background(), catalog, now) {
		t.Fatal("never-synced catalog was considered fresh")
	}
	if _, err := catalog.Apply(context.Background(), []playlistcatalog.Remote{{ID: "one", Name: "One"}}, nil, now.Add(-playlistCatalogCacheTTL+time.Second)); err != nil {
		t.Fatal(err)
	}
	if !playlistCatalogFresh(context.Background(), catalog, now) {
		t.Fatal("recently synced catalog was considered stale")
	}
	if playlistCatalogFresh(context.Background(), catalog, now.Add(time.Second)) {
		t.Fatal("catalog at the TTL boundary was considered fresh")
	}
	if _, err := catalog.Apply(context.Background(), []playlistcatalog.Remote{{ID: "one", Name: "One"}}, nil, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if playlistCatalogFresh(context.Background(), catalog, now.Add(-time.Second)) {
		t.Fatal("future-dated catalog was considered fresh")
	}
	if err := catalog.Close(); err != nil {
		t.Fatal(err)
	}
	if playlistCatalogFresh(context.Background(), catalog, now) {
		t.Fatal("catalog read error was considered fresh")
	}
}
