package utils

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

const downloadIdleTimeout = 90 * time.Second

// Bound idle time rather than total duration, allowing large audio files to
// stream for as long as they make progress without occupying a queue forever.
func downloadFileWithIdleTimeout(client *http.Client, address, filename string, idle time.Duration) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var expired atomic.Bool
	timer := time.AfterFunc(idle, func() { expired.Store(true); cancel() })
	defer timer.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errors.New("invalid download address")
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("download request failed or made no progress")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("failed to download file: status code %d", resp.StatusCode)
	}
	out, err := os.Create(filename)
	if err != nil {
		return err
	}
	defer out.Close()
	complete := false
	defer func() {
		if !complete {
			_ = out.Close()
			_ = os.Remove(filename)
		}
	}()
	_, err = io.Copy(out, &downloadProgressReader{reader: resp.Body, timer: timer, idle: idle})
	if expired.Load() {
		return errors.New("download stopped making progress")
	}
	if err != nil {
		return errors.New("download stream failed")
	}
	if err := out.Close(); err != nil {
		return err
	}
	complete = true
	return nil
}

type downloadProgressReader struct {
	reader io.Reader
	timer  *time.Timer
	idle   time.Duration
}

func (r *downloadProgressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.timer.Reset(r.idle)
	}
	return n, err
}
