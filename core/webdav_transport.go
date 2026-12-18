package core

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

// A total http.Client timeout aborts healthy large uploads. Keep ordinary
// requests bounded, but allow PUTs to run while their bodies make progress.
type webDAVProgressTransport struct {
	base           http.RoundTripper
	idle           time.Duration
	requestTimeout time.Duration
}

func (t *webDAVProgressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var ctx context.Context
	var cancel context.CancelFunc
	var timer *time.Timer
	if req.Method == http.MethodPut {
		ctx, cancel = context.WithCancel(req.Context())
		timer = time.AfterFunc(t.idle, cancel)
	} else {
		ctx, cancel = context.WithTimeout(req.Context(), t.requestTimeout)
	}
	// Cancellation must also unblock a source waiting inside Read. Transport
	// may otherwise wait for its writer goroutine before returning the error.
	stopBodyClose := context.AfterFunc(ctx, func() {
		if req.Body != nil {
			req.Body.Close()
		}
	})
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			if timer != nil {
				timer.Stop()
			}
			stopBodyClose()
			cancel()
		})
	}
	request := req.Clone(ctx)
	if timer != nil && req.Body != nil {
		request.Body = &webDAVProgressBody{ReadCloser: req.Body, timer: timer, idle: t.idle}
		if req.GetBody != nil {
			request.GetBody = func() (io.ReadCloser, error) {
				body, err := req.GetBody()
				if err != nil {
					return nil, err
				}
				return &webDAVProgressBody{ReadCloser: body, timer: timer, idle: t.idle}, nil
			}
		}
	}
	resp, err := t.base.RoundTrip(request)
	if err != nil {
		cleanup()
		return nil, err
	}
	resp.Body = &webDAVResponseBody{ReadCloser: resp.Body, cleanup: cleanup}
	return resp, nil
}

type webDAVProgressBody struct {
	io.ReadCloser
	timer *time.Timer
	idle  time.Duration
}

func (b *webDAVProgressBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.timer.Reset(b.idle)
	}
	return n, err
}

type webDAVResponseBody struct {
	io.ReadCloser
	cleanup func()
}

func (b *webDAVResponseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.cleanup()
	}
	return n, err
}

func (b *webDAVResponseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cleanup()
	return err
}
