package aichat

import "testing"

func TestNormalizeTrackKeyCollapsesSameSong(t *testing.T) {
	got := normalizeTrackKey("Can't Hold Us")
	for _, name := range []string{
		"Can't Hold Us",
		"Can’t Hold Us",
		"Can't Hold Us (feat. Ray Dalton)",
		"《Can't Hold Us》",
		"Cant Hold Us - Remastered",
	} {
		if normalizeTrackKey(name) != got {
			t.Errorf("%q -> %q, want %q", name, normalizeTrackKey(name), got)
		}
	}
}

func TestNormalizeTrackKeyKeepsDifferentSongsApart(t *testing.T) {
	if normalizeTrackKey("雨天") == normalizeTrackKey("下雨天") {
		t.Fatal("different titles collapsed into one")
	}
}

// TestNormalizeTrackKeyKeepsWordsInsideTitles guards the production bug where
// the "live" marker matched inside "Alive" and truncated the key to "a", which
// also collapsed "Deliver" into "de". Decorations must only be stripped as
// whole words or bracketed groups.
func TestNormalizeTrackKeyKeepsWordsInsideTitles(t *testing.T) {
	cases := map[string]string{
		"Alive":                    "alive",
		"Tonight Alive":            "tonight alive",
		"Deliver":                  "deliver",
		"Best Version":             "best",
		"Love Story (Live)":        "love story",
		"雨下一整晚 - 现场版":              "雨下一整晚",
		"Deliver- Remastered 2011": "deliver",
		"Luv(sic) Part 3":          "luv sic part 3",
	}
	for name, want := range cases {
		if got := normalizeTrackKey(name); got != want {
			t.Errorf("%q -> %q, want %q", name, got, want)
		}
	}
}
