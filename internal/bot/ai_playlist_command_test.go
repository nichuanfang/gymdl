package bot

import (
	"strings"
	"testing"
)

func TestAIPlaylistCommandRequestTrimsAndLimitsTheme(t *testing.T) {
	got, err := aiPlaylistCommandRequest("  雨夜纯音乐  ")
	if err != nil || got != "雨夜纯音乐" {
		t.Fatalf("theme = %q, %v", got, err)
	}

	got, err = aiPlaylistCommandRequest(strings.Repeat("歌", aiPlaylistRequestMaxRunes))
	if err != nil || len([]rune(got)) != aiPlaylistRequestMaxRunes {
		t.Fatalf("maximum-length theme rejected: %d runes, %v", len([]rune(got)), err)
	}
	if _, err := aiPlaylistCommandRequest(strings.Repeat("歌", aiPlaylistRequestMaxRunes+1)); err == nil {
		t.Fatal("overlong theme should be rejected")
	}
}
