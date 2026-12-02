package bot

import (
	"strings"
	"testing"

	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
	"github.com/nichuanfang/gymdl/internal/mvsep"
)

func TestLibraryQueryKindsStaySeparate(t *testing.T) {
	kind, query, ok := libraryQueryKind("伴奏 晴天")
	if !ok || kind != libraryPickAccompaniment || query != "晴天" {
		t.Fatalf("accompaniment query = %s %q %v", kind, query, ok)
	}
	kind, query, ok = libraryQueryKind("标签 晴天")
	if !ok || kind != libraryPickTags || query != "晴天" {
		t.Fatalf("tag query = %s %q %v", kind, query, ok)
	}
	if librarySelectionTextKind(musicTagSelectionText) != libraryPickTags {
		t.Fatal("tag selection text was not recognized")
	}
	if _, _, ok := libraryQueryKind("歌曲 晴天"); ok {
		t.Fatal("song command prefix must not open library search")
	}
	if _, _, ok := libraryQueryKind("随便"); ok {
		t.Fatal("unknown prefix returned results")
	}
}

func TestAccompanimentPickHidesOversizedFiles(t *testing.T) {
	files := []web.FileEntry{
		{Name: "Small.mp3", Size: 10},
		{Name: "Huge.flac", Size: mvsep.MaxSourceBytes + 1},
	}
	got, _ := matchLibraryPickFiles(files, libraryPickAccompaniment, "", 0, 10)
	if len(got) != 1 || got[0].Name != "Small.mp3" {
		t.Fatalf("accompaniment files = %#v", got)
	}
	got, _ = matchLibraryPickFiles(files, libraryPickAssign, "", 0, 10)
	if len(got) != 2 {
		t.Fatalf("assignment files = %#v", got)
	}
}

func TestVisiblePlaylistNameNeedsOneMatch(t *testing.T) {
	names := []string{"[AI] 夜间", "[AI] 夜行", "通勤"}
	if index, ok := matchVisibleName("夜间", names); !ok || names[index] != "[AI] 夜间" {
		t.Fatalf("exact = %d %v", index, ok)
	}
	if _, ok := matchVisibleName("夜", names); ok {
		t.Fatal("ambiguous prefix matched")
	}
	if index, ok := matchVisibleName("通勤", names); !ok || index != 2 {
		t.Fatalf("plain name = %d %v", index, ok)
	}
	if strings.TrimSpace(aiPlaylistVisibleName("[AI] 夜间")) != "夜间" {
		t.Fatal("visible name changed")
	}
}
