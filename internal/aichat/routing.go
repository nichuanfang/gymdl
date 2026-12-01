package aichat

import (
	"slices"
	"strings"
)

// skillTriggers maps a skill to the user phrasings that should load it. It is a
// deterministic backstop for the model: prompt engineering alone was measured
// to miss the right skill in roughly half of realistic turns.
var skillTriggers = map[string][]string{
	"music-recommendation":      {"推荐", "想听", "适合", "来点", "有什么歌", "想找点"},
	"music-discovery-by-artist": {"喜欢", "类似", "像", "同风格", "这个歌手", "这种风格"},
	"music-library-query":       {"我有没有", "我的库", "库里", "下载过", "多少首", "收藏", "有没有这"},
	"music-download-failure":    {"失败", "报错", "下载不了", "下载失败", "-462", "503", "风控", "401", "403"},
	"music-download-plan":       {"批量", "一次下完", "这批", "怎么下最快", "一起下"},
	"music-playlist-curation":   {"分类", "整理歌单", "分个类", "归类", "按主题", "整理成", "检查歌单", "普通歌单"},
	"music-lyrics-search":       {"歌词", "这句词", "唱的什么", "什么歌里"},
	"music-metadata-normalize":  {"标签", "流派", "艺人名", "专辑名", "元数据"},
	"music-favorite-status":     {"收藏同步", "上一轮", "入库队列", "同步状态"},
	"music-rediscover":          {"遗珠", "曲库缺", "听过但没有"},
	"music-playlist-lookup":     {"歌单说明", "歌单描述", "有哪些歌单"},
	"music-ai-playlist":         {"ai歌单", "生成歌单", "更新歌单", "新建歌单", "像这首歌"},
	"music-accompaniment":       {"伴奏", "提取伴奏", "去人声"},
}

// RouteTurnSkills loads the current message's skills. A short theme sent after
// the assistant asked for a playlist theme is still an AI playlist request.
func RouteTurnSkills(text string, history []Message, mounted []string) []string {
	names := RouteSkills(text, mounted)
	if containsString(names, "music-ai-playlist") || !containsString(mounted, "music-ai-playlist") {
		return names
	}
	if len(names) > 0 || !assistantAskedForPlaylistTheme(history) {
		return names
	}
	return append(names, "music-ai-playlist")
}

func assistantAskedForPlaylistTheme(history []Message) bool {
	for index := len(history) - 1; index >= 0; index-- {
		if history[index].Role != "assistant" {
			continue
		}
		text := history[index].Content
		if !strings.Contains(text, "主题") || !strings.Contains(text, "歌单") {
			return false
		}
		return strings.ContainsAny(text, "？?") || strings.Contains(text, "告诉我") ||
			strings.Contains(text, "请提供") || strings.Contains(text, "想要什么")
	}
	return false
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// RouteSkills returns the skills whose trigger words appear in the user's
// message, filtered by what is actually mounted.
func RouteSkills(text string, mounted []string) []string {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "" {
		return nil
	}
	allowed := make(map[string]bool, len(mounted))
	for _, name := range mounted {
		allowed[name] = true
	}
	out := make([]string, 0, 2)
	for name, triggers := range skillTriggers {
		if !allowed[name] {
			continue
		}
		for _, trigger := range triggers {
			if strings.Contains(text, strings.ToLower(trigger)) {
				out = append(out, name)
				break
			}
		}
	}
	slices.Sort(out)
	return narrowConflictingSkills(text, out)
}

// narrowConflictingSkills keeps a library playlist request from also loading
// external similar-song search. "像" is shared by both skills.
func narrowConflictingSkills(text string, names []string) []string {
	if !containsString(names, "music-ai-playlist") {
		return names
	}
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "歌单") && !strings.Contains(lower, "像这首歌") {
		return names
	}
	kept := make([]string, 0, len(names))
	for _, name := range names {
		if name == "music-discovery-by-artist" {
			continue
		}
		kept = append(kept, name)
	}
	return kept
}

// SkillHint renders the routing result as a short instruction appended to the
// system prompt for this turn only.
func SkillHint(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "\n\n本轮相关技能：" + strings.Join(names, "、") + "。作答前先调用 load_skill 载入。"
}
