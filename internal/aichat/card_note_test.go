package aichat

import "testing"

func TestCardNoteKeepsOneShortSentence(t *testing.T) {
	if got := CardNote("  适合傍晚的人声。  "); got != "适合傍晚的人声。" {
		t.Fatalf("note = %q", got)
	}
	for _, reply := range []string{
		"这一轮只探到前两首，我先给你确认方向对不对。\n- Only Time — Enya",
		"- 人声空灵型",
		"•纯器乐",
		"1. Only Time",
		"1、人声",
		"这是一句超过六十个字的说明，用来确认推荐卡片不会把长回答塞进说明行里，否则按钮又会被文字挤到下面，用户还是看不到下载按钮。",
		"",
	} {
		if got := CardNote(reply); got != "" {
			t.Fatalf("kept %q from %q", got, reply)
		}
	}
}
