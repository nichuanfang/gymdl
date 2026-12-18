package utils

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDownloadIdleTimeoutReleasesStalledBodyAndRemovesPartialFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "stalled.flac")
	start := time.Now()
	err := downloadFileWithIdleTimeout(server.Client(), server.URL, file, 60*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "progress") || time.Since(start) > time.Second {
		t.Fatalf("stalled stream did not terminate: %v", err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("partial download was retained")
	}
}

func TestDownloadIdleTimeoutAllowsLongStreamingWithProgress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 6 {
			w.Write([]byte("audio"))
			w.(http.Flusher).Flush()
			time.Sleep(25 * time.Millisecond)
		}
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "complete.flac")
	if err := downloadFileWithIdleTimeout(server.Client(), server.URL, file, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != strings.Repeat("audio", 6) {
		t.Fatal("streamed audio was truncated")
	}
}
