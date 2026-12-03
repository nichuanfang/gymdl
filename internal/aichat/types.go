package aichat

import (
	"context"
	"sync"
	"time"
)

// Message is the persisted conversation shape shared with SQLite.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Candidate is a grounded suggestion: Platform/URL are always produced by a
// real provider search, never by the model.
type Candidate struct {
	Token     string    `json:"token"`
	Title     string    `json:"title"`
	Artist    string    `json:"artist"`
	Album     string    `json:"album,omitempty"`
	Platform  string    `json:"platform"`
	SongID    string    `json:"song_id,omitempty"`
	CoverURL  string    `json:"cover_url,omitempty"`
	Duration  int       `json:"duration,omitempty"`
	Note      string    `json:"note,omitempty"`
	URL       string    `json:"url"`
	Name      string    `json:"name"`
	Reason    string    `json:"reason,omitempty"`
	Grounded  bool      `json:"grounded"`
	Owned     bool      `json:"owned"`
	IsVIP     bool      `json:"is_vip,omitempty"`
	ExpiresAt time.Time `json:"-"`
	// BatchID groups the candidates produced by one answer so the bot can offer
	// "下载前 3 首" against that turn only.
	BatchID string `json:"-"`
}

// SearchResult mirrors the WebUI search item without importing the controller.
type SearchResult struct {
	Platform    string
	SongID      string
	SongMID     string
	Name        string
	Artists     string
	Album       string
	CoverURL    string
	DurationSec int
	URL         string
	IsVIP       bool
}

// OwnedFunc reports whether a track is present in the library snapshot.
type OwnedFunc func(ctx context.Context, title, artist, url string) (bool, error)

// Profile is the aggregated listening preference injected into the prompt.
// The long window is a separate count from the same scrobble table. It is not
// a genre profile: the table has artists, tracks and albums only.
type Profile struct {
	WindowDays     int
	Scrobbles      int
	Artists        []string
	Tracks         []string
	Albums         []string
	LongWindowDays int
	LongScrobbles  int
	LongArtists    []string
	LongTracks     []string
	LongAlbums     []string
}

// Tool is an executable capability exposed to the model.
type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
	Run         func(ctx context.Context, args map[string]any) (string, error)
}

// SkillLister is the small surface the engine needs to describe local
// capabilities in the system prompt.
type SkillLister interface {
	List() []Skill
}

type collectorKey struct{}

type progressKey struct{}

type turnScopeKey struct{}

// TurnScope identifies the Telegram user whose chat is running the tool.
type TurnScope struct {
	UserID int64
	ChatID int64
}

// WithTurnScope attaches the current chat so read-only tools do not query every user.
func WithTurnScope(ctx context.Context, userID, chatID int64) context.Context {
	if userID == 0 {
		return ctx
	}
	return context.WithValue(ctx, turnScopeKey{}, TurnScope{UserID: userID, ChatID: chatID})
}

// TurnScopeFrom returns the chat attached by WithTurnScope.
func TurnScopeFrom(ctx context.Context) (TurnScope, bool) {
	scope, ok := ctx.Value(turnScopeKey{}).(TurnScope)
	return scope, ok && scope.UserID != 0
}

// ProgressFunc receives short, user-safe stage descriptions while a turn runs.
// It must be fast and non-blocking; the bot usually edits the placeholder
// message.
type ProgressFunc func(stage string)

// WithProgress attaches a progress reporter to the turn context.
func WithProgress(ctx context.Context, fn ProgressFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, progressKey{}, fn)
}

// ReportProgress is a no-op when no reporter is attached.
func ReportProgress(ctx context.Context, stage string) {
	if fn, ok := ctx.Value(progressKey{}).(ProgressFunc); ok && fn != nil {
		fn(stage)
	}
}

// Collector gathers grounded search hits for the current turn so the bot can
// render buttons for exactly the tracks the model actually looked up.
type Collector struct {
	mu       sync.Mutex
	results  []SearchResult
	reasons  map[string]string
	skills   []string
	followUp []FollowUp
}

// FollowUp is a confirmation the model must not perform itself. The bot renders
// it as a button after the answer.
type FollowUp struct {
	Kind  string
	Label string
	Token string
	Query string
}

func NewCollector() *Collector {
	return &Collector{reasons: make(map[string]string)}
}

func WithCollector(ctx context.Context, c *Collector) context.Context {
	return context.WithValue(ctx, collectorKey{}, c)
}

func CollectorFrom(ctx context.Context) *Collector {
	c, _ := ctx.Value(collectorKey{}).(*Collector)
	return c
}

func (c *Collector) Add(items []SearchResult) {
	for _, item := range items {
		c.AddResult(item)
	}
}

// AddResult returns the stable, one-based number used by search_music.
func (c *Collector) AddResult(item SearchResult) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := searchResultKey(item)
	for index, existing := range c.results {
		if searchResultKey(existing) == key {
			return index + 1
		}
	}
	c.results = append(c.results, item)
	return len(c.results)
}

func searchResultKey(item SearchResult) string {
	id := candidatePlatformID(item)
	if id == "" {
		id = item.URL
	}
	return item.Platform + ":" + id
}

func (c *Collector) Results() []SearchResult {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]SearchResult(nil), c.results...)
}

// AddSkill records a loaded skill so the caller can verify the model actually
// pulled the instruction it claims to follow.
func (c *Collector) AddSkill(name string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, existing := range c.skills {
		if existing == name {
			return
		}
	}
	c.skills = append(c.skills, name)
}

func (c *Collector) Skills() []string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.skills...)
}

func (c *Collector) AddFollowUp(item FollowUp) {
	if c == nil || item.Kind == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.followUp = append(c.followUp, item)
}

func (c *Collector) FollowUps() []FollowUp {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]FollowUp(nil), c.followUp...)
}
