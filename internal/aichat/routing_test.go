package aichat

import "testing"

func TestNaturalPlaylistManagementRouting(t *testing.T) {
	mounted := []string{"music-ai-playlist", "music-playlist-curation", "music-recommendation"}
	assertSkills(t, RouteSkills("生成一张雨夜歌单", mounted), "music-ai-playlist")
	for _, text := range []string{"给夜间散步补几首", "按艺人排序", "检查一下夜间歌单", "调整这张歌单的播放顺序", "保存为歌单"} {
		assertSkills(t, RouteSkills(text, mounted), "music-playlist-curation")
	}
}

func TestRouteSkillsKeepsFavoriteWordOnLibraryQuery(t *testing.T) {
	mounted := []string{
		"music-library-query",
		"music-favorite-status",
		"music-rediscover",
		"music-playlist-lookup",
		"music-playlist-curation",
	}
	assertSkills(t, RouteSkills("我有没有这首", mounted), "music-library-query")
	assertSkills(t, RouteSkills("收藏", mounted), "music-library-query")
	assertSkills(t, RouteSkills("收藏同步上一轮", mounted), "music-favorite-status")
	assertSkills(t, RouteSkills("遗珠", mounted), "music-rediscover")
	assertSkills(t, RouteSkills("歌单说明", mounted), "music-playlist-lookup")
	assertSkills(t, RouteSkills("整理歌单", mounted), "music-playlist-curation")
}

func assertSkills(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("skills = %v, want %v", got, want)
	}
	have := map[string]bool{}
	for _, name := range got {
		have[name] = true
	}
	for _, name := range want {
		if !have[name] {
			t.Fatalf("skills = %v, want %v", got, want)
		}
	}
}

func TestRouteSkillsOpensPlaylistAndAccompaniment(t *testing.T) {
	mounted := []string{"music-ai-playlist", "music-accompaniment", "music-playlist-curation", "music-recommendation"}
	assertSkills(t, RouteSkills("生成一张AI歌单", mounted), "music-ai-playlist")
	assertSkills(t, RouteSkills("提取伴奏", mounted), "music-accompaniment")
	assertSkills(t, RouteSkills("检查这张普通歌单", mounted), "music-playlist-curation")
}

func TestThemeAfterPlaylistPromptUsesAIPlaylist(t *testing.T) {
	mounted := []string{"music-ai-playlist", "music-library-query", "music-accompaniment"}
	history := []Message{
		{Role: "user", Content: "你可以帮我生成歌单吗"},
		{Role: "assistant", Content: "可以。告诉我主题，或者给我一首「像这首歌」的歌名和歌手就行。生成的是曲库里已有歌的歌单。"},
	}
	assertSkills(t, RouteTurnSkills("酷酷的 拽拽的 chill 纯音乐", history, mounted), "music-ai-playlist")
	assertSkills(t, RouteSkills("酷酷的 拽拽的 chill 纯音乐", mounted))
	assertSkills(t, RouteTurnSkills("提取伴奏", history, mounted), "music-accompaniment")
	assertSkills(t, RouteTurnSkills("我有多少首", history, mounted), "music-library-query")
	history = append(history, Message{Role: "assistant", Content: "已按这个主题生成歌单预览。"})
	assertSkills(t, RouteTurnSkills("谢谢", history, mounted))
}

func TestPlaylistPhraseDoesNotAlsoSearchSimilarSongs(t *testing.T) {
	mounted := []string{"music-ai-playlist", "music-discovery-by-artist", "music-recommendation"}
	assertSkills(t, RouteSkills("像这首歌生成歌单", mounted), "music-ai-playlist")
	assertSkills(t, RouteSkills("像周杰伦", mounted), "music-discovery-by-artist")
}

func TestSkillMatrixKeepsTasteLibraryAndTagsApart(t *testing.T) {
	mounted := []string{
		"music-recommendation",
		"music-discovery-by-artist",
		"music-library-query",
		"music-library-analysis",
		"music-taste-profile",
		"music-metadata-normalize",
		"music-tag-edit",
	}
	assertSkills(t, RouteSkills("我喜欢的歌手", mounted), "music-taste-profile")
	assertSkills(t, RouteSkills("按我的口味推荐", mounted), "music-recommendation", "music-taste-profile")
	assertSkills(t, RouteSkills("推荐像周杰伦的", mounted), "music-discovery-by-artist", "music-recommendation")
	assertSkills(t, RouteSkills("曲库分析", mounted), "music-library-analysis")
	assertSkills(t, RouteSkills("库里都是什么风格", mounted), "music-library-analysis")
	assertSkills(t, RouteSkills("库里有多少首", mounted), "music-library-query")
	assertSkills(t, RouteSkills("改一下曲风标签", mounted), "music-tag-edit")
	assertSkills(t, RouteSkills("改标签时流派怎么填才规范", mounted), "music-metadata-normalize", "music-tag-edit")
}

func TestRouteTurnSkillsUsesCurrentIntentBeforeHistory(t *testing.T) {
	mounted := []string{
		"music-recommendation",
		"music-library-analysis",
		"music-taste-profile",
		"music-favorite-status",
		"music-tag-edit",
	}
	history := []Message{
		{Role: "user", Content: "按我的口味推荐点歌"},
		{Role: "assistant", Content: "已按最近常听的风格给你一批歌。"},
	}
	assertSkills(t, RouteTurnSkills("最近喜欢什么", history, mounted), "music-taste-profile")
	assertSkills(t, RouteTurnSkills("曲库主要是什么风格", history, mounted), "music-library-analysis")
	assertSkills(t, RouteTurnSkills("收藏同步为什么失败", history, mounted), "music-favorite-status")
	assertSkills(t, RouteTurnSkills("帮我补全这首的标签", history, mounted), "music-tag-edit")
}

func TestRouteTurnSkillsOnlyInheritsForShortRefinements(t *testing.T) {
	mounted := []string{
		"music-recommendation",
		"music-library-analysis",
		"music-taste-profile",
	}
	history := []Message{
		{Role: "user", Content: "按我的口味推荐点歌"},
		{Role: "assistant", Content: "给你选了几首。"},
	}
	assertSkills(t, RouteTurnSkills("再来一点", history, mounted), "music-recommendation", "music-taste-profile")
	assertSkills(t, RouteTurnSkills("换个风格呢", history, mounted), "music-recommendation", "music-taste-profile")
	assertSkills(t, RouteTurnSkills("曲库主要是什么风格", history, mounted), "music-library-analysis")
}

func TestChatScenarioSkillRoutingMatrix(t *testing.T) {
	mounted := []string{
		"music-recommendation", "music-discovery-by-artist", "music-library-query",
		"music-library-analysis", "music-ai-playlist", "music-accompaniment",
		"music-lyrics-search", "music-download-failure", "music-taste-profile",
	}
	cases := []struct {
		name string
		text string
		want []string
	}{
		{name: "chat", text: "今天心情不错", want: nil},
		{name: "recommendation", text: "推荐几首适合通勤听的歌", want: []string{"music-recommendation"}},
		{name: "library lookup", text: "曲库里有晴天吗", want: []string{"music-library-query"}},
		{name: "library analysis", text: "我的曲库主要是什么风格", want: []string{"music-library-analysis"}},
		{name: "playlist", text: "按雨夜氛围生成歌单", want: []string{"music-ai-playlist"}},
		{name: "accompaniment", text: "帮我提取晴天的伴奏", want: []string{"music-accompaniment"}},
		{name: "similar songs", text: "像这首歌找几首相似歌曲", want: []string{"music-discovery-by-artist"}},
		{name: "similar-song playlist", text: "像这首歌生成歌单", want: []string{"music-ai-playlist"}},
		{name: "lyrics", text: "这句歌词出自哪首歌", want: []string{"music-lyrics-search"}},
		{name: "download failure", text: "这首歌下载失败了", want: []string{"music-download-failure"}},
		{name: "taste", text: "我最近喜欢什么歌手", want: []string{"music-taste-profile"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertSkills(t, RouteSkills(tc.text, mounted), tc.want...)
		})
	}
}
