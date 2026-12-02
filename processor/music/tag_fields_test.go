package music

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"go.senan.xyz/taglib"
)

func TestWriteTagFieldsLeavesUntouchedTags(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is needed to generate the test audio file")
	}
	dir := t.TempDir()
	audio := filepath.Join(dir, "song.flac")
	if out, err := exec.Command(ffmpeg, "-loglevel", "error", "-f", "lavfi", "-i", "anullsrc", "-t", "0.1", audio).CombinedOutput(); err != nil {
		t.Fatalf("create test audio: %v: %s", err, out)
	}
	snap, err := ReadTagSnapshot(audio)
	if err != nil || !snap.TitleFromFilename || snap.Title != "song" {
		t.Fatalf("filename was treated as a title tag: %#v err=%v", snap, err)
	}
	if err := taglib.WriteTags(audio, map[string][]string{
		taglib.Title: {"晴天"}, taglib.Artist: {"周杰伦"}, taglib.Album: {"叶惠美"},
		taglib.AlbumArtist: {"周杰伦"}, taglib.Date: {"1999"}, taglib.Genre: {"流行"},
		taglib.Lyrics: {"旧歌词"}, taglib.Comment: {"https://music.example/song"},
	}, 0); err != nil {
		t.Fatal(err)
	}
	if err := WriteTagFields(audio, map[string]string{"artist": "陈奕迅"}); err != nil {
		t.Fatal(err)
	}
	if err := TagFieldsMatch(audio, map[string]string{"artist": "陈奕迅"}); err != nil {
		t.Fatal(err)
	}
	tags, err := taglib.ReadTags(audio)
	if err != nil {
		t.Fatal(err)
	}
	if tags[taglib.AlbumArtist][0] != "周杰伦" || tags[taglib.Comment][0] != "https://music.example/song" ||
		tags[taglib.Date][0] != "1999" || tags[taglib.Genre][0] != "流行" || tags[taglib.Title][0] != "晴天" ||
		tags[taglib.Lyrics][0] != "旧歌词" {
		t.Fatalf("partial write changed other tags: %#v", tags)
	}
	if tags[taglib.Date][0] == strconv.Itoa(time.Now().Year()) && time.Now().Year() != 1999 {
		t.Fatal("year was replaced with the current year")
	}
}
