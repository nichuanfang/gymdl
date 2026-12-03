package aichat

import (
	"encoding/json"
	"unicode/utf8"
)

const (
	maxContextBytes    = 96 << 10
	maxHistoryBytes    = 24 << 10
	maxHistoryRowBytes = 8 << 10
	maxToolResultBytes = 8 << 10
	maxToolOutputBytes = 32 << 10
)

func prefixBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// boundedHistory retains recent complete turns without changing persisted
// history. Large individual rows are explicitly marked as partial.
func boundedHistory(history []Message) []Message {
	start, size := len(history), 0
	bounded := append([]Message(nil), history...)
	for i := len(bounded) - 1; i >= 0; i-- {
		if len(bounded[i].Content) > maxHistoryRowBytes {
			const note = "\n[历史内容已截断]"
			bounded[i].Content = prefixBytes(bounded[i].Content, maxHistoryRowBytes-len(note)) + note
		}
		if size+len(bounded[i].Content) > maxHistoryBytes {
			break
		}
		size += len(bounded[i].Content)
		start = i
	}
	// An assistant-only fragment would lose the user's original constraints.
	for start < len(bounded) && bounded[start].Role != "user" {
		start++
	}
	return bounded[start:]
}

// boundedToolResult wraps partial data in valid JSON, rather than cutting a
// JSON object in half. The wire size includes escaping and truncation metadata.
func boundedToolResult(result string, limit int) string {
	if len(result) <= limit {
		return result
	}
	encode := func(size int) string {
		data, _ := json.Marshal(struct {
			Truncated bool   `json:"truncated"`
			Content   string `json:"content"`
			Note      string `json:"note"`
		}{true, prefixBytes(result, size), "结果不完整，请缩小查询范围。"})
		return string(data)
	}
	if len(encode(0)) > limit {
		return `{"truncated":true}`
	}
	low, high := 0, min(len(result), limit)
	for low < high {
		mid := low + (high-low+1)/2
		if len(encode(mid)) <= limit {
			low = mid
		} else {
			high = mid - 1
		}
	}
	return encode(low)
}
