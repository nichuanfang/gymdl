// Package mvsep submits accompaniment jobs using an MVSep free account.
package mvsep

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.senan.xyz/taglib"
)

const (
	MaxSourceBytes    = 100_000_000
	MaxSourceDuration = 10 * time.Minute
	maxResultBytes    = 49_000_000
)

var (
	ErrAccount = errors.New("MVSep account could not be verified")
	ErrPremium = errors.New("MVSep paid credit usage must be disabled")
	ErrQuota   = errors.New("MVSep free quota or queue limit reached")
	ErrSource  = errors.New("unsupported MVSep source")
	ErrSubmit  = errors.New("MVSep could not accept the job")
	ErrResult  = errors.New("MVSep accompaniment unavailable")
)

type Client struct {
	key  string
	base string
	http *http.Client
}

func New(key string) *Client {
	return &Client{
		key:  strings.TrimSpace(key),
		base: "https://mvsep.com/api",
		http: &http.Client{
			Timeout: 3 * time.Minute,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

type resultFile struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type response struct {
	Success bool   `json:"success"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Data    struct {
		PremiumEnabled json.RawMessage `json:"premium_enabled"`
		Hash           string          `json:"hash"`
		Files          []resultFile    `json:"files"`
		Message        string          `json:"message"`
	} `json:"data"`
}

func (c *Client) request(req *http.Request, result *response) (int, error) {
	res, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(result)
	return res.StatusCode, err
}

// CheckFree rejects accounts that can spend credits or whose setting is unknown.
func (c *Client) CheckFree(ctx context.Context) error {
	params := url.Values{"api_token": {c.key}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/app/user?"+params.Encode(), nil)
	if err != nil {
		return ErrAccount
	}
	var profile response
	code, err := c.request(req, &profile)
	if err != nil || code != http.StatusOK || !profile.Success {
		return ErrAccount
	}
	switch string(profile.Data.PremiumEnabled) {
	case "0", `"0"`, "false":
		return nil
	case "1", `"1"`, "true":
		return ErrPremium
	default:
		return ErrAccount
	}
}

// Submit verifies free usage before uploading one private separation.
func (c *Client) Submit(ctx context.Context, source string) (string, error) {
	file, err := os.Open(source)
	if err != nil {
		return "", ErrSource
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > MaxSourceBytes {
		return "", ErrSource
	}
	if !sourceDurationAllowed(source) {
		return "", ErrSource
	}
	if err := c.CheckFree(ctx); err != nil {
		return "", err
	}
	var prefix bytes.Buffer
	writer := multipart.NewWriter(&prefix)
	fields := [][2]string{
		{"api_token", c.key},
		{"sep_type", "40"},     // BS RoFormer
		{"add_opt1", "171"},    // 124 bands
		{"output_format", "0"}, // MP3 320 kbps for Telegram playback.
		{"is_demo", "0"},
	}
	for _, field := range fields {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			return "", ErrSubmit
		}
	}
	if _, err := writer.CreateFormFile("audiofile", "track"+filepath.Ext(source)); err != nil {
		return "", ErrSubmit
	}
	header := append([]byte(nil), prefix.Bytes()...)
	prefix.Reset()
	if err := writer.Close(); err != nil {
		return "", ErrSubmit
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/separation/create",
		io.MultiReader(bytes.NewReader(header), io.LimitReader(file, info.Size()), &prefix))
	if err != nil {
		return "", ErrSubmit
	}
	req.ContentLength = int64(len(header)+prefix.Len()) + info.Size()
	req.Header.Set("Content-Type", writer.FormDataContentType())
	var result response
	code, err := c.request(req, &result)
	msg := strings.ToLower(result.Message + " " + result.Data.Message)
	if code == http.StatusTooManyRequests || strings.Contains(msg, "quota") || strings.Contains(msg, "limit") ||
		strings.Contains(msg, "too many") || strings.Contains(msg, "already in queue") {
		return "", ErrQuota
	}
	if err != nil || code < 200 || code >= 300 || !result.Success || result.Data.Hash == "" {
		return "", ErrSubmit
	}
	return result.Data.Hash, nil
}

func sourceDurationAllowed(path string) bool {
	properties, err := taglib.ReadProperties(path)
	if err != nil {
		// MVSep remains the final validator for formats taglib cannot inspect.
		return true
	}
	return accompanimentDurationAllowed(properties.Length)
}

func accompanimentDurationAllowed(duration time.Duration) bool {
	return duration <= MaxSourceDuration
}

// Result returns an empty URL while the separation is queued or processing.
func (c *Client) Result(ctx context.Context, hash string) (string, error) {
	params := url.Values{"hash": {hash}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/separation/get?"+params.Encode(), nil)
	if err != nil {
		return "", ErrResult
	}
	var result response
	code, err := c.request(req, &result)
	if code == 0 || code == http.StatusTooManyRequests || code >= 500 {
		// The stored hash makes polling safe to retry.
		return "", ctx.Err()
	}
	if err != nil || code != http.StatusOK || !result.Success {
		return "", ErrResult
	}
	switch result.Status {
	case "waiting", "processing", "distributing":
		return "", nil
	case "done":
		for _, file := range result.Data.Files {
			switch strings.ToLower(strings.TrimSpace(file.Type)) {
			case "instrumental", "instrum", "other":
				if validResultURL(file.URL) {
					return file.URL, nil
				}
			}
		}
	}
	return "", ErrResult
}

func validResultURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "mvsep.com" || strings.HasSuffix(host, ".mvsep.com")
}

func (c *Client) Download(ctx context.Context, rawURL string, dst io.Writer) error {
	if !validResultURL(rawURL) {
		return ErrResult
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return ErrResult
	}
	res, err := c.http.Do(req)
	if err != nil {
		return ErrResult
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength > maxResultBytes {
		return ErrResult
	}
	n, err := io.Copy(dst, io.LimitReader(res.Body, maxResultBytes+1))
	if err != nil || n == 0 || n > maxResultBytes {
		return ErrResult
	}
	return nil
}
