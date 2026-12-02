package aichat

import (
	"regexp"
	"strconv"
	"strings"
)

var songCardMarker = regexp.MustCompile(`\[\[song_cards:[^\r\n]*?(?:\]\]|$)`)

// parseSongCards strips control markers even if the model emits an invalid one.
// Only a single marker at the end of the reply can select songs.
func parseSongCards(reply string) (body string, withReply bool, numbers []int) {
	reply = strings.TrimSpace(reply)
	body = strings.TrimSpace(songCardMarker.ReplaceAllString(reply, ""))
	found := songCardMarker.FindAllStringIndex(reply, 2)
	if len(found) != 1 || found[0][1] != len(reply) {
		return body, false, nil
	}
	marker, ok := strings.CutSuffix(reply[found[0][0]+len("[[song_cards:"):], "]]")
	if !ok {
		return body, false, nil
	}
	mode, ids, ok := strings.Cut(marker, ":")
	if !ok || (mode != "only" && mode != "with_reply") {
		return body, false, nil
	}
	for _, id := range strings.Split(ids, ",") {
		number, err := strconv.Atoi(strings.TrimSpace(id))
		if err == nil && number > 0 {
			numbers = append(numbers, number)
		}
	}
	return body, mode == "with_reply", numbers
}

func candidateTrackKey(title, artist string) string {
	return normalizeTrackKey(title) + "\x00" + strings.ToLower(strings.Join(strings.Fields(artist), " "))
}

func songHistory(candidates []Candidate) string {
	var tracks []string
	for _, song := range candidates {
		label := strings.Join(strings.Fields(song.Title), " ")
		if artist := strings.Join(strings.Fields(song.Artist), " "); artist != "" {
			label += " — " + artist
		}
		label = songCardMarker.ReplaceAllString(label, "")
		tracks = append(tracks, label)
	}
	return strings.Join(tracks, "；")
}
