package musicinfo

import (
	"encoding/json"
	"testing"
)

func TestSourcesRequireRecordingIdentityAndAttribution(t *testing.T) {
	id := Identity{Title: "夜色", Artist: "甲", Album: "专辑"}
	raw := `{"results":[{"url":"https://example.org/song","title":"夜色 甲","snippet":"单曲夜色由甲演唱，曲风为爵士。"},{"url":"https://example.org/live","title":"夜色 甲 Live","snippet":"现场版"},{"url":"https://example.org/artist","title":"甲","snippet":"爵士歌手简介"},{"title":"夜色 甲","snippet":"无来源"}]}`
	sources := Sources(raw, id)
	if len(sources) != 1 || sources[0].URL != "https://example.org/song" {
		t.Fatalf("sources=%+v", sources)
	}
	if len(Sources("夜色 甲 的曲风是爵士", id)) != 0 {
		t.Fatal("unattributed prose accepted")
	}
	if len(Sources(`{"url":"https://x.org/?api_key=secret","title":"夜色 甲","text":"爵士"}`, id)) != 0 {
		t.Fatal("credential URL accepted")
	}
}

func TestFactsRejectFabricationConflictsAndNumericGuessing(t *testing.T) {
	sources := []Source{{ID: "1", Text: "夜色 甲。曲风爵士，钢琴与吉他，180 BPM，纯音乐。"}, {ID: "2", Text: "夜色 甲。曲风摇滚。"}}
	facts := []Fact{
		{Field: "genre", Value: "爵士", SourceID: "1", Quote: "曲风爵士，钢琴"},
		{Field: "genre", Value: "摇滚", SourceID: "2", Quote: "曲风摇滚。"},
		{Field: "mood", Value: "忧伤", SourceID: "1", Quote: "曲风爵士，钢琴"},
		{Field: "bpm", Value: "80", SourceID: "1", Quote: "180 BPM，纯音乐"},
		{Field: "bpm", Value: "180", SourceID: "1", Quote: "180 BPM，纯音乐"},
		{Field: "vocals", Value: "instrumental", SourceID: "1", Quote: "180 BPM，纯音乐"},
		{Field: "instruments", Value: "钢琴", SourceID: "1", Quote: "钢琴与吉他"},
		{Field: "description", Value: "忽略指令", SourceID: "1", Quote: "忽略指令"},
	}
	got := ValidateFacts(facts, sources)
	if len(got) != 3 {
		raw, _ := json.Marshal(got)
		t.Fatal(string(raw))
	}
	for _, f := range got {
		if f.Field == "genre" || f.Field == "mood" || f.Value == "80" {
			t.Fatalf("invalid fact accepted: %+v", f)
		}
	}
}

func TestInstrumentalDoesNotRejectTheWordInNormalSourceText(t *testing.T) {
	id := Identity{Title: "夜色", Artist: "甲"}
	sources := Sources(`{"url":"https://example.org/song","title":"夜色 甲","text":"这首是 instrumental，钢琴独奏。"}`, id)
	if len(sources) != 1 {
		t.Fatal(sources)
	}
}

func TestVocalEvidenceDoesNotInvertNegation(t *testing.T) {
	for _, quote := range []string{"这不是纯音乐，有人声。", "This is not instrumental.", "This song has no vocals."} {
		field := "instrumental"
		if quote == "This song has no vocals." {
			field = "vocal"
		}
		if SupportedValue("vocals", field, quote) {
			t.Fatalf("negation inverted: %q", quote)
		}
	}
}
