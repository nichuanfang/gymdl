package config

import (
	"fmt"
	"os"
	"sync"

	"github.com/goccy/go-yaml"
)

var (
	configCache *Config
	cacheOnce   sync.Once
)

// LoadConfig 加载配置并填充默认值
func LoadConfig(file string) *Config {
	// 如果已经加载过，直接返回缓存
	cacheOnce.Do(func() {
		bytes, err := os.ReadFile(file)
		if err != nil {
			fmt.Println("⚙️ 配置文件未找到或读取失败:", err)
			c := createDefaultConfig()
			go saveDefaultConfig(file, c)
			configCache = c
			return
		}

		if len(bytes) == 0 {
			fmt.Println("⚠️ 配置文件为空，生成默认配置")
			c := createDefaultConfig()
			go saveDefaultConfig(file, c)
			configCache = c
			return
		}

		c := &Config{}
		if err := yaml.Unmarshal(bytes, c); err != nil {
			fmt.Println("⚠️ 配置文件解析失败:", err)
			go backupOldConfig(file, bytes)
			c = createDefaultConfig()
			go saveDefaultConfig(file, c)
			configCache = c
			return
		}

		preferExplicitPlaylistConfig(bytes, c)
		c.setDefaults()
		dropRetiredPlaylistList(c)
		configCache = c
	})

	return configCache
}

func preferExplicitPlaylistConfig(data []byte, c *Config) {
	if c == nil || c.N8NConfig == nil {
		return
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil || doc == nil {
		return
	}
	playlist, _ := doc["playlist_organizer"].(map[string]any)
	if _, exists := playlist["playlist_assist"]; exists {
		c.N8NConfig.PlaylistAssist = false
	}
	if _, exists := playlist["tidy_playlist"]; exists {
		c.N8NConfig.TidyPlaylist = nil
	}
}

// 创建默认配置
func createDefaultConfig() *Config {
	c := &Config{}
	c.setDefaults()
	dropRetiredPlaylistList(c)
	return c
}

// dropRetiredPlaylistList 丢掉旧版内联歌单。名称和描述只保存在 SQLite。
func dropRetiredPlaylistList(c *Config) {
	if c != nil && c.PlaylistOrganizer != nil {
		c.PlaylistOrganizer.TidyPlaylist = nil
	}
}

// 保存默认配置
func saveDefaultConfig(file string, c *Config) {
	data, err := yaml.Marshal(c)
	if err != nil {
		fmt.Println("❌ 序列化默认配置失败:", err)
		return
	}
	dir := getDir(file)
	if dir != "" {
		_ = os.MkdirAll(dir, 0755)
	}
	if err := os.WriteFile(file, data, 0644); err != nil {
		fmt.Println("❌ 写入默认配置失败:", err)
	} else {
		fmt.Println("✅ 默认配置文件已创建:", file)
	}
}

// 备份旧配置（异步调用）
func backupOldConfig(file string, data []byte) {
	backupFile := file + ".bak"
	if err := os.WriteFile(backupFile, data, 0644); err != nil {
		fmt.Println("⚠️ 备份旧配置失败:", err)
	} else {
		fmt.Println("🗂️ 已备份旧配置为:", backupFile)
	}
}

// 获取目录路径
func getDir(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			return path[:i]
		}
	}
	return ""
}

// 填充默认值
func (c *Config) setDefaults() {
	if c.WebConfig == nil {
		c.WebConfig = &WebConfig{
			Enable:    false,
			AppDomain: "localhost",
			Https:     false,
			AppPort:   8080,
			GinMode:   "debug",
			Auth:      WebAuthConfig{},
		}
	}
	if c.CookieCloud == nil {
		c.CookieCloud = &CookieCloudConfig{
			Mode:            1,
			CookieCloudUrl:  "",
			CookieCloudUUID: "",
			CookieCloudKEY:  "",
			CookieFile:      "cookies.txt",
			CookieFilePath:  "data/temp",
			ExpireTime:      180,
		}
	}
	if c.Tidy == nil {
		c.Tidy = &TidyConfig{
			Mode:    1,
			DistDir: "data/dist",
		}
	}
	if c.WebDAV == nil {
		c.WebDAV = &WebDAVConfig{
			WebDAVUrl:  "",
			WebDAVUser: "",
			WebDAVPass: "",
			WebDAVDir:  "",
			WebDavHost: "",
		}
	}
	if c.WebDAV.ResponseHeaderTimeoutSeconds <= 0 {
		c.WebDAV.ResponseHeaderTimeoutSeconds = 180
	}
	if c.Log == nil {
		c.Log = &LogConfig{
			Mode:      1,
			Level:     2,
			File:      "data/logs/run.log",
			MaxSizeMB: 500,
		}
	} else if c.Log.MaxSizeMB <= 0 {
		c.Log.MaxSizeMB = 500
	}
	if c.Telegram == nil {
		c.Telegram = &TelegramConfig{
			Enable: false,
			Mode:   1,
		}
	}
	if c.Telegram.Accompaniment == nil {
		c.Telegram.Accompaniment = &AccompanimentConfig{}
	}
	if c.QQMusicApiConfig == nil {
		c.QQMusicApiConfig = &QQMusicApiConfig{
			Enable: false,
		}
	}
	if c.Favorites == nil {
		c.Favorites = &FavoritesConfig{}
	}
	if c.Favorites.PollIntervalMinutes <= 0 {
		c.Favorites.PollIntervalMinutes = 10
	}
	if c.Favorites.SummaryIntervalMinutes <= 0 {
		c.Favorites.SummaryIntervalMinutes = 30
	}
	if c.AI == nil {
		c.AI = &AIConfig{
			Enable:                false,
			BaseUrl:               "https://api.openai.com/v1",
			Model:                 "gpt-3.5-turbo",
			DefaultMode:           false,
			MaxToolRounds:         4,
			RequestTimeoutSeconds: 90,
			HistoryWindowDays:     30,
			MaxSuggestions:        10,
			SkillsDirs:            []string{"skills"},
			EnabledSkills:         defaultMusicSkills(),
			MCPServers:            make([]MCPServerConfig, 0),
			HistoryTable:          "music_scrobble_records",
		}
	} else {
		if len(c.AI.SkillsDirs) == 0 {
			c.AI.SkillsDirs = []string{"skills"}
		}
		if len(c.AI.EnabledSkills) == 0 {
			c.AI.EnabledSkills = defaultMusicSkills()
		}
		if c.AI.MaxToolRounds <= 0 {
			c.AI.MaxToolRounds = 4
		}
		if c.AI.RequestTimeoutSeconds <= 0 {
			c.AI.RequestTimeoutSeconds = 90
		}
		if c.AI.HistoryWindowDays <= 0 {
			c.AI.HistoryWindowDays = 30
		}
		if c.AI.MaxSuggestions <= 0 {
			c.AI.MaxSuggestions = 10
		}
		if c.AI.HistoryTable == "" {
			c.AI.HistoryTable = "music_scrobble_records"
		}
		for i := range c.AI.MCPServers {
			if c.AI.MCPServers[i].TimeoutSeconds <= 0 {
				c.AI.MCPServers[i].TimeoutSeconds = 20
			}
		}
	}
	if c.LrcAPI == nil {
		c.LrcAPI = &LrcAPIConfig{
			Enable:     false,
			LrcApiUrl:  "",
			LrcApiKey:  "",
			LrcApiHost: "",
		}
	}
	if c.AIPlaylist == nil {
		c.AIPlaylist = &AIPlaylistConfig{
			PineconeHost:      "",
			PineconeAPIKey:    "",
			PineconeNamespace: "data-music",
			EmbeddingBaseURL:  "",
			EmbeddingAPIKey:   "",
			EmbeddingModel:    "text-embedding-3-small",
			QueryModel:        "",
			PlaylistModel:     "",
			PlaylistSize:      80,
			CandidateCount:    150,
			MinScore:          0.35,
		}
	} else {
		if c.AIPlaylist.PineconeNamespace == "" {
			c.AIPlaylist.PineconeNamespace = "data-music"
		}
		if c.AIPlaylist.EmbeddingModel == "" {
			c.AIPlaylist.EmbeddingModel = "text-embedding-3-small"
		}
		if c.AIPlaylist.PlaylistSize <= 0 {
			c.AIPlaylist.PlaylistSize = 80
		}
		if c.AIPlaylist.CandidateCount <= 0 {
			c.AIPlaylist.CandidateCount = 150
		}
		if c.AIPlaylist.MinScore <= 0 {
			c.AIPlaylist.MinScore = 0.35
		}
	}
	if c.Lastfm == nil {
		c.Lastfm = &LastfmConfig{}
	}
	if c.N8NConfig == nil {
		c.N8NConfig = &N8NConfig{
			Enable:          false,
			N8NBaseUrl:      "",
			APIKey:          "",
			MusicRAGTableID: "",
			PlaylistAssist:  false,
			TidyPlaylist:    make([]PlaylistInfo, 0),
		}
	}
	if c.PlaylistOrganizer == nil {
		c.PlaylistOrganizer = &PlaylistOrganizerConfig{
			OliveTinURL:       "",
			OliveTinUsername:  "",
			OliveTinPassword:  "",
			NavidromeURL:      "",
			NavidromeUsername: "",
			NavidromePassword: "",
			WebAppURL:         "",
			PlaylistAssist:    false,
			AutoAssign:        false,
			TidyPlaylist:      make([]PlaylistInfo, 0),
		}
	} else if c.PlaylistOrganizer.TidyPlaylist == nil {
		c.PlaylistOrganizer.TidyPlaylist = make([]PlaylistInfo, 0)
	}
	if c.N8NConfig != nil {
		if !c.PlaylistOrganizer.PlaylistAssist && c.N8NConfig.PlaylistAssist {
			c.PlaylistOrganizer.PlaylistAssist = true
		}
		if len(c.PlaylistOrganizer.TidyPlaylist) == 0 && len(c.N8NConfig.TidyPlaylist) > 0 {
			c.PlaylistOrganizer.TidyPlaylist = append([]PlaylistInfo(nil), c.N8NConfig.TidyPlaylist...)
		}
		c.N8NConfig.PlaylistAssist = false
		c.N8NConfig.TidyPlaylist = nil
	}
	// Automatic archiving needs a classifier; without AI assistance it would
	// either do nothing or archive without a reason. Legacy configs may turn
	// playlist_assist on above, so this runs after that migration.
	if c.PlaylistOrganizer != nil && !c.PlaylistOrganizer.PlaylistAssist {
		c.PlaylistOrganizer.AutoAssign = false
	}
	if c.AdditionalConfig == nil {
		c.AdditionalConfig = &AdditionalConfig{
			EnableCron:       false,
			EnableDirMonitor: false,
			MonitorDirs:      make([]string, 0),
			MusicMode:        false,
		}
	}
	if c.ProxyConfig == nil {
		c.ProxyConfig = &ProxyConfig{
			Enable: false,
		}
	}
}

// defaultMusicSkills is the Telegram-facing allow-list. Deployment and
// host-control skills are deliberately excluded.
func defaultMusicSkills() []string {
	return []string{
		"music-recommendation",
		"music-library-query",
		"music-library-analysis",
		"music-taste-profile",
		"music-download-failure",
		"music-playlist-curation",
		"music-discovery-by-artist",
		"music-lyrics-search",
		"music-metadata-normalize",
		"music-tag-edit",
		"music-download-plan",
		"music-favorite-status",
		"music-rediscover",
		"music-playlist-lookup",
		"music-ai-playlist",
		"music-accompaniment",
	}
}

// SetDefaultsForTest fills defaults without touching the loader cache. It is
// used by tests that assert config defaults stay in sync with shipped skills.
func (c *Config) SetDefaultsForTest() {
	c.setDefaults()
}
