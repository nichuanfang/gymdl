package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/utils"
)

func TestBodyWriterBoundsCapturedResponseWithoutTruncatingClient(t *testing.T) {
	var captured bytes.Buffer
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writer := &bodyWriter{ResponseWriter: context.Writer, body: &captured}
	data := bytes.Repeat([]byte("x"), maxLoggedResponseBytes+1024)
	writer.Header().Set("Content-Type", "application/json")
	written, err := writer.Write(data)
	if err != nil || written != len(data) {
		t.Fatalf("write = %d, %v", written, err)
	}
	if captured.Len() != maxLoggedResponseBytes {
		t.Fatalf("captured response size = %d", captured.Len())
	}
	if got := recorder.Body.Len(); got != len(data) {
		t.Fatalf("client response size = %d", got)
	}
	captured.Reset()
	writer.Header().Set("Content-Type", "audio/ogg")
	_, _ = writer.Write(data)
	if captured.Len() != 0 || recorder.Body.Len() != 2*len(data) {
		t.Fatalf("audio must pass through without buffering")
	}
}

func TestGinLoggerRecordsNonJSONHTTPFailuresWithoutQuery(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "access.log")
	if err := utils.InitLogger(&config.LogConfig{Mode: 2, Level: 3, File: logPath}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(utils.Sync)
	router := gin.New()
	router.Use(GinLoggerMiddleware())
	router.GET("/preview/:id", func(c *gin.Context) {
		c.Header("Content-Type", "text/html")
		c.Status(http.StatusBadRequest)
	})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/preview/private-value?title=sample-title", nil))
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := string(logged)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(line, "WARN") ||
		!strings.Contains(line, "/preview/:id") || !strings.Contains(line, "status=400") ||
		strings.Contains(line, "sample-title") || strings.Contains(line, "private-value") {
		t.Fatalf("unexpected preview response or access log: status=%d, log=%q", recorder.Code, line)
	}
}
