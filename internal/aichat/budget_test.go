package aichat

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestToolOutputBudgetStopsFurtherCallsAndAllowsFinalAnswer(t *testing.T) {
	const call = `[{"id":"c","type":"function","function":{"name":"large","arguments":"{}"}}]`
	model := &fakeModel{}
	for range 4 {
		model.responses = append(model.responses, completion("", call))
	}
	model.responses = append(model.responses, completion("结果不完整，请缩小范围。", ""))
	server := httptest.NewServer(model)
	defer server.Close()
	calls := 0
	engine, _ := newTestEngine(t, server.URL, []Tool{{
		Name: "large", Parameters: map[string]any{"type": "object"},
		Run: func(context.Context, map[string]any) (string, error) {
			calls++
			return strings.Repeat("a", 100000), nil
		},
	}})
	engine.cfg.MaxToolRounds = 20
	out, err := engine.Respond(t.Context(), TurnInput{UserID: 1, ChatID: 1, Text: "查询"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 4 || len(model.requests) != 5 || !strings.Contains(out.Reply, "不完整") {
		t.Fatalf("calls=%d, requests=%d, reply=%s", calls, len(model.requests), out.Reply)
	}
	final := model.requests[len(model.requests)-1]
	if final["tools"] != nil {
		t.Fatal("exhausted output budget must force a final answer")
	}
	size := 0
	for _, raw := range final["messages"].([]any) {
		msg := raw.(map[string]any)
		if msg["role"] != "tool" {
			continue
		}
		content := msg["content"].(string)
		size += len(content)
		if len(content) > maxToolResultBytes || !json.Valid([]byte(content)) || !strings.Contains(content, `"truncated":true`) {
			t.Fatal("partial output must stay bounded and valid JSON")
		}
	}
	if size > maxToolOutputBytes {
		t.Fatalf("tool output grew to %d bytes", size)
	}
}

func TestBoundedToolResultPreservesUnicodeAndEscaping(t *testing.T) {
	for _, text := range []string{strings.Repeat("歌", 5000), strings.Repeat("\n\"\\", 5000)} {
		result := boundedToolResult(text, 1000)
		if len(result) > 1000 || !utf8.ValidString(result) || !json.Valid([]byte(result)) {
			t.Fatalf("invalid truncated result: bytes=%d", len(result))
		}
	}
}

func TestContextBudgetRejectsOversizedRequestBeforeSending(t *testing.T) {
	model := &fakeModel{}
	server := httptest.NewServer(model)
	defer server.Close()
	engine, _ := newTestEngine(t, server.URL, nil)
	engine.cfg.SystemPrompt = strings.Repeat("a", maxContextBytes)
	_, err := engine.Respond(t.Context(), TurnInput{UserID: 1, ChatID: 1, Text: "hi"})
	if err == nil || !strings.Contains(err.Error(), "context budget") || len(model.requests) != 0 {
		t.Fatalf("oversized request reached provider: requests=%d, err=%v", len(model.requests), err)
	}
}

func TestHistoryBudgetKeepsRecentCompleteTurns(t *testing.T) {
	model := &fakeModel{responses: []string{completion("继续", "")}}
	server := httptest.NewServer(model)
	defer server.Close()
	engine, store := newTestEngine(t, server.URL, nil)
	var history []Message
	for i := range 8 {
		marker := string(rune('A' + i))
		history = append(history, Message{Role: "user", Content: marker + strings.Repeat("歌", 3000)},
			Message{Role: "assistant", Content: marker + strings.Repeat("曲", 3000)})
	}
	if err := store.AppendMessages(1, 1, history, historyRowLimit); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Respond(t.Context(), TurnInput{UserID: 1, ChatID: 1, Text: "继续"}); err != nil {
		t.Fatal(err)
	}
	messages := model.requests[0]["messages"].([]any)
	if messages[1].(map[string]any)["role"] != "user" {
		t.Fatal("history started with an orphaned assistant reply")
	}
	bytes := 0
	var replay string
	for _, raw := range messages[1 : len(messages)-1] {
		content := raw.(map[string]any)["content"].(string)
		if !utf8.ValidString(content) {
			t.Fatal("history truncation corrupted UTF-8")
		}
		bytes += len(content)
		replay += content
	}
	if bytes > maxHistoryBytes || strings.Contains(replay, "A歌") || !strings.Contains(replay, "H歌") || !strings.Contains(replay, "H曲") {
		t.Fatalf("wrong history selection: bytes=%d", bytes)
	}
	stored, err := store.History(1, 1, historyRowLimit)
	if err != nil || len(stored) != 18 || stored[0].Content != history[0].Content {
		t.Fatal("context budget must not rewrite persisted history")
	}
}
