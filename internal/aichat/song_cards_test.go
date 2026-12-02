package aichat

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseSongCards(t *testing.T) {
	tests := []struct {
		name      string
		reply     string
		wantBody  string
		wantReply bool
		wantIDs   []int
	}{
		{
			name:     "only cards",
			reply:    "适合夜里的轻快电子\n[[song_cards:only:3,1]]",
			wantBody: "适合夜里的轻快电子",
			wantIDs:  []int{3, 1},
		},
		{
			name:      "cards with reply",
			reply:     "最近偏好人声流行。\n\n## 可以试试\n[[song_cards:with_reply:2]]",
			wantBody:  "最近偏好人声流行。\n\n## 可以试试",
			wantReply: true,
			wantIDs:   []int{2},
		},
		{
			name:     "marker must be last line",
			reply:    "先看结果\n[[song_cards:only:1]]\n后面还有正文",
			wantBody: "先看结果\n\n后面还有正文",
		},
		{
			name:     "multiple markers ignored",
			reply:    "结果\n[[song_cards:only:1]]\n[[song_cards:only:2]]",
			wantBody: "结果",
		},
		{
			name:     "invalid mode ignored",
			reply:    "结果\n[[song_cards:maybe:1]]",
			wantBody: "结果",
		},
		{
			name:     "invalid ids are skipped",
			reply:    "结果\n[[song_cards:only:0,-1,2,x]]",
			wantBody: "结果",
			wantIDs:  []int{2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, withReply, ids := parseSongCards(tt.reply)
			if body != tt.wantBody || withReply != tt.wantReply {
				t.Fatalf("parseSongCards() = (%q, %v), want (%q, %v)", body, withReply, tt.wantBody, tt.wantReply)
			}
			if len(ids) != len(tt.wantIDs) {
				t.Fatalf("ids = %v, want %v", ids, tt.wantIDs)
			}
			for index := range ids {
				if ids[index] != tt.wantIDs[index] {
					t.Fatalf("ids = %v, want %v", ids, tt.wantIDs)
				}
			}
		})
	}
}

func TestEngineSongCardsUseExplicitOrderAndExcludePreviousBatch(t *testing.T) {
	results := []SearchResult{
		{Platform: "netease", SongID: "1", Name: "A", Artists: "甲", URL: "https://example.test/a"},
		{Platform: "qq", SongID: "2", Name: "B", Artists: "乙", URL: "https://example.test/b"},
		{Platform: "youtube", SongID: "3", Name: "C", Artists: "丙", URL: "https://example.test/c"},
	}
	model := &fakeModel{responses: []string{
		completion("", `[{"id":"c1","type":"function","function":{"name":"search_music","arguments":"{\"titles\":[\"A\",\"B\",\"C\"]}"}}]`),
		completion("换个顺序听\n[[song_cards:only:1,3,2]]", ""),
	}}
	server := httptest.NewServer(model)
	defer server.Close()
	engine, store := newTestEngine(t, server.URL, []Tool{searchMusicTestTool(results)})
	out, err := engine.Respond(context.Background(), TurnInput{
		UserID: 1, ChatID: 1, Text: "换一批",
		PreviousCandidates: []Candidate{{Name: "A", Artist: "甲"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Reply != "换个顺序听" || out.KeepReply {
		t.Fatalf("reply = %q keepReply=%v", out.Reply, out.KeepReply)
	}
	if len(out.Candidates) != 2 || out.Candidates[0].Name != "C" || out.Candidates[1].Name != "B" {
		t.Fatalf("candidates = %#v", out.Candidates)
	}
	history, err := store.History(1, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Fatalf("history = %#v", history)
	}
	if strings.Contains(history[1].Content, "song_cards") || !strings.Contains(history[1].Content, "C") || !strings.Contains(history[1].Content, "B") {
		t.Fatalf("assistant history = %q", history[1].Content)
	}
}

func TestEngineWithReplyKeepsAnalysisAndAddsCards(t *testing.T) {
	results := []SearchResult{
		{Platform: "netease", SongID: "1", Name: "A", Artists: "甲", URL: "https://example.test/a"},
		{Platform: "qq", SongID: "2", Name: "B", Artists: "乙", URL: "https://example.test/b"},
	}
	model := &fakeModel{responses: []string{
		completion("", `[{"id":"c1","type":"function","function":{"name":"search_music","arguments":"{}"}}]`),
		completion("分析结论\n\n[[song_cards:with_reply:2]]", ""),
	}}
	server := httptest.NewServer(model)
	defer server.Close()
	engine, _ := newTestEngine(t, server.URL, []Tool{searchMusicTestTool(results)})
	out, err := engine.Respond(context.Background(), TurnInput{UserID: 1, ChatID: 1, Text: "分析后推荐"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.KeepReply || out.Reply != "分析结论" {
		t.Fatalf("reply = %q keepReply=%v", out.Reply, out.KeepReply)
	}
	if len(out.Candidates) != 1 || out.Candidates[0].Name != "B" {
		t.Fatalf("candidates = %#v", out.Candidates)
	}
}

func TestEngineDoesNotCreateCardsWithoutMarker(t *testing.T) {
	model := &fakeModel{responses: []string{
		completion("", `[{"id":"c1","type":"function","function":{"name":"search_music","arguments":"{}"}}]`),
		completion("暂时没有合适的歌。", ""),
	}}
	server := httptest.NewServer(model)
	defer server.Close()
	engine, _ := newTestEngine(t, server.URL, []Tool{searchMusicTestTool([]SearchResult{
		{Platform: "netease", SongID: "1", Name: "A", Artists: "甲", URL: "https://example.test/a"},
	})})
	out, err := engine.Respond(context.Background(), TurnInput{UserID: 1, ChatID: 1, Text: "随便看看"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Candidates) != 0 || out.Reply != "暂时没有合适的歌。" {
		t.Fatalf("output = %#v", out)
	}
}

func TestEngineReportsUnderstandingFirst(t *testing.T) {
	model := &fakeModel{responses: []string{completion("你好。", "")}}
	server := httptest.NewServer(model)
	defer server.Close()
	engine, _ := newTestEngine(t, server.URL, nil)
	var stages []string
	ctx := WithProgress(context.Background(), func(stage string) {
		stages = append(stages, stage)
	})
	if _, err := engine.Respond(ctx, TurnInput{UserID: 1, ChatID: 1, Text: "你好"}); err != nil {
		t.Fatal(err)
	}
	if len(stages) == 0 || stages[0] != UnderstandingProgress {
		t.Fatalf("stages = %v", stages)
	}
}

func searchMusicTestTool(results []SearchResult) Tool {
	return Tool{
		Name:       "search_music",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
		Run: func(ctx context.Context, _ map[string]any) (string, error) {
			collector := CollectorFrom(ctx)
			for _, result := range results {
				collector.AddResult(result)
			}
			return "search results", nil
		},
	}
}
