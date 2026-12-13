package musicrag

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nichuanfang/gymdl/internal/musicinfo"
)

func TestExtractFactsMakesOneGroundedRequestAndRejectsFabrication(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if len(request.Messages) != 2 || !strings.Contains(request.Messages[0].Content, "不可信数据") || !strings.Contains(request.Messages[1].Content, "钢琴") {
			t.Error("missing data/instruction boundary")
		}
		content := `{"fields":[{"field":"instruments","value":"钢琴","source_id":"1","quote":"钢琴独奏的纯音乐"},{"field":"bpm","value":"120","source_id":"1","quote":"钢琴独奏的纯音乐"}]}`
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": content}}}})
	}))
	defer server.Close()
	facts, err := (ChatClassifier{BaseURL: server.URL, APIKey: "k", Model: "m", Client: server.Client()}).ExtractFacts(context.Background(), Song{Title: "夜色", Artist: "甲"}, []musicinfo.Source{{ID: "1", URL: "https://example.org/song", Text: "夜色 甲，钢琴独奏的纯音乐"}})
	if err != nil || calls != 1 || len(facts) != 1 || facts[0].Field != "instruments" {
		t.Fatalf("facts=%+v calls=%d err=%v", facts, calls, err)
	}
}
