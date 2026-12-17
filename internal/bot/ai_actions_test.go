package bot

import (
	"strings"
	"testing"

	"github.com/nichuanfang/gymdl/internal/aichat"
)

func TestAIFollowUpCardKeepsConfirmActionsEasyToTap(t *testing.T) {
	collector := aichat.NewCollector()
	collector.AddFollowUp(aichat.FollowUp{Kind: "accompaniment", Token: "selection-1", Label: "晴天 · 周杰伦"})
	collector.AddFollowUp(aichat.FollowUp{Kind: "accompaniment", Token: "selection-2", Label: "夜曲 · 周杰伦"})
	collector.AddFollowUp(aichat.FollowUp{Kind: "accompaniment_search", Query: strings.Repeat("夜", 100)})

	note, markup := (&BotApp{}).aiFollowUpCard(collector)
	if markup == nil || !strings.Contains(note, "选一首提取伴奏") || !strings.Contains(note, "点按钮后才会上传") {
		t.Fatalf("follow-up confirmation is unclear: note=%q markup=%#v", note, markup)
	}
	want := []string{"提取 晴天 · 周杰伦", "提取 夜曲 · 周杰伦", "搜索曲库"}
	if len(markup.InlineKeyboard) != len(want) {
		t.Fatalf("iPhone-friendly actions should each occupy a row: %#v", markup.InlineKeyboard)
	}
	for index, row := range markup.InlineKeyboard {
		if len(row) != 1 || row[0].Text != want[index] {
			t.Fatalf("row %d = %#v, want one full-width %q action", index, row, want[index])
		}
	}
	if !strings.Contains(markup.InlineKeyboard[0][0].Data, "pick|selection-1") ||
		!strings.Contains(markup.InlineKeyboard[1][0].Data, "pick|selection-2") {
		t.Fatal("each visible action must keep its own confirmation token")
	}
	if len([]rune(markup.InlineKeyboard[2][0].InlineQueryChat)) > 90 {
		t.Fatal("search action exceeds a comfortable phone payload size")
	}
}
