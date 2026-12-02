package musicrag

import (
	"path/filepath"
	"testing"
)

func TestLibraryFacetsSplitsCombinedLabels(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "rag.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	rows := []Song{
		{MusicID: "a", Status: StatusReady, Genre: "爵士,融合", Mood: "晴朗", Language: "国语"},
		{MusicID: "b", Status: StatusReady, Genre: "爵士", Mood: "晴朗", Language: "国语"},
		{MusicID: "c", Status: StatusReady, Genre: "", Mood: "", Language: ""},
		{MusicID: "d", Status: StatusPending, Genre: "金属"},
	}
	for _, row := range rows {
		if err := store.Enqueue(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	facets, err := store.LibraryFacets(t.Context(), 8)
	if err != nil {
		t.Fatal(err)
	}
	if facets.Ready != 3 || facets.Untagged != 1 {
		t.Fatalf("coverage = ready %d untagged %d", facets.Ready, facets.Untagged)
	}
	if len(facets.Genres) < 2 || facets.Genres[0].Name != "爵士" || facets.Genres[0].Count != 2 || facets.Genres[1].Name != "融合" {
		t.Fatalf("genres = %#v", facets.Genres)
	}
	if len(facets.Moods) != 1 || facets.Moods[0].Name != "晴朗" || facets.Moods[0].Count != 2 {
		t.Fatalf("moods = %#v", facets.Moods)
	}
	if len(facets.Languages) != 1 || facets.Languages[0].Name != "国语" {
		t.Fatalf("languages = %#v", facets.Languages)
	}
}
