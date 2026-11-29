package discovery

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nichuanfang/gymdl/internal/musiclink"
	"github.com/nichuanfang/gymdl/utils"
)

func (s *Service) notifyFresh(items []FreshFavorite) {
	if s != nil && s.NotifyFavoriteBatch != nil {
		for _, batch := range freshFavoriteBatches(items) {
			if s.Authorized != nil && !s.Authorized(batch[0].User, batch[0].Chat) {
				continue
			}
			if err := s.NotifyFavoriteBatch(batch); err != nil {
				utils.WarnWithFormat("[Discovery] 新收藏批次发送失败: %v", err)
			}
		}
		return
	}
	if s == nil || len(items) == 0 || (s.Notify == nil && s.NotifySong == nil) {
		return
	}
	users := map[int64]int64{}
	for _, item := range items {
		users[item.Chat] = item.User
	}
	notices := formatFreshFavoriteNotices(items)
	chats := make([]int64, 0, len(notices))
	for chat := range notices {
		chats = append(chats, chat)
	}
	sort.Slice(chats, func(i, j int) bool { return chats[i] < chats[j] })
	for _, chat := range chats {
		if s.Authorized != nil && !s.Authorized(users[chat], chat) {
			continue
		}
		for _, notice := range notices[chat] {
			var err error
			if s.NotifySong != nil {
				err = s.NotifySong(chat, notice.Text, notice.Track, notice.JobID)
			} else {
				err = s.Notify(chat, notice.Text)
			}
			if err != nil {
				utils.WarnWithFormat("[Discovery] 新收藏通知发送失败: %v", err)
			}
		}
	}
}

func freshFavoriteBatches(items []FreshFavorite) [][]FreshFavorite {
	type recipient struct{ user, chat int64 }
	index := make(map[recipient]int)
	var batches [][]FreshFavorite
	for _, item := range items {
		key := recipient{item.User, item.Chat}
		i, ok := index[key]
		if !ok {
			i = len(batches)
			index[key] = i
			batches = append(batches, nil)
		}
		batches[i] = append(batches[i], item)
	}
	return batches
}

type freshNotice struct {
	Text  string
	Track Track
	JobID string
}

func formatFreshFavoriteNotices(items []FreshFavorite) map[int64][]freshNotice {
	type bucket struct {
		order []string
		by    map[string][]FreshFavorite
	}
	buckets := map[int64]*bucket{}
	for _, item := range items {
		b := buckets[item.Chat]
		if b == nil {
			b = &bucket{by: map[string][]FreshFavorite{}}
			buckets[item.Chat] = b
		}
		if _, ok := b.by[item.Platform]; !ok {
			b.order = append(b.order, item.Platform)
		}
		b.by[item.Platform] = append(b.by[item.Platform], item)
	}
	out := make(map[int64][]freshNotice, len(buckets))
	for chat, b := range buckets {
		var cards []freshNotice
		for _, platform := range orderFreshPlatforms(b.order) {
			for _, item := range b.by[platform] {
				footer := "已排队入库。"
				if item.JobID != "" {
					footer = "已排队入库。还没开始时可以先别下载。"
				}
				cards = append(cards, freshNotice{Text: FreshCardText(platform, item.Track, footer), Track: item.Track, JobID: item.JobID})
			}
		}
		out[chat] = cards
	}
	return out
}

func orderFreshPlatforms(platforms []string) []string {
	rank := map[string]int{"netease": 0, "qq": 1, "youtube": 2}
	ordered := append([]string(nil), platforms...)
	sort.SliceStable(ordered, func(i, j int) bool {
		left, leftOK := rank[ordered[i]]
		right, rightOK := rank[ordered[j]]
		if leftOK && rightOK {
			return left < right
		}
		if leftOK != rightOK {
			return leftOK
		}
		return ordered[i] < ordered[j]
	})
	return ordered
}

func renderFreshFavoriteCard(platform string, track Track) string {
	return FreshCardText(platform, track, "已排队入库。")
}

// FreshCardText renders one new-favorite preview. footer is the status line,
// either the queued notice or the cancellation result.
func FreshCardText(platform string, track Track, footer string) string {
	var text strings.Builder
	fmt.Fprintf(&text, "🎵 <b>收藏有新歌 · %s</b>\n", utils.EscapeHTML(freshPlatformLabel(platform)))
	text.WriteString("──────────────────\n")
	fmt.Fprintf(&text, "歌曲: %s\n", freshListenTitle(track.Title, track.URL))
	if artist := strings.TrimSpace(track.Artist); artist != "" {
		fmt.Fprintf(&text, "艺人: %s\n", utils.EscapeHTML(truncateRunes(artist, 32)))
	}
	if album := strings.TrimSpace(track.Album); album != "" {
		fmt.Fprintf(&text, "专辑: %s\n", utils.EscapeHTML(truncateRunes(album, 32)))
	}
	if track.Duration > 0 {
		fmt.Fprintf(&text, "时长: %d:%02d\n", track.Duration/60, track.Duration%60)
	}
	if footer = strings.TrimSpace(footer); footer != "" {
		text.WriteString("\n")
		text.WriteString(utils.EscapeHTML(footer))
	}
	return strings.TrimRight(text.String(), "\n")
}

func freshListenTitle(title, rawURL string) string {
	shown := utils.EscapeHTML(truncateRunes(strings.TrimSpace(title), 32))
	if shown == "" {
		shown = "未命名"
	}
	rawURL = strings.TrimSpace(musiclink.DirectAppLink(rawURL))
	if !strings.HasPrefix(rawURL, "https://") && !strings.HasPrefix(rawURL, "http://") {
		return shown
	}
	href := strings.ReplaceAll(utils.EscapeHTML(rawURL), `"`, "&quot;")
	return `<a href="` + href + `">` + shown + `</a>`
}

func freshPlatformLabel(platform string) string {
	switch platform {
	case "netease":
		return "网易云"
	case "qq":
		return "QQ 音乐"
	case "youtube":
		return "YouTube"
	default:
		platform = strings.TrimSpace(platform)
		if platform == "" {
			return "收藏"
		}
		return platform
	}
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit-1]) + "…"
}
