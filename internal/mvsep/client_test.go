package mvsep

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFreeSeparationProtocol(t *testing.T) {
	const instrumental = "https://de2.mvsep.com/storage/result/instrumental.mp3"
	const sample = "sample audio bytes"
	var calls, profileChecks int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/app/user":
			profileChecks++
			if r.URL.Query().Get("api_token") != "test-key" {
				t.Error("missing account credential")
			}
			fmt.Fprint(w, `{"success":true,"data":{"premium_enabled":0}}`)
		case "/api/separation/create":
			calls++
			reader, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				return
			}
			form := make(map[string]string)
			for {
				part, err := reader.NextPart()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Error(err)
					return
				}
				payload, err := io.ReadAll(part)
				if err != nil {
					t.Error(err)
					return
				}
				form[part.FormName()] = string(payload)
				if part.FormName() == "audiofile" && part.FileName() != "track.flac" {
					t.Errorf("upload exposed the local name: %q", part.FileName())
				}
			}
			for k, want := range map[string]string{"api_token": "test-key", "sep_type": "40", "add_opt1": "171", "output_format": "0", "is_demo": "0", "audiofile": sample} {
				if form[k] != want {
					t.Errorf("form[%q] = %q, want %q", k, form[k], want)
				}
			}
			fmt.Fprint(w, `{"success":true,"data":{"hash":"job-1"}}`)
		case "/api/separation/get":
			if r.URL.Query().Get("hash") != "job-1" {
				t.Error("poll used the wrong job")
			}
			fmt.Fprintf(w, `{"success":true,"status":"done","data":{"files":[{"type":"Vocals","url":"https://de2.mvsep.com/vocals.mp3"},{"type":"Other","url":%q}]}}`, instrumental)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	c := New("test-key")
	c.base = server.URL + "/api"
	source := filepath.Join(t.TempDir(), "private title.flac")
	if err := os.WriteFile(source, []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := c.Submit(t.Context(), source)
	if err != nil || hash != "job-1" {
		t.Fatalf("submit = %q, %v", hash, err)
	}
	got, err := c.Result(t.Context(), hash)
	if err != nil || got != instrumental || calls != 1 || profileChecks != 1 {
		t.Fatalf("result = %q, %v, submissions=%d profiles=%d", got, err, calls, profileChecks)
	}
	if err := c.Download(t.Context(), "https://mvsep.com.example.org/fake.mp3", &bytes.Buffer{}); !errors.Is(err, ErrResult) {
		t.Fatalf("foreign result URL returned %v", err)
	}
}

func TestCheckFreeFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"paid", `{"success":true,"data":{"premium_enabled":1}}`, ErrPremium},
		{"missing", `{"success":true,"data":{}}`, ErrAccount},
		{"invalid", `{"success":false}`, ErrAccount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			c := New("test-key")
			c.base = server.URL + "/api"
			if err := c.CheckFree(t.Context()); !errors.Is(err, tc.want) {
				t.Fatalf("check free = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSourceDurationAllowed(t *testing.T) {
	if got := accompanimentDurationAllowed(time.Minute); !got {
		t.Fatal("short source was rejected")
	}
	if got := accompanimentDurationAllowed(10 * time.Minute); !got {
		t.Fatal("source at the free-tier limit was rejected")
	}
	if got := accompanimentDurationAllowed(10*time.Minute + time.Second); got {
		t.Fatal("source over the free-tier limit was accepted")
	}
}

func TestSourceDurationUsesLocalMetadata(t *testing.T) {
	source := filepath.Join(t.TempDir(), "sample.mp3")
	goPath, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Skipf("cannot resolve Go module cache: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(goPath)), "go.senan.xyz", "taglib@v0.10.4", "testdata", "eg.mp3"))
	if err != nil {
		t.Skipf("taglib fixture unavailable: %v", err)
	}
	if err := os.WriteFile(source, data, 0600); err != nil {
		t.Fatal(err)
	}
	if !sourceDurationAllowed(source) {
		t.Fatal("one-second fixture was rejected")
	}
}
