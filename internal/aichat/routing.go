package aichat

import (
	"slices"
	"strings"
)

// skillTriggers maps a skill to the user phrasings that should load it. It is a
// deterministic backstop for the model: prompt engineering alone was measured
// to miss the right skill in roughly half of realistic turns.
var skillTriggers = map[string][]string{
	"music-recommendation":      {"推荐", "想听", "来点", "有什么歌", "想找点", "换一批"},
	"music-discovery-by-artist": {"类似", "相似", "同风格", "这种风格"},
	"music-library-query":       {"我有没有", "我的库", "库里", "曲库有", "下载过", "多少首", "收藏", "有没有这"},
	"music-library-analysis":    {"曲库分析", "曲库构成", "库里都是", "曲库概况", "分析曲库", "曲库风格", "曲库流派"},
	"music-taste-profile":       {"口味", "最近在听", "最近听", "最近喜欢什么", "长期口味", "常听", "听歌习惯", "喜欢的歌手", "我喜欢什么", "我的画像"},
	"music-download-failure":    {"下载不了", "下载失败", "下载报错", "下不下来", "-462"},
	"music-download-plan":       {"批量下载", "一次下完", "怎么下最快", "一起下"},
	"music-playlist-curation":   {"整理歌单", "检查歌单", "普通歌单", "补歌", "补漏", "排序", "播放顺序", "这张歌单", "保存为歌单", "补几首", "补点歌"},
	"music-lyrics-search":       {"歌词", "这句词", "唱的什么", "什么歌里"},
	"music-tag-edit":            {"改标签", "编辑标签", "改元数据", "更新标签", "补全元信息", "补全元数据", "补标签", "音乐标签", "/music_tags"},
	"music-favorite-status":     {"收藏同步", "入库队列", "同步状态"},
	"music-rediscover":          {"遗珠", "曲库缺", "听过但没有"},
	"music-playlist-lookup":     {"歌单说明", "歌单描述", "有哪些歌单"},
	"music-ai-playlist":         {"ai歌单", "ai 歌单", "生成歌单", "生成一张歌单", "更新歌单", "新建歌单", "组歌单", "建个歌单", "做个歌单", "像这首歌"},
	"music-accompaniment":       {"伴奏", "提取伴奏", "去人声"},
}

// RouteTurnSkills loads the current message's skills. A short theme sent after
// the assistant asked for a playlist theme is still an AI playlist request.
func RouteTurnSkills(text string, history []Message, mounted []string) []string {
	names := RouteSkills(text, mounted)
	if len(names) > 0 {
		return names
	}
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "" || slices.Contains([]string{"谢谢", "好的", "好", "嗯", "ok", "不用了", "算了"}, strings.TrimRight(text, "。！!")) {
		return nil
	}
	if containsString(mounted, "music-ai-playlist") && assistantAskedForPlaylistTheme(history) {
		return []string{"music-ai-playlist"}
	}
	if !containsAny(text, "呢", "一点", "一些", "上一轮", "这首", "再来", "换个", "长期", "最近") {
		return nil
	}
	for index := len(history) - 1; index >= 0; index-- {
		if history[index].Role != "user" {
			continue
		}
		if names := RouteSkills(history[index].Content, mounted); len(names) > 0 {
			return names
		}
		// Continue across a chain of short refinements, but stop when an
		// unrelated full request interrupted the conversation.
		if !containsAny(history[index].Content, "呢", "一点", "一些", "上一轮", "这首", "再来", "换个", "长期", "最近") {
			break
		}
	}
	return nil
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
	// Resolve overlap within each clause so explicitly separate requests can
	// combine, even when their skills normally compete.
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune("，,。！？!?；;\n", r)
	}) {
		for _, name := range clauseSkills(strings.TrimSpace(clause)) {
			if allowed[name] && !containsString(out, name) {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return out
}

func clauseSkills(text string) []string {
	var names []string
	for name, triggers := range skillTriggers {
		if containsAny(text, triggers...) {
			names = append(names, name)
		}
	}
	if containsAny(text, "标签", "流派", "艺人名", "专辑名", "元数据", "元信息") &&
		containsAny(text, "规范", "怎么填", "如何填写", "怎么标", "对照", "统一写法") {
		names = append(names, "music-metadata-normalize")
	}
	if containsAny(text, "曲库", "库里") && containsAny(text, "风格", "流派", "构成", "分布", "哪些艺人") &&
		!containsAny(text, "这首", "某首", "组歌单", "生成歌单") {
		if !containsString(names, "music-library-analysis") {
			names = append(names, "music-library-analysis")
		}
	}
	if containsAny(text, "标签", "元信息", "元数据") && containsAny(text, "改", "编辑", "补全", "补齐") &&
		!containsString(names, "music-tag-edit") {
		names = append(names, "music-tag-edit")
	}
	if (strings.HasPrefix(text, "像") || containsAny(text, "找像", "推荐像", "相像的歌", "这个歌手的歌")) &&
		!containsString(names, "music-discovery-by-artist") {
		names = append(names, "music-discovery-by-artist")
	}
	if strings.Contains(text, "收藏") && containsAny(text, "同步", "上一轮", "入库队列") &&
		!containsString(names, "music-favorite-status") {
		names = append(names, "music-favorite-status")
	}
	if strings.Contains(text, "歌单") && !containsString(names, "music-ai-playlist") && !containsString(names, "music-playlist-curation") {
		if containsAny(text, "生成", "新建", "建一张", "创建") {
			names = append(names, "music-ai-playlist")
		} else if containsAny(text, "补", "检查", "排序", "顺序", "整理", "更新") {
			names = append(names, "music-playlist-curation")
		}
	}
	drop := map[string]bool{}
	if containsString(names, "music-ai-playlist") {
		drop["music-discovery-by-artist"] = containsAny(text, "歌单", "组歌单", "生成歌单", "做个歌单")
		drop["music-recommendation"] = !containsAny(text, "推荐新歌", "推荐几首新歌", "推荐外部")
	}
	// "像这首歌" is also a natural seed for a similarity search. Prefer
	// discovery when the user asks for similar songs and has not mentioned a
	// playlist; explicit playlist requests still use music-ai-playlist.
	if containsString(names, "music-ai-playlist") &&
		containsAny(text, "相似", "类似", "同风格", "找像") &&
		!containsAny(text, "歌单", "组歌单", "生成歌单", "做个歌单") {
		drop["music-ai-playlist"] = true
	}
	if containsString(names, "music-favorite-status") {
		drop["music-download-failure"] = true
		drop["music-library-query"] = !containsAny(text, "曲库", "库里", "下载过", "有没有这")
	}
	if containsString(names, "music-taste-profile") && !containsAny(text, "类似", "相似", "同风格", "像") {
		drop["music-discovery-by-artist"] = true
	}
	if containsString(names, "music-library-analysis") && !containsAny(text, "有没有", "多少首", "下载过") {
		drop["music-library-query"] = true
	}
	if len(drop) == 0 {
		return names
	}
	kept := make([]string, 0, len(names))
	for _, name := range names {
		if drop[name] {
			continue
		}
		kept = append(kept, name)
	}
	return kept
}

func containsAny(text string, fragments ...string) bool {
	for _, fragment := range fragments {
		if strings.Contains(text, fragment) {
			return true
		}
	}
	return false
}

// SkillHint renders the routing result as a short instruction appended to the
// system prompt for this turn only.
func SkillHint(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "\n\n本轮相关技能：" + strings.Join(names, "、") + "。作答前先调用 load_skill 载入。"
}
