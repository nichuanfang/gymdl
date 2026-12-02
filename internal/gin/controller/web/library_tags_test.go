package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/core"
	"github.com/studio-b12/gowebdav"
)

func TestRewriteLibraryAudioRejectsChangedVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "song.flac")
	if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	err = RewriteLibraryAudio(context.Background(), &config.Config{Tidy: &config.TidyConfig{Mode: 1, DistDir: dir}}, FileEntry{
		Path: "song.flac", Size: info.Size() + 1, ModTime: info.ModTime(),
	}, func(string) error {
		called = true
		return nil
	})
	if err == nil || called {
		t.Fatalf("changed file was written: err=%v called=%v", err, called)
	}
}

func TestRewriteLibraryAudioUploadFailure(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is needed to generate the test audio file")
	}
	dir := t.TempDir()
	audio := filepath.Join(dir, "song.flac")
	if out, err := exec.Command(ffmpeg, "-loglevel", "error", "-f", "lavfi", "-i", "anullsrc", "-t", "0.1", audio).CombinedOutput(); err != nil {
		t.Fatalf("create test audio: %v: %s", err, out)
	}
	body, err := os.ReadFile(audio)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:getcontentlength>%d</d:getcontentlength><d:getlastmodified>Mon, 02 Jan 2006 15:04:05 GMT</d:getlastmodified><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, r.URL.Path, len(body))
		case http.MethodGet:
			_, _ = w.Write(body)
		case http.MethodPut:
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	previous := core.GlobalWebDAV
	t.Cleanup(func() { core.GlobalWebDAV = previous })
	core.GlobalWebDAV = &core.WebDAV{Config: &config.WebDAVConfig{WebDAVDir: "library"}, Client: gowebdav.NewClient(server.URL, "", "")}
	info, err := core.GlobalWebDAV.Client.Stat("/library/artist/song.flac")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Tidy: &config.TidyConfig{Mode: 2}, WebDAV: core.GlobalWebDAV.Config}
	err = RewriteLibraryAudio(context.Background(), cfg, FileEntry{
		Name: "song.flac", Path: "artist/song.flac", Size: info.Size(), ModTime: info.ModTime(), Ext: ".flac",
	}, func(local string) error {
		return os.WriteFile(local, append(body, []byte("tagged")...), 0o600)
	})
	if err != ErrLibraryAudioUpload {
		t.Fatalf("err = %v", err)
	}
}
