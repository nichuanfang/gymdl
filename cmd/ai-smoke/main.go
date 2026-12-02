// Command ai-smoke is a manual, opt-in check for the Telegram agent. It is not
// wired into production and prints only the grounded results it receives.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/internal/aichat"
	"github.com/nichuanfang/gymdl/internal/gin/controller/web"
)

func main() {
	cfgPath := flag.String("config", "", "path to a gymdl config.yaml")
	text := flag.String("text", "推荐两首适合傍晚通勤的歌", "user message")
	dbPath := flag.String("db", "data/ai-smoke.sqlite3", "smoke-test SQLite path")
	flag.Parse()
	if *cfgPath == "" {
		fmt.Fprintln(os.Stderr, "-config is required")
		os.Exit(2)
	}
	cfg := config.LoadConfig(*cfgPath)
	web.EnsureAgentRuntime(cfg)
	store, err := aichat.OpenStore(*dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "store:", err)
		os.Exit(1)
	}
	defer store.Close()
	collector := aichat.NewCollector()
	tools := []aichat.Tool{{
		Name:        "search_music",
		Description: "按歌名搜索真实单曲，返回本轮单曲编号。",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"keyword":  map[string]any{"type": "string"},
				"titles":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"platform": map[string]any{"type": "string"},
			},
		},
		Run: func(ctx context.Context, args map[string]any) (string, error) {
			keyword, _ := args["keyword"].(string)
			rawPlatform, _ := args["platform"].(string)
			var queries []string
			if strings.TrimSpace(keyword) != "" {
				queries = append(queries, keyword)
			}
			if titles, ok := args["titles"].([]any); ok {
				for _, item := range titles {
					if title, ok := item.(string); ok && strings.TrimSpace(title) != "" {
						queries = append(queries, title)
					}
				}
			}
			var lines []string
			for _, query := range queries[:min(len(queries), 5)] {
				items, _, err := web.SearchSinglesForAgent(ctx, query, strings.Split(rawPlatform, ","), 3)
				if err != nil {
					lines = append(lines, "[检索失败] 这次搜索暂时不可用。")
					continue
				}
				for _, item := range items {
					if item.URL == "" || item.Name == "" {
						continue
					}
					number := collector.AddResult(aichat.SearchResult{
						Platform: item.Platform, SongID: item.SongID, SongMID: item.SongMID,
						Name: item.Name, Artists: item.Artists, Album: item.Album,
						DurationSec: item.DurationSec, URL: item.URL, IsVIP: item.IsVIP,
					})
					lines = append(lines, fmt.Sprintf("[单曲 %d] %s — %s | %s", number, item.Name, item.Artists, item.Platform))
				}
			}
			if len(lines) == 0 {
				return "没有搜到合适的单曲。", nil
			}
			return strings.Join(lines, "\n"), nil
		},
	}}
	engine, err := aichat.NewEngine(cfg.AI, store, aichat.HistorySource{}, nil, tools, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "engine:", err)
		os.Exit(1)
	}
	ctx := aichat.WithCollector(context.Background(), collector)
	out, err := engine.Respond(ctx, aichat.TurnInput{UserID: 1, ChatID: 1, Text: *text})
	if err != nil {
		fmt.Fprintln(os.Stderr, "respond:", err)
		os.Exit(1)
	}
	fmt.Println(out.Reply)
	fmt.Printf("\ntools=%s candidates=%d\n", out.ToolNote, len(out.Candidates))
	for _, c := range out.Candidates {
		fmt.Printf("- %s — %s | %s | %s\n", c.Name, c.Artist, c.Platform, c.URL)
	}
}
