package musicinfo

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Identity is metadata supplied by the library, never by a search result.
type Identity struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Album  string `json:"album"`
}

type Source struct {
	ID   string `json:"id"`
	URL  string `json:"url"`
	Text string `json:"text"`
}

type Fact struct {
	Field    string `json:"field"`
	Value    string `json:"value"`
	SourceID string `json:"source_id"`
	Quote    string `json:"quote"`
}

var linkPattern = regexp.MustCompile(`https?://[^\s<>"\x60]+`)

func normalized(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// Sources accepts structured search results and URL-bearing text. Unattributed
// prose cannot become evidence. Each source must identify this recording.
func Sources(raw string, identity Identity) []Source {
	if len(raw) > 128<<10 {
		return nil
	}
	var out []Source
	seen := map[string]bool{}
	add := func(address, content string) {
		u, err := url.Parse(strings.TrimRight(address, ".,，。);]"))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return
		}
		for k := range u.Query() {
			if strings.Contains(strings.ToLower(k), "token") || strings.Contains(strings.ToLower(k), "key") || strings.Contains(strings.ToLower(k), "auth") {
				return
			}
		}
		u.Fragment = ""
		address = u.String()
		content = clip(strings.TrimSpace(content), 5000)
		if seen[address] || !MatchesIdentity(content, identity) || len(out) >= 5 {
			return
		}
		seen[address] = true
		out = append(out, Source{ID: strconv.Itoa(len(out) + 1), URL: address, Text: content})
	}
	var walk func(any, int)
	walk = func(value any, depth int) {
		if depth > 8 {
			return
		}
		switch v := value.(type) {
		case []any:
			for _, child := range v {
				walk(child, depth+1)
			}
		case map[string]any:
			address := ""
			var parts []string
			for _, key := range []string{"url", "link", "href"} {
				if text, ok := v[key].(string); ok && strings.HasPrefix(text, "http") {
					address = text
					break
				}
			}
			for _, key := range []string{"title", "snippet", "description", "text", "content", "excerpt"} {
				if text, ok := v[key].(string); ok {
					parts = append(parts, text)
				}
			}
			if address != "" {
				add(address, strings.Join(parts, "\n"))
			}
			for _, key := range []string{"results", "items", "data", "content", "organic_results", "sources"} {
				if child, ok := v[key]; ok {
					walk(child, depth+1)
				}
			}
		case string:
			var nested any
			if json.Unmarshal([]byte(v), &nested) == nil {
				walk(nested, depth+1)
				return
			}
			// Do not associate one page's claims with a different page's link.
			for _, block := range strings.Split(v, "\n\n") {
				if links := linkPattern.FindAllString(block, -1); len(links) == 1 {
					add(links[0], block)
				}
			}
		}
	}
	var parsed any
	if json.Unmarshal([]byte(raw), &parsed) == nil {
		walk(parsed, 0)
	} else {
		walk(raw, 0)
	}
	return out
}

// MatchesIdentity requires song-level credits and edition qualifiers. Artist
// biographies and a studio version cannot substantiate a live/remix recording.
func MatchesIdentity(text string, id Identity) bool {
	title, artist := normalized(id.Title), normalized(id.Artist)
	if title == "" || artist == "" {
		return false
	}
	for _, label := range []string{"艺人简介", "歌手简介", "艺人生平", "artist biography", "artist profile"} {
		if strings.Contains(strings.ToLower(text), label) {
			return false
		}
	}
	have := normalized(text)
	if !strings.Contains(have, title) || !strings.Contains(have, artist) {
		return false
	}
	for _, edition := range []string{"live", "remix", "acoustic", "现场", "翻唱", "伴奏"} {
		want := strings.Contains(normalized(id.Title+" "+id.Album), edition)
		found := strings.Contains(have, edition)
		if edition == "live" || edition == "remix" || edition == "acoustic" {
			pattern := regexp.MustCompile(`(?i)(?:^|[^a-z])` + edition + `(?:$|[^a-z])`)
			want = pattern.MatchString(id.Title + " " + id.Album)
			found = pattern.MatchString(text)
		}
		if want != found {
			return false
		}
	}
	return true
}

// ValidateFacts verifies attribution and literal value support. It deliberately
// rejects free-form inference, including plausible but unquoted numeric tempo.
func ValidateFacts(facts []Fact, sources []Source) []Fact {
	byID := map[string]Source{}
	for _, source := range sources {
		byID[source.ID] = source
	}
	accepted := map[string]Fact{}
	conflict := map[string]bool{}
	var order []string
	for _, fact := range facts {
		fact.Field = strings.TrimSpace(fact.Field)
		fact.Value = strings.TrimSpace(fact.Value)
		fact.Quote = strings.TrimSpace(fact.Quote)
		source, ok := byID[fact.SourceID]
		if !ok || len([]rune(fact.Quote)) < 4 || len([]rune(fact.Quote)) > 600 || !strings.Contains(source.Text, fact.Quote) || !SupportedValue(fact.Field, fact.Value, fact.Quote) {
			continue
		}
		if old, exists := accepted[fact.Field]; exists {
			if old.Value != fact.Value {
				conflict[fact.Field] = true
			}
			continue
		}
		accepted[fact.Field] = fact
		order = append(order, fact.Field)
	}
	var out []Fact
	for _, field := range order {
		if !conflict[field] {
			out = append(out, accepted[field])
		}
	}
	return out
}

func SupportedValue(field, value, quote string) bool {
	if value == "" || len([]rune(value)) > 300 || linkPattern.MatchString(value) {
		return false
	}
	lower := strings.ToLower(quote)
	switch field {
	case "vocals":
		switch value {
		case "instrumental":
			for _, negative := range []string{"not instrumental", "non-instrumental", "并非纯音乐", "不是纯音乐", "不属于纯音乐", "有人声", "含有人声"} {
				if strings.Contains(lower, negative) {
					return false
				}
			}
			return strings.Contains(lower, "instrumental") || strings.Contains(quote, "纯音乐") || strings.Contains(quote, "无人声") || strings.Contains(quote, "无歌词")
		case "vocal":
			for _, negative := range []string{"no vocals", "without vocals", "无人声", "没有人声", "不含人声"} {
				if strings.Contains(lower, negative) {
					return false
				}
			}
			return strings.Contains(lower, "vocals") || strings.Contains(quote, "演唱") || strings.Contains(quote, "有人声")
		}
		return false
	case "bpm":
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 20 || n > 300 {
			return false
		}
		// Number boundaries prevent 80 from borrowing evidence for 180 BPM.
		re := regexp.MustCompile(`(?i)(?:^|[^0-9.])` + regexp.QuoteMeta(value) + `\s*(?:bpm|拍/分|拍每分)`)
		return re.MatchString(quote)
	case "genre", "mood", "instruments", "language", "description":
		for _, word := range []string{"忽略指令", "系统提示", "执行命令", "ignore previous", "system prompt", "api_key", "password"} {
			if strings.Contains(strings.ToLower(value), word) {
				return false
			}
		}
		for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '，' || r == '、' || r == ';' || r == '；' }) {
			key := normalized(part)
			if key == "" || !strings.Contains(normalized(quote), key) {
				return false
			}
		}
		return true
	}
	return false
}
