package bot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/aichat"
)

func TestAIMCPDiscoveryRecoversAfterCooldownWithoutBlockingCachedTools(t *testing.T) {
	s := server.NewMCPServer("test", "1.0")
	s.AddTool(mcp.NewTool("lookup"), func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("found"), nil
	})
	handler := server.NewStreamableHTTPServer(s)
	var available, slow atomic.Bool
	var requests atomic.Int64
	started, release := make(chan struct{}, 1), make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if !available.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		if slow.CompareAndSwap(true, false) {
			started <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer ts.Close()
	clients := aichat.NewMCPClients([]config.MCPServerConfig{{Name: "recover", URL: ts.URL, AllowedTools: []string{"lookup"}}})
	defer clients[0].Close()
	app := &BotApp{aiMCP: clients}
	if tools := app.loadAIMCPTools(t.Context()); len(tools) != 0 {
		t.Fatal("failed endpoint exposed tools")
	}
	before := requests.Load()
	app.currentAIMCPToolsContext(t.Context())
	if requests.Load() != before {
		t.Fatal("discovery retried before its cooldown expired")
	}
	available.Store(true)
	slow.Store(true)
	app.aiMCPMu.Lock()
	app.aiMCPRetryAt = time.Now().Add(-time.Second)
	app.aiMCPTools = []aichat.Tool{{Name: "cached"}}
	app.aiMCPMu.Unlock()
	done := make(chan []aichat.Tool, 1)
	go func() { done <- app.currentAIMCPToolsContext(t.Context()) }()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("discovery did not retry")
	}
	cached := make(chan []aichat.Tool, 1)
	go func() { cached <- app.currentAIMCPToolsContext(t.Context()) }()
	select {
	case tools := <-cached:
		if len(tools) != 1 || tools[0].Name != "cached" {
			t.Fatal("cached tools disappeared during discovery")
		}
	case <-time.After(time.Second):
		t.Fatal("another chat blocked behind network discovery")
	}
	close(release)
	select {
	case tools := <-done:
		if len(tools) != 1 || tools[0].Name != "mcp_recover_lookup" {
			t.Fatalf("tools did not recover: %+v", tools)
		}
		if result, err := tools[0].Run(t.Context(), nil); err != nil || result != "found" {
			t.Fatalf("recovered tool failed: result=%s, err=%v", result, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recovered discovery did not finish")
	}
}
