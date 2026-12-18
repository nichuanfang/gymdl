package config

type Config struct {
	ConfigFile string `yaml:"-"` // 配置文件路径（非 YAML 字段）

	// 服务运行与网络
	WebConfig        *WebConfig        `yaml:"web_config"`        // Web 服务配置
	Log              *LogConfig        `yaml:"log"`               // 日志配置
	ProxyConfig      *ProxyConfig      `yaml:"proxy"`             // 代理配置
	AdditionalConfig *AdditionalConfig `yaml:"additional_config"` // 下载、监听和定时任务

	// 外部服务接入
	Telegram         *TelegramConfig    `yaml:"telegram"`     // Telegram 配置
	QQMusicApiConfig *QQMusicApiConfig  `yaml:"qq_music_api"` // QQ 音乐 API 配置
	LrcAPI           *LrcAPIConfig      `yaml:"lrc_api"`      // LrcAPI 配置
	CookieCloud      *CookieCloudConfig `yaml:"cookie_cloud"` // CookieCloud 配置

	// 曲库与文件存储
	Tidy   *TidyConfig   `yaml:"tidy"`   // 资源整理配置
	WebDAV *WebDAVConfig `yaml:"webdav"` // WebDAV 配置

	// 歌单整理
	PlaylistOrganizer *PlaylistOrganizerConfig `yaml:"playlist_organizer"` // 歌单整理与 Navidrome / OliveTin 连接

	Favorites *FavoritesConfig `yaml:"favorites"` // 收藏自动入库与遗珠找回

	// AI 功能
	AI         *AIConfig         `yaml:"ai"`          // AI 助手配置
	AIPlaylist *AIPlaylistConfig `yaml:"ai_playlist"` // AI 智能歌单配置
	Lastfm     *LastfmConfig     `yaml:"lastfm"`      // Last.fm 增量收听同步

	// n8n 数据桥接：music_rag 只在首次导入时读取，线上表仍保留
	N8NConfig *N8NConfig `yaml:"n8n_config"` // n8n 配置
}

type WebConfig struct {
	Enable    bool          `yaml:"enable"`     // 是否启用该服务
	AppDomain string        `yaml:"app_domain"` // web服务domain
	Https     bool          `yaml:"https"`      // 是否开启了 https
	AppPort   int           `yaml:"app_port"`   // web服务监听端口
	GinMode   string        `yaml:"gin_mode"`   // Gin的运行模式: 可选项[debug release test]
	Auth      WebAuthConfig `yaml:"auth"`       // WebUI 管理登录配置
}

type WebAuthConfig struct {
	Enable   bool   `yaml:"enable"`   // 是否启用 WebUI 管理登录
	Username string `yaml:"username"` // WebUI 管理员用户名
	Password string `yaml:"password"` // WebUI 管理员密码（配置文件中为明文，建议限制文件权限）
}

type CookieCloudConfig struct {
	Mode            int    `yaml:"mode"`             // cookiecloud同步模式: 1定时刷新 2webhook 默认为1 当同步模式为2时必须启用Gin Web服务
	CookieCloudUrl  string `yaml:"cookiecloud_url"`  // cookiecloud 地址
	CookieCloudUUID string `yaml:"cookiecloud_uuid"` // cookiecloud uuid
	CookieCloudKEY  string `yaml:"cookiecloud_key"`  // cookiecloud 密码（tips：如果有多个同步端需要上传需要绑定同一个key）
	CookieFile      string `yaml:"cookie_file"`      // cookie文件名
	CookieFilePath  string `yaml:"cookie_file_path"` // cookie存储目录
	ExpireTime      int    `yaml:"expire_time"`      // cookie文件过期时间(分钟) 根据自己需求控制
}

type TidyConfig struct {
	Mode    int    `yaml:"mode"`     // 资源整理模式: 1整理到DistDir, 2整理到webdav目录WebDAVDir
	DistDir string `yaml:"dist_dir"` // 整理到的路径,仅在Mode为1时使用该目录
}

type WebDAVConfig struct {
	WebDAVUrl  string `yaml:"webdav_url"`  // webdav地址
	WebDAVUser string `yaml:"webdav_user"` // webdav用户名
	WebDAVPass string `yaml:"webdav_pass"` // webdav密码
	WebDAVDir  string `yaml:"webdav_dir"`  // wevdav路径
	WebDavHost string `yaml:"webdav_host"` // webdav主机名 需要容器名+frp访问才需要设置
	// Response header wait and maximum idle upload time in seconds.
	// Progressing uploads have no total duration limit. Zero uses the default.
	ResponseHeaderTimeoutSeconds int `yaml:"response_header_timeout_seconds"`
}

type LogConfig struct {
	Mode      int    `yaml:"mode"`        // 日志模式：1标准输出，2日志文件，3标准输出和日志文件
	Level     int    `yaml:"level"`       // 日志等级，1=debug 2=info 3=warn 4=error 5=fatal
	File      string `yaml:"file"`        // 日志文件路径
	MaxSizeMB int    `yaml:"max_size_mb"` // 单个日志文件上限（MB），达到后轮转；0 使用默认 500
}

type TelegramConfig struct {
	Enable        bool                 `yaml:"enable"`        // 是否启用该服务
	Mode          int                  `yaml:"mode"`          // 运行模式: 1长轮询, 2Webhook   开发环境推荐1,生产环境推荐2
	ChatID        string               `yaml:"chat_id"`       // chat_id 机器人ID
	BotToken      string               `yaml:"bot_token"`     // telegram机器人token
	AllowedUsers  []string             `yaml:"allowed_users"` // 白名单列表 填用户ID
	WebhookURL    string               `yaml:"webhook_url"`   // webhook地址 运行模式为2时必填
	WebhookPort   int                  `yaml:"webhook_port"`  // webhook模式监听的端口
	Accompaniment *AccompanimentConfig `yaml:"accompaniment"` // MVSep accompaniment extraction
}

// AccompanimentConfig enables free-tier MVSep requests from Telegram.
type AccompanimentConfig struct {
	Enable bool   `yaml:"enable"`
	APIKey string `yaml:"api_key"`
}

type LrcAPIConfig struct {
	Enable     bool   `yaml:"enable"`       // 是否启用lrcapi歌词服务
	LrcApiUrl  string `yaml:"lrc_api_url"`  // lrcapi服务url
	LrcApiKey  string `yaml:"api_key"`      // 认证key
	LrcApiHost string `yaml:"lrc_api_host"` // lrcapi服务主机名 需要容器名+frp访问才需要设置
}

type AIConfig struct {
	Enable                bool              `yaml:"enable"`                  // 是否开启AI
	BaseUrl               string            `yaml:"base_url"`                // baseurl
	Model                 string            `yaml:"model"`                   // 使用的模型
	ApiKey                string            `yaml:"api_key"`                 // apiKey
	SystemPrompt          string            `yaml:"system_prompt"`           // 默认系统提示词
	DefaultMode           bool              `yaml:"default_mode"`            // 私聊是否默认进入AI模式
	MaxToolRounds         int               `yaml:"max_tool_rounds"`         // 单轮对话最多工具调用轮数
	RequestTimeoutSeconds int               `yaml:"request_timeout_seconds"` // 单次AI请求超时(秒)
	HistoryWindowDays     int               `yaml:"history_window_days"`     // 收听历史画像窗口(天)
	MaxSuggestions        int               `yaml:"max_suggestions"`         // 单次最多展示的候选数
	SkillsDirs            []string          `yaml:"skills_dirs"`             // 本地技能目录
	MCPServers            []MCPServerConfig `yaml:"mcp_servers"`             // MCP服务列表
	HistoryDSN            string            `yaml:"history_dsn"`             // 收听历史Postgres只读DSN
	HistoryWriteDSN       string            `yaml:"history_write_dsn"`       // 收听历史Postgres写入DSN，报告和遗珠仍读 history_dsn
	HistoryTable          string            `yaml:"history_table"`           // 收听历史表名
	EnabledSkills         []string          `yaml:"enabled_skills"`          // 允许AI模式使用的技能白名单
}

// LastfmConfig 把新的收听记录写进原来的 Postgres 表。未启用时不注册同步任务。
type LastfmConfig struct {
	Enable   bool   `yaml:"enable"`   // 是否每天增量同步
	Username string `yaml:"username"` // Last.fm 用户名
	APIKey   string `yaml:"api_key"`  // Last.fm API Key
}

// AIPlaylistConfig configures the direct Pinecone-backed AI playlist flow.
type AIPlaylistConfig struct {
	PineconeHost      string  `yaml:"pinecone_host"`      // Pinecone index host, e.g. https://index-name.svc.region.pinecone.io
	PineconeAPIKey    string  `yaml:"pinecone_api_key"`   // Pinecone API key
	PineconeNamespace string  `yaml:"pinecone_namespace"` // Existing vector namespace
	EmbeddingBaseURL  string  `yaml:"embedding_base_url"` // Optional embedding API base URL; defaults to ai.base_url
	EmbeddingAPIKey   string  `yaml:"embedding_api_key"`  // Optional embedding API key; defaults to ai.api_key
	EmbeddingModel    string  `yaml:"embedding_model"`    // Must match the model used to populate the index
	QueryModel        string  `yaml:"query_model"`        // Optional intent extraction model; defaults to ai.model
	PlaylistModel     string  `yaml:"playlist_model"`     // Optional playlist planning model; defaults to ai.model
	PlaylistSize      int     `yaml:"playlist_size"`      // Maximum songs per generation or append; never a minimum
	CandidateCount    int     `yaml:"candidate_count"`    // Maximum Pinecone candidates to rank
	MinScore          float64 `yaml:"min_score"`          // Lowest Pinecone cosine similarity kept as a candidate
}

// MCPServerConfig 定义一个可选的MCP服务。AllowedTools为空时不会暴露任何工具。
type MCPServerConfig struct {
	Name           string   `yaml:"name"`            // 服务名，用于工具名前缀
	URL            string   `yaml:"url"`             // MCP HTTP端点
	Token          string   `yaml:"token"`           // Bearer Token，可选
	AllowedTools   []string `yaml:"allowed_tools"`   // 允许调用的工具名白名单
	TimeoutSeconds int      `yaml:"timeout_seconds"` // 单次调用超时(秒)
}

// PlaylistInfo 定义单个歌单及其描述
type PlaylistInfo struct {
	Name string `yaml:"name"` // 歌单名称
	Desc string `yaml:"desc"` // 歌单描述
}

type N8NConfig struct {
	Enable          bool   `yaml:"enable"`             // 是否启用n8n
	N8NBaseUrl      string `yaml:"n8n_base_url"`       // 自建n8n的地址
	APIKey          string `yaml:"api_key"`            // n8n Public API密钥，只用于把 music_rag 导入本地
	MusicRAGTableID string `yaml:"music_rag_table_id"` // 仍在线上的 n8n music_rag 数据表 ID

	// Deprecated: moved to PlaylistOrganizerConfig; retained to load old config files.
	PlaylistAssist bool           `yaml:"playlist_assist,omitempty"`
	TidyPlaylist   []PlaylistInfo `yaml:"tidy_playlist,omitempty"`
}

// PlaylistOrganizerConfig 配置歌单整理直接访问的服务。
type PlaylistOrganizerConfig struct {
	OliveTinURL       string         `yaml:"olivetin_url"`            // OliveTin服务地址（不含 /api/StartActionAndWait）
	OliveTinUsername  string         `yaml:"olivetin_username"`       // 可选的 OliveTin Basic Auth 用户名
	OliveTinPassword  string         `yaml:"olivetin_password"`       // 可选的 OliveTin Basic Auth 密码
	NavidromeURL      string         `yaml:"navidrome_url"`           // Navidrome服务地址
	NavidromeUsername string         `yaml:"navidrome_username"`      // Navidrome用户名
	NavidromePassword string         `yaml:"navidrome_password"`      // Navidrome密码
	WebAppURL         string         `yaml:"web_app_url"`             // Nginx 上 Telegram 歌单选择页面地址
	PlaylistAssist    bool           `yaml:"playlist_assist"`         // 是否使用AI预选歌单
	AutoAssign        bool           `yaml:"auto_assign"`             // 自动整理：AI 选中歌单后直接归档，匹配不到才停下来手动选择
	TidyPlaylist      []PlaylistInfo `yaml:"tidy_playlist,omitempty"` // 旧版内联列表。启动后忽略，歌单名称和描述只保存在 SQLite。
}

type QQMusicApiConfig struct {
	Enable       bool   `yaml:"enable"`        // 是否启用
	Endpoint     string `yaml:"endpoint"`      // qm-api服务地址  如果需要proxy_url代理 必须填公网地址 否则无法访问
	ProxyUrl     string `yaml:"proxy_url"`     // 代理地址
	VipLevel     string `yaml:"vip_level"`     // qq会员级别,可选vip或者svip,影响音质
	LoginType    int    `yaml:"login_type"`    // qm-api登录方式: 0QQ 1微信 2手机号
	RefreshKey   string `yaml:"refresh_key"`   // 用于刷新已失效的musickey musickey1小时会过期
	RefreshToken string `yaml:"refresh_token"` // 用于刷新已失效的musickey musickey1小时会过期
	AccessToken  string `yaml:"access_token"`  // 用于刷新已失效的musickey
	MusicId      string `yaml:"music_id"`      // 用于刷新已失效的musickey
	StrMusicId   string `yaml:"str_music_id"`  // 用于刷新已失效的musickey
	OpenID       string `yaml:"open_id"`       // 用于刷新已失效的musickey
	UnionID      string `yaml:"union_id"`      // 用于刷新已失效的musickey
	MusicKey     string `yaml:"music_key"`     // 用于刷新已失效的musickey
	ExpiredAt    int    `yaml:"expired_at"`    // 过期时间
}

type AdditionalConfig struct {
	EnableCron       bool     `yaml:"enable_cron"`    // 是否启用定时任务
	EnableDirMonitor bool     `yaml:"enable_monitor"` // 是否启用目录监听
	MonitorDirs      []string `yaml:"monitor_dirs"`   // 需要监听的目录  监听网易云/QQ下载目录=>调用um工具解锁=>整理=>telegram入库通知
	MusicMode        bool     `yaml:"music_mode"`     // 是否启用音乐模式 视频平台链接优先转为音频
}

type ProxyConfig struct {
	Enable bool   `yaml:"enable"` // 是否启用代理
	Scheme string `yaml:"scheme"` // 代理类型 http/socks5
	Host   string `yaml:"host"`   // 代理地址
	Port   int    `yaml:"port"`   // 代理端口
	User   string `yaml:"user"`   // 代理用户名
	Pass   string `yaml:"pass"`   // 代理密码
	Auth   bool   `yaml:"auth"`   // 是否需要认证
}

// FavoritesConfig controls background polling; binding still requires a preview.
type FavoritesConfig struct {
	Enable                 bool `yaml:"enable"`                   // 是否启用已绑定账号的新增收藏自动同步
	PollIntervalMinutes    int  `yaml:"poll_interval_minutes"`    // 收藏轮询间隔（分钟）
	SummaryIntervalMinutes int  `yaml:"summary_interval_minutes"` // 处理结果汇总间隔（分钟）
}
