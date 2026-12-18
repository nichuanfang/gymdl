package core

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWebDAVUploadCanOutliveOrdinaryRequestBudget(t *testing.T) {
	const chunks = 12
	const chunkSize = 4096
	received := make(chan int64, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		received <- n
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()
	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	client := &http.Client{Transport: &webDAVProgressTransport{
		base: base, idle: 300 * time.Millisecond, requestTimeout: 100 * time.Millisecond,
	}}
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		defer writer.Close()
		chunk := bytes.Repeat([]byte("a"), chunkSize)
		for i := 0; i < chunks; i++ {
			if _, err := writer.Write(chunk); err != nil {
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
	}()
	req, _ := http.NewRequest(http.MethodPut, server.URL, reader)
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("progressing upload failed: %v", err)
	}
	resp.Body.Close()
	if elapsed := time.Since(started); elapsed < 400*time.Millisecond {
		t.Fatalf("upload did not exercise a long transfer: %v", elapsed)
	}
	if resp.StatusCode != http.StatusCreated || <-received != chunks*chunkSize {
		t.Fatal("upload did not arrive completely")
	}
}

func TestWebDAVStalledUploadIsCancelled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
	}))
	defer server.Close()
	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	client := &http.Client{Transport: &webDAVProgressTransport{
		base: base, idle: 100 * time.Millisecond, requestTimeout: time.Second,
	}}
	reader, writer := io.Pipe()
	defer writer.Close()
	defer reader.Close()
	req, _ := http.NewRequest(http.MethodPut, server.URL, reader)
	started := time.Now()
	resp, err := client.Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil || time.Since(started) > 2*time.Second {
		t.Fatalf("stalled upload was not cancelled promptly: %v", err)
	}
}

func TestWebDAVMetadataRetainsTotalTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	client := &http.Client{Transport: &webDAVProgressTransport{
		base: base, idle: time.Second, requestTimeout: 100 * time.Millisecond,
	}}
	req, _ := http.NewRequest(http.MethodOptions, server.URL, nil)
	_, err := client.Do(req)
	if err == nil {
		t.Fatal("metadata request did not time out")
	}
}

func TestWebDAVUploadHonoursCallerCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer server.Close()
	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	client := &http.Client{Transport: &webDAVProgressTransport{
		base: base, idle: time.Second, requestTimeout: time.Second,
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, server.URL, bytes.NewReader([]byte("audio")))
	_, err := client.Do(req)
	if err == nil || ctx.Err() == nil {
		t.Fatal("caller cancellation was not preserved")
	}
}
