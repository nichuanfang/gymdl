package discovery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nichuanfang/gymdl/internal/audiodupe"
	"github.com/nichuanfang/gymdl/internal/netease"
	"github.com/nichuanfang/gymdl/internal/qqmusic"
	"github.com/nichuanfang/gymdl/utils"
)

type DownloadResult struct {
	Pending bool
	Detail  string
	Track   *Track
	File    *IngestedFile
}
type Service struct {
	Store    *Store
	Provider Provider
	Library  Library
	History  func(context.Context) ([]Track, error)
	Download func(context.Context, Track) (DownloadResult, error)
	Pending  func(context.Context, Track) (bool, error)
	Taste    *TasteSources
	// Notify delivers plain HTML. NotifySong delivers one fresh favorite and
	// can attach the same link preview used by rediscover cards.
	// Sync failures are logged and are not sent through either callback.
	Notify               func(int64, string) error
	NotifySong           func(chat int64, text string, track Track, jobID string) error
	NotifyFavoriteBatch  func([]FreshFavorite) error
	NotifyIngested       func(Job) error
	OnError              func(error)
	Authorized           func(int64, int64) bool
	Enabled              bool
	PollInterval         time.Duration
	SummaryInterval      time.Duration
	syncMu               sync.Mutex
	favoriteRetries      map[favoriteSourceKey]favoriteRetry
	workMu               sync.Mutex
	cacheMu              sync.Mutex
	historyTracks        []Track
	historyAt            time.Time
	historyReady         bool
	tasteTagMu           sync.Mutex
	tasteTagCache        *tasteLibraryTagCache
	resolveCache         map[string]resolveCacheEntry
	neteaseRefreshCursor map[string]int
	youtubeEnrichMu      sync.Mutex
	rediscoverPool       rediscoverBuffer
	tasteBuffer          tasteBuffer
	tasteRefillUser      int
	// SlowNetease serves NetEase recommendations from a local pool. A background
	// pass searches one artist at a time so a button click cannot burst the API.
	SlowNetease bool
}

const (
	historyCacheTTL = 15 * time.Minute
	resolveHitTTL   = 12 * time.Hour
	resolveMissTTL  = 30 * time.Minute
)

// favoriteSyncRoundTimeout bounds one automatic round so a slow source cannot
// hold the polling loop indefinitely. Tests shorten it through the variable.
var favoriteSyncRoundTimeout = 10 * time.Minute

type resolveCacheEntry struct {
	track Track
	err   error
	at    time.Time
}

// FreshFavorite is one song the latest sync queued for the first time.
type FreshFavorite struct {
	User     int64
	Chat     int64
	Platform string
	Track    Track
	// JobID identifies the import created or reactivated in the sync transaction.
	JobID string
}

// FavoriteSyncResult is the outcome for one bound source in a user-requested
// sync. A successful source may still fail on another source in the same round.
type FavoriteSyncResult struct {
	Platform string
	Status   string // synced, paused, failed
	Added    int
	Error    string
}

type favoriteSourceKey struct {
	user     int64
	platform string
}

type favoriteRetry struct {
	account  string
	failures int
	next     time.Time
}

func (s *Service) Sync(ctx context.Context, user int64) ([]FreshFavorite, error) {
	fresh, _, err := s.syncWithResults(ctx, user, "")
	return fresh, err
}

// SyncWithResults is the user-facing sync path. It returns one result per
// bound platform so a partial success is never described as a total failure.
func (s *Service) SyncWithResults(ctx context.Context, user int64) ([]FreshFavorite, []FavoriteSyncResult, error) {
	return s.syncWithResults(ctx, user, "")
}

func (s *Service) SyncPlatformWithResults(ctx context.Context, user int64, platform string) ([]FreshFavorite, []FavoriteSyncResult, error) {
	switch platform {
	case "netease", "qq", "youtube":
		return s.syncWithResults(ctx, user, platform)
	default:
		return nil, nil, errors.New("收藏平台无效")
	}
}

func (s *Service) syncWithResults(ctx context.Context, user int64, platform string) (fresh []FreshFavorite, results []FavoriteSyncResult, err error) {
	started := time.Now()
	defer func() {
		if ctx.Err() != nil {
			return
		}
		logFavoriteSync(user, time.Since(started), fresh, err)
	}()
	if !s.Enabled {
		err = fmt.Errorf("自动收藏同步未启用，请先配置 favorites.enable: true；可先预览并绑定账号")
		return nil, nil, err
	}
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	bindings, err := s.Store.Bindings(ctx, user)
	if err != nil {
		return nil, nil, err
	}
	var failures []string
	for _, b := range bindings {
		if platform != "" && b.Platform != platform {
			continue
		}
		if s.Authorized != nil && !s.Authorized(b.User, b.Chat) {
			continue
		}
		// Only an explicit user pause stops a source. A failed read updates the
		// error message but never turns an automatic retry into a pause.
		if b.PausedByUser {
			results = append(results, FavoriteSyncResult{Platform: b.Platform, Status: "paused"})
			continue
		}
		retryKey := favoriteSourceKey{user: b.User, platform: b.Platform}
		retry := s.favoriteRetries[retryKey]
		if retry.account != b.Account {
			retry = favoriteRetry{account: b.Account}
		}
		if user == 0 && time.Now().Before(retry.next) {
			continue
		}
		if b.Paused {
			if perr := s.Store.Pause(ctx, b.User, b.Platform, false); perr != nil {
				message := b.Platform + "：" + perr.Error()
				failures = append(failures, message)
				results = append(results, FavoriteSyncResult{Platform: b.Platform, Status: "failed", Error: perr.Error()})
				continue
			}
			b.Paused = false
			utils.InfoWithFormat("[Discovery] %s 已取消旧版的自动暂停，继续同步", freshPlatformLabel(b.Platform))
		}
		snap, e := s.readSnapshot(ctx, b)
		var added []Track
		if e == nil {
			_, added, e = s.Store.Apply(ctx, b.User, b.Chat, snap, false)
		}
		if e != nil {
			if ctx.Err() == nil {
				s.noteFavoriteFailure(retryKey, retry)
			}
			message := b.Platform + "：" + e.Error()
			if _, serr := s.Store.SourceError(ctx, b, message); serr != nil {
				utils.WarnWithFormat("[Discovery] 记录收藏同步失败原因失败: %v", serr)
			}
			failures = append(failures, message)
			results = append(results, FavoriteSyncResult{Platform: b.Platform, Status: "failed", Error: e.Error()})
			continue
		}
		delete(s.favoriteRetries, retryKey)
		results = append(results, FavoriteSyncResult{Platform: b.Platform, Status: "synced", Added: len(added)})
		for _, track := range added {
			id := track.IngestID
			track.IngestID = ""
			fresh = append(fresh, FreshFavorite{User: b.User, Chat: b.Chat, Platform: b.Platform, Track: track, JobID: id})
		}
	}
	if platform != "" && len(results) == 0 {
		return nil, nil, errors.New("请先绑定该平台的收藏账号")
	}
	if len(failures) > 0 {
		err = errors.New(strings.Join(failures, "\n"))
		return fresh, results, err
	}
	return fresh, results, nil
}

func (s *Service) noteFavoriteFailure(key favoriteSourceKey, retry favoriteRetry) {
	retry.failures = min(retry.failures+1, 6)
	if retry.failures >= 2 {
		interval := s.PollInterval
		if interval <= 0 {
			interval = 10 * time.Minute
		}
		interval = min(interval, time.Hour)
		retry.next = time.Now().Add(min(interval*time.Duration(1<<(retry.failures-1)), 2*time.Hour))
	}
	if s.favoriteRetries == nil {
		s.favoriteRetries = make(map[favoriteSourceKey]favoriteRetry)
	}
	s.favoriteRetries[key] = retry
}

func (s *Service) readSnapshot(ctx context.Context, b Binding) (Snapshot, error) {
	snap, err := s.fetchSnapshot(ctx, b)
	if err == nil && snap.Platform != b.Platform {
		err = fmt.Errorf("收藏来源标识不一致，未更新基线")
	}
	return snap, err
}

func logFavoriteSync(user int64, elapsed time.Duration, fresh []FreshFavorite, err error) {
	elapsed = elapsed.Round(time.Millisecond)
	who := "全部绑定"
	if user != 0 {
		who = fmt.Sprintf("user=%d", user)
	}
	if err != nil {
		utils.WarnWithFormat("[Discovery] 收藏同步未完成 %s 耗时 %s 新歌 %d: %s", who, elapsed, len(fresh), clipDiscoveryLog(err.Error()))
		return
	}
	if len(fresh) == 0 && user == 0 {
		utils.DebugWithFormat("[Discovery] 收藏同步完成 %s 耗时 %s，没有新歌", who, elapsed)
		return
	}
	utils.InfoWithFormat("[Discovery] 收藏同步完成 %s 耗时 %s 新歌 %d", who, elapsed, len(fresh))
}

// fetchSnapshot keeps a routine NetEase sync to the liked-song id list.
// Song details already stored for that account are reused, so a quiet poll
// does not re-download the whole library.
func (s *Service) fetchSnapshot(ctx context.Context, b Binding) (Snapshot, error) {
	if b.Platform != "netease" {
		return s.Provider.Fetch(ctx, b.Platform)
	}
	provider, ok := s.Provider.(*Providers)
	if !ok {
		return s.Provider.Fetch(ctx, b.Platform)
	}
	account, ids, err := provider.NeteaseLikedIDs(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if account != b.Account {
		return Snapshot{Platform: "netease", Account: account, Complete: true}, nil
	}
	known, err := s.Store.ActiveFavoriteTracks(ctx, b.User, "netease", account)
	if err != nil {
		return Snapshot{}, err
	}
	missing := make([]string, 0)
	missingSet := map[string]bool{}
	for _, id := range ids {
		old, ok := known[id]
		if !ok || old.Platform != "netease" || old.ID != id || !old.Verified || strings.TrimSpace(old.Title) == "" {
			missing = append(missing, id)
			missingSet[id] = true
		}
	}
	fresh, err := provider.NeteaseTracks(ctx, missing)
	if err != nil {
		return Snapshot{}, err
	}
	byID := make(map[string]Track, len(fresh))
	for _, track := range fresh {
		byID[track.ID] = track
	}
	refreshIDs := make([]string, 0)
	for _, id := range ids {
		if !missingSet[id] {
			refreshIDs = append(refreshIDs, id)
		}
	}
	sort.Strings(refreshIDs)
	if batch := s.neteaseRefreshIDs(account, refreshIDs); len(batch) > 0 {
		refreshed, refreshErr := provider.NeteaseTracks(ctx, batch)
		if refreshErr != nil {
			utils.WarnWithFormat("[Discovery] 网易云收藏资料刷新失败，本轮保留已存歌曲: %s", clipDiscoveryLog(refreshErr.Error()))
		} else {
			for _, track := range refreshed {
				if track.Verified && strings.TrimSpace(track.Title) != "" {
					byID[track.ID] = track
				}
			}
		}
	}
	tracks := make([]Track, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return Snapshot{}, fmt.Errorf("网易云收藏 ID 数量不完整，未建立基线")
		}
		seen[id] = true
		if track, ok := byID[id]; ok {
			tracks = append(tracks, track)
			continue
		}
		tracks = append(tracks, known[id])
	}
	snap := Snapshot{Platform: "netease", Account: account, Tracks: tracks, Complete: true}
	return snap, validSnapshot(snap)
}

const neteaseMetadataRefreshBatch = 20

// neteaseRefreshIDs returns the next slice of already stored songs. A failed
// refresh keeps the stored JSON; this cursor only moves when a batch is chosen.
func (s *Service) neteaseRefreshIDs(account string, ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.neteaseRefreshCursor == nil {
		s.neteaseRefreshCursor = map[string]int{}
	}
	start := s.neteaseRefreshCursor[account]
	if start < 0 || start >= len(ids) {
		start = 0
	}
	n := neteaseMetadataRefreshBatch
	if n > len(ids) {
		n = len(ids)
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, ids[(start+i)%len(ids)])
	}
	s.neteaseRefreshCursor[account] = (start + n) % len(ids)
	return out
}

func (s *Service) Recommend(ctx context.Context, user int64) ([]Track, error) {
	batch, err := s.recommend(ctx, user, "", 10)
	return batch.Tracks, err
}

// RediscoverBatch is one platform search. SkippedOwned counts distinct works
// already in the library, including different artist credits of the same title.
// Unconfirmed counts distinct works whose platform search had no single version.
type RediscoverBatch struct {
	Tracks            []Track
	SkippedOwned      int
	Unconfirmed       int
	SkippedShown      int
	SkippedPending    int
	SkippedDismissed  int
	SkippedQueued     int
	SkippedArtistCap  int
	SkippedDuplicate  int
	SkippedOther      int
	Unavailable       int
	LibraryStale      bool
	LibrarySnapshotAt time.Time
}

// LibrarySnapshotUnix returns zero when the request did not use a library
// snapshot, avoiding time.Time{}.Unix() at UI and persistence boundaries.
func (batch RediscoverBatch) LibrarySnapshotUnix() int64 {
	if batch.LibrarySnapshotAt.IsZero() {
		return 0
	}
	return batch.LibrarySnapshotAt.Unix()
}

// RecommendLimited searches one download platform and stops after limit songs.
// Discovery currently requests one song per batch. History, library identity,
// and search results are cached.
func (s *Service) RecommendLimited(ctx context.Context, user int64, platform string, limit int) ([]Track, error) {
	batch, err := s.Rediscover(ctx, user, platform, limit)
	if err != nil {
		return nil, err
	}
	return batch.Tracks, nil
}

func (s *Service) Rediscover(ctx context.Context, user int64, platform string, limit int) (RediscoverBatch, error) {
	if err := validateRediscoverRequest(platform, limit); err != nil {
		return RediscoverBatch{}, err
	}
	return s.recommendRediscover(ctx, user, platform, limit)
}

func (s *Service) recommendRediscover(ctx context.Context, user int64, platform string, limit int) (RediscoverBatch, error) {
	exclusions, shownAt, err := s.Store.exclusionsWithShown(ctx, user, false, false)
	if err != nil {
		return RediscoverBatch{}, err
	}
	return s.searchRediscover(ctx, user, platform, limit, newRecommendPickWithShown(exclusions, shownAt))
}

func validateRediscoverRequest(platform string, limit int) error {
	switch platform {
	case "netease", "qq", "youtube":
	default:
		return fmt.Errorf("请选择网易云、QQ 音乐或 YouTube")
	}
	if limit != 1 {
		return fmt.Errorf("请重新发起找回")
	}
	return nil
}

const youtubeFavoriteEnrichLimit = 10

// scheduleYouTubeFavoriteEnrich keeps the click path on stored titles.
// One wave runs at a time, and a failed lookup still consumes one of the ten slots.
func (s *Service) scheduleYouTubeFavoriteEnrich(user int64, platform string, favorites []Track) {
	if s == nil || s.Provider == nil || s.Store == nil || user == 0 {
		return
	}
	if platform != "" && platform != "youtube" {
		return
	}
	pending := make([]Track, 0, youtubeFavoriteEnrichLimit)
	for _, track := range favorites {
		if track.Platform != "youtube" || track.Verified || track.NonMusic {
			continue
		}
		pending = append(pending, track)
		if len(pending) == youtubeFavoriteEnrichLimit {
			break
		}
	}
	if len(pending) == 0 || !s.youtubeEnrichMu.TryLock() {
		return
	}
	go func() {
		defer s.youtubeEnrichMu.Unlock()
		defer func() {
			if recovered := recover(); recovered != nil {
				utils.WarnWithFormat("[Discovery] YouTube 收藏补资料失败: %v", recovered)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		for _, track := range pending {
			if ctx.Err() != nil {
				return
			}
			updated, skip, err := s.Provider.Enrich(ctx, track)
			if err != nil {
				continue
			}
			updated.NonMusic = skip
			if err = s.Store.RememberFavorite(ctx, user, updated); err != nil {
				utils.WarnWithFormat("[Discovery] 保存 YouTube 收藏资料失败: %v", err)
				return
			}
		}
	}()
}

func (s *Service) recommend(ctx context.Context, user int64, platform string, limit int) (RediscoverBatch, error) {
	exclusions, err := s.Store.Exclusions(ctx, user)
	if err != nil {
		return RediscoverBatch{}, err
	}
	return s.searchRediscover(ctx, user, platform, limit, newRecommendPick(exclusions))
}

func (s *Service) searchRediscover(ctx context.Context, user int64, platform string, limit int, state *recommendPick) (RediscoverBatch, error) {
	ranked, err := s.rankRediscover(ctx, user, platform, state, true)
	if err != nil {
		return RediscoverBatch{}, err
	}
	budget := 0
	if platform != "" {
		budget = resolveAttemptBudget(limit)
	}
	if err := s.pickTracks(ctx, state, ranked, limit, platform, budget); err != nil {
		return RediscoverBatch{}, err
	}
	return s.rediscoverBatch(ctx, state), nil
}

func (s *Service) rediscoverBatch(ctx context.Context, state *recommendPick) RediscoverBatch {
	batch := s.cachedRediscoverBatch(state)
	batch.Tracks = s.hydrateRediscoverCovers(ctx, batch.Tracks)
	return batch
}

func (s *Service) cachedRediscoverBatch(state *recommendPick) RediscoverBatch {
	batch := state.batch()
	if s != nil && s.Library != nil {
		if reporter, ok := s.Library.(interface{ SnapshotState() LibrarySnapshotState }); ok {
			snapshot := reporter.SnapshotState()
			batch.LibraryStale = snapshot.Stale
			batch.LibrarySnapshotAt = snapshot.LoadedAt
		}
	}
	return batch
}

func (s *Service) hydrateRediscoverCovers(ctx context.Context, tracks []Track) []Track {
	tracks = s.hydrateNeteaseCovers(ctx, tracks, len(tracks))
	// Rediscover displays one track at a time.
	if len(tracks) == 1 {
		track := &tracks[0]
		if loader, ok := s.Provider.(interface {
			QQCover(context.Context, string) (string, error)
		}); ok && track.Platform == "qq" && qqmusic.ValidSongMID(track.ID) && qqmusic.AlbumCoverID(track.CoverURL) == "" {
			query, cancel := context.WithTimeout(ctx, 3*time.Second)
			cover, err := loader.QQCover(query, track.ID)
			cancel()
			if err == nil && cover != "" {
				track.CoverURL = cover
			}
		}
	}
	return tracks
}

func (s *Service) rankRediscover(ctx context.Context, user int64, platform string, state *recommendPick, enrichYouTube bool) ([]Track, error) {
	favorites, err := s.Store.Favorites(ctx, user)
	if err != nil {
		return nil, err
	}
	// YouTube metadata can take long enough to miss the click. Fill at most
	// ten unverified favorites after this response; the next lookup uses the cache.
	if enrichYouTube {
		s.scheduleYouTubeFavoriteEnrich(user, platform, favorites)
	}
	history, historyErr := s.cachedHistory(ctx)
	if historyErr != nil && len(favorites) == 0 {
		return nil, historyErr
	}
	activeFavorites := make([]Track, 0, len(favorites))
	for _, track := range favorites {
		if track.Favorite {
			activeFavorites = append(activeFavorites, track)
		}
	}
	merged := map[string]Track{}
	for _, t := range append(history, activeFavorites...) {
		key := Identity(t)
		old, ok := merged[key]
		if !ok {
			merged[key] = t
			continue
		}
		if t.Favorite {
			old.Favorite = true
		}
		if t.Plays > old.Plays {
			old.Plays = t.Plays
		}
		if t.LastPlayed.After(old.LastPlayed) {
			old.LastPlayed = t.LastPlayed
		}
		if old.URL == "" && t.URL != "" {
			old.Platform = t.Platform
			old.ID = t.ID
			old.URL = t.URL
			old.Verified = t.Verified
			old.Duration = t.Duration
		}
		merged[key] = old
	}
	var ranked []Track
	for key, t := range merged {
		if t.NonMusic || t.Title == "" || t.Artist == "" {
			continue
		}
		if state.exclude(key, t) {
			continue
		}
		ranked = append(ranked, t)
	}
	sort.Slice(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		aShown, bShown := state.shownAt[Identity(a)], state.shownAt[Identity(b)]
		if aShown != bShown {
			return aShown < bShown
		}
		if a.Favorite != b.Favorite {
			return a.Favorite
		}
		// A rediscovery candidate should feel like something the user liked
		// enough to keep but has not heard for a long time. Compare a
		// log-shaped play score so one heavily repeated song does not crowd out
		// every other favorite.
		aScore, bScore := rediscoverScore(a), rediscoverScore(b)
		if aScore != bScore {
			return aScore > bScore
		}
		if !a.LastPlayed.Equal(b.LastPlayed) {
			return a.LastPlayed.Before(b.LastPlayed)
		}
		return Identity(a) < Identity(b)
	})
	return ranked, nil
}

type neteaseCoverLoader interface {
	NeteaseTracks(context.Context, []string) ([]Track, error)
}

// hydrateNeteaseCovers repairs durable favorites and recommendation caches
// created before cover URLs were stored. One detail request can fill the
// candidates that are about to be shown.
func (s *Service) hydrateNeteaseCovers(ctx context.Context, tracks []Track, limit int) []Track {
	loader, ok := s.Provider.(neteaseCoverLoader)
	if !ok || limit <= 0 {
		return tracks
	}
	positions := map[string][]int{}
	ids := make([]string, 0, min(limit, len(tracks)))
	seen := map[string]bool{}
	for i, track := range tracks {
		if track.Platform != "netease" || !netease.ValidSongID(track.ID) || netease.CoverURL(track.CoverURL) != "" {
			continue
		}
		positions[track.ID] = append(positions[track.ID], i)
		if !seen[track.ID] {
			if len(ids) >= limit {
				break
			}
			seen[track.ID] = true
			ids = append(ids, track.ID)
		}
	}
	if len(ids) == 0 {
		return tracks
	}
	query, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	details, err := loader.NeteaseTracks(query, ids)
	if err != nil {
		utils.WarnWithFormat("[Discovery] 网易云封面补齐失败，稍后重试: %v", err)
		return tracks
	}
	for _, detail := range details {
		cover := netease.CoverURL(detail.CoverURL)
		if cover == "" {
			continue
		}
		for _, index := range positions[detail.ID] {
			tracks[index].CoverURL = cover
		}
	}
	return tracks
}

// rediscoverScore favours repeatedly played songs that have been away for a
// while. The logarithm keeps 100 plays from dwarfing a deeply missed song with
// 20 plays, while the time component lets old favorites rise again.
func rediscoverScore(t Track) float64 {
	plays := float64(t.Plays)
	if plays < 1 {
		plays = 1
	}
	score := math.Log1p(plays)
	if !t.LastPlayed.IsZero() {
		days := time.Since(t.LastPlayed).Hours() / 24
		if days > 0 {
			score += math.Log1p(days) * 0.75
		}
	}
	if t.Favorite {
		score += 1
	}
	return score
}

func resolveAttemptBudget(want int) int {
	if want <= 0 {
		return 0
	}
	return want * 8
}

type recommendPick struct {
	exclusions        map[string]string
	shownAt           map[string]int64
	picks             []rediscoverCandidate
	artists           map[string]int
	skipped           map[string]struct{}
	unconfirmed       map[string]struct{}
	excludedShown     map[string]struct{}
	excludedPending   map[string]struct{}
	excludedDismissed map[string]struct{}
	excludedQueued    map[string]struct{}
	excludedArtist    map[string]struct{}
	excludedDuplicate map[string]struct{}
	excludedOther     map[string]struct{}
	unavailable       map[string]struct{}
	onPick            func(rediscoverCandidate)
}

func newRecommendPick(exclusions map[string]string) *recommendPick {
	return &recommendPick{
		exclusions:        exclusions,
		shownAt:           map[string]int64{},
		artists:           map[string]int{},
		skipped:           map[string]struct{}{},
		unconfirmed:       map[string]struct{}{},
		excludedShown:     map[string]struct{}{},
		excludedPending:   map[string]struct{}{},
		excludedDismissed: map[string]struct{}{},
		excludedQueued:    map[string]struct{}{},
		excludedArtist:    map[string]struct{}{},
		excludedDuplicate: map[string]struct{}{},
		excludedOther:     map[string]struct{}{},
		unavailable:       map[string]struct{}{},
	}
}

func newRecommendPickWithShown(exclusions map[string]string, shownAt map[string]int64) *recommendPick {
	state := newRecommendPick(exclusions)
	if shownAt != nil {
		state.shownAt = shownAt
	}
	return state
}

func (s *Service) pickTracks(ctx context.Context, state *recommendPick, ranked []Track, want int, platform string, budget int) error {
	attempts := 0
	got := 0
	for _, t := range ranked {
		if got >= want {
			return nil
		}
		if err := ctx.Err(); err != nil {
			if len(state.picks) > 0 {
				return nil
			}
			return err
		}
		if platform == "" && state.artists[Normalize(t.Artist)] >= 2 {
			state.markDistinct(state.excludedArtist, t)
			continue
		}
		eligible, err := s.rediscoverEligible(ctx, state, t, true)
		if err != nil {
			return err
		}
		if !eligible {
			continue
		}
		attempts++
		if budget > 0 && attempts > budget {
			return nil
		}
		resolved, err := s.resolveCandidate(ctx, t, platform)
		if err != nil {
			if errors.Is(err, ErrAmbiguousRecording) || errors.Is(err, ErrNoUniqueRecording) {
				state.markDistinct(state.unconfirmed, t)
			} else {
				state.markDistinct(state.unavailable, t)
			}
			continue
		}
		if state.exclude(Identity(resolved), resolved) {
			continue
		}
		if Identity(t) != Identity(resolved) {
			eligible, err = s.rediscoverEligible(ctx, state, resolved, true)
			if err != nil {
				return err
			}
			if !eligible {
				continue
			}
		}
		if batchHasWork(state.picks, resolved) {
			state.markDistinct(state.excludedDuplicate, resolved)
			continue
		}
		resolved.Plays = t.Plays
		resolved.LastPlayed = t.LastPlayed
		resolved.Favorite = t.Favorite
		state.picks = append(state.picks, rediscoverCandidate{source: t, track: resolved})
		if state.onPick != nil {
			state.onPick(state.picks[len(state.picks)-1])
		}
		if platform == "" {
			state.artists[Normalize(t.Artist)]++
		}
		got++
	}
	return nil
}

func (s *Service) rediscoverEligible(ctx context.Context, state *recommendPick, track Track, checkPending bool) (bool, error) {
	owned, err := s.Library.Contains(ctx, track)
	if err != nil {
		return false, err
	}
	if owned {
		state.markOwned(track)
		return false, nil
	}
	if checkPending && s.Pending != nil {
		pending, err := s.Pending(ctx, track)
		if err != nil {
			return false, err
		}
		if pending {
			state.markDistinct(state.excludedPending, track)
			return false, nil
		}
	}
	return true, nil
}

func (state *recommendPick) exclude(identity string, track Track) bool {
	if reason := state.exclusions[identity]; reason != "" {
		state.markExclusion(reason, track)
		return true
	}
	return false
}

func (state *recommendPick) markOwned(t Track) {
	state.markDistinct(state.skipped, t)
}

func (state *recommendPick) markExclusion(reason string, t Track) {
	switch reason {
	case ExcludedShown:
		state.markDistinct(state.excludedShown, t)
	case ExcludedPending:
		state.markDistinct(state.excludedPending, t)
	case ExcludedDismissed:
		state.markDistinct(state.excludedDismissed, t)
	case ExcludedQueued:
		state.markDistinct(state.excludedQueued, t)
	default:
		state.markDistinct(state.excludedOther, t)
	}
}

func (state *recommendPick) batch() RediscoverBatch {
	var tracks []Track
	for _, candidate := range state.picks {
		tracks = append(tracks, candidate.track)
	}
	unavailable := len(state.unavailable)
	other := len(state.excludedOther)
	return RediscoverBatch{
		Tracks:           tracks,
		SkippedOwned:     len(state.skipped),
		Unconfirmed:      len(state.unconfirmed),
		SkippedShown:     len(state.excludedShown),
		SkippedPending:   len(state.excludedPending),
		SkippedDismissed: len(state.excludedDismissed),
		SkippedQueued:    len(state.excludedQueued),
		SkippedArtistCap: len(state.excludedArtist),
		SkippedDuplicate: len(state.excludedDuplicate),
		SkippedOther:     other,
		Unavailable:      unavailable,
	}
}

func (state *recommendPick) markDistinct(dst map[string]struct{}, t Track) {
	key := ownershipTitle(t.Title)
	if key == "" {
		key = Identity(t)
	}
	dst[key] = struct{}{}
}

func batchHasWork(out []rediscoverCandidate, candidate Track) bool {
	for _, have := range out {
		if sameOwnedWork(have.track, candidate) {
			return true
		}
	}
	return false
}

func (s *Service) cachedHistory(ctx context.Context) ([]Track, error) {
	if s.History == nil {
		return nil, fmt.Errorf("尚未配置收听历史")
	}
	s.cacheMu.Lock()
	if s.historyReady && time.Since(s.historyAt) < historyCacheTTL {
		tracks := append([]Track(nil), s.historyTracks...)
		s.cacheMu.Unlock()
		return tracks, nil
	}
	s.cacheMu.Unlock()
	tracks, err := s.History(ctx)
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	s.historyTracks = append([]Track(nil), tracks...)
	s.historyAt = time.Now()
	s.historyReady = true
	s.cacheMu.Unlock()
	return tracks, nil
}

func (s *Service) resolveCandidate(ctx context.Context, track Track, platform string) (Track, error) {
	key := platform + "\n" + Normalize(track.Title) + "\n" + Normalize(track.Artist) + "\n" + Normalize(track.Album)
	s.cacheMu.Lock()
	if entry, ok := s.resolveCache[key]; ok {
		ttl := resolveMissTTL
		if entry.err == nil {
			ttl = resolveHitTTL
		}
		if time.Since(entry.at) < ttl {
			cached, err := entry.track, entry.err
			s.cacheMu.Unlock()
			return cached, err
		}
	}
	s.cacheMu.Unlock()
	var resolved Track
	var err error
	if platform == "" {
		resolved, err = s.Provider.Resolve(ctx, track, "")
	} else {
		resolved, err = s.Provider.ResolveOn(ctx, track, platform)
	}
	if ctx.Err() == nil && (err == nil || errors.Is(err, ErrAmbiguousRecording) || errors.Is(err, ErrNoUniqueRecording)) {
		s.cacheMu.Lock()
		if s.resolveCache == nil {
			s.resolveCache = map[string]resolveCacheEntry{}
		}
		if len(s.resolveCache) > 4000 {
			s.resolveCache = map[string]resolveCacheEntry{}
		}
		s.resolveCache[key] = resolveCacheEntry{track: resolved, err: err, at: time.Now()}
		s.cacheMu.Unlock()
	}
	return resolved, err
}

// ResolveFromAnotherPlatform forces a fresh cross-platform lookup for a failed
// job, bypassing the normal resolve cache. It never reuses the original source
// URL because that source has already failed.
func (s *Service) ResolveFromAnotherPlatform(ctx context.Context, track Track) (Track, error) {
	if s.Provider == nil {
		return Track{}, errors.New("收藏来源服务尚未就绪")
	}
	source := strings.TrimSpace(track.Platform)
	if err := s.ClearResolveCache(track, ""); err != nil {
		return Track{}, err
	}
	if source != "" {
		track.URL = ""
	}
	resolved, err := s.Provider.Resolve(ctx, track, source)
	if err != nil {
		return Track{}, err
	}
	if !SameRecording(track, resolved) || resolved.Platform == source {
		return Track{}, ErrNoUniqueRecording
	}
	resolved.Plays = track.Plays
	resolved.LastPlayed = track.LastPlayed
	resolved.Favorite = track.Favorite
	resolved.CardAction = ""
	resolved.IngestID = ""
	resolved.IngestNote = ""
	// Mark the chosen alternate as an explicit user decision. ProcessOne then
	// retries that exact source instead of trying to resolve back to the
	// original failed platform.
	resolved.Approved = true
	return resolved, nil
}

// ClearResolveCache removes cached lookup results for one recording. It is
// used for explicit user retries, where a prior miss must not suppress a new
// search.
func (s *Service) ClearResolveCache(track Track, platform string) error {
	key := platform + "\n" + Normalize(track.Title) + "\n" + Normalize(track.Artist) + "\n" + Normalize(track.Album)
	s.cacheMu.Lock()
	delete(s.resolveCache, key)
	s.cacheMu.Unlock()
	return nil
}

func (s *Service) Run(ctx context.Context) error {
	if err := s.Store.Recover(ctx); err != nil {
		return err
	}
	poll := s.PollInterval
	if poll <= 0 {
		poll = 10 * time.Minute
	}
	summary := s.SummaryInterval
	if summary <= 0 {
		summary = 30 * time.Minute
	}
	// Favorite reads stay off this loop. A slow list fetch must not stall the
	// download queue, and a long download must not delay the next read.
	utils.InfoWithFormat("[Discovery] 收藏读取已单独运行，间隔 %s", poll.Round(time.Second))
	var polls sync.WaitGroup
	polls.Add(1)
	go func() {
		defer polls.Done()
		s.runFavoritePoll(ctx, poll)
	}()
	if s.SlowNetease {
		polls.Add(1)
		go func() {
			defer polls.Done()
			s.runTasteRefill(ctx)
		}()
	}
	polls.Add(1)
	go func() {
		defer polls.Done()
		s.runRediscoverRefills(ctx)
	}()
	if s.Taste != nil {
		polls.Add(1)
		go func() {
			defer polls.Done()
			s.runTasteBufferRefills(ctx)
		}()
	}
	defer polls.Wait()
	nextSummary := time.Now().Add(summary)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := s.ProcessOne(ctx); err != nil && !errors.Is(err, sql.ErrNoRows) {
				if ctx.Err() != nil {
					return nil
				}
				if s.OnError != nil {
					s.OnError(err)
				}
				// A transient persistence failure after claiming must not leave a
				// permanent running task. Library/recent-download checks protect
				// recovery after media was already committed.
				if recoverErr := s.Store.Recover(ctx); recoverErr != nil {
					utils.WarnWithFormat("[Discovery] 恢复未完成的入库任务失败: %v", recoverErr)
				}
			}
			if time.Now().After(nextSummary) {
				if err := s.Digest(ctx); err != nil {
					utils.WarnWithFormat("[Discovery] 确认收藏入库状态失败: %v", err)
				}
				nextSummary = time.Now().Add(summary)
			}
		}
	}
}

// runFavoritePoll reads favorites, then waits. The wait starts after the read
// returns, so two reads never overlap. The first read still happens as soon
// as the service starts.
func (s *Service) runFavoritePoll(ctx context.Context, poll time.Duration) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			utils.InfoWithFormat("[Discovery] 收藏读取已停止")
			return
		case <-timer.C:
			if s.Enabled {
				round, cancel := context.WithTimeout(ctx, favoriteSyncRoundTimeout)
				fresh, syncErr := s.Sync(round, 0)
				cancel()
				if ctx.Err() != nil {
					utils.InfoWithFormat("[Discovery] 收藏读取已停止")
					return
				}
				if errors.Is(syncErr, context.DeadlineExceeded) {
					utils.WarnWithFormat("[Discovery] 收藏读取本轮超时，已在 %s 停止并等待下一轮", favoriteSyncRoundTimeout)
				}
				s.notifyFresh(fresh)
			}
			timer.Reset(poll)
		}
	}
}

func (s *Service) ProcessOne(ctx context.Context) (resultErr error) {
	s.workMu.Lock()
	defer s.workMu.Unlock()
	j, err := s.Store.Claim(ctx, s.Enabled)
	if err != nil {
		return err
	}
	j.File = nil
	utils.InfoWithFormat("[Discovery] 开始入库 %s", discoveryTrackLabel(j.Track))
	defer func() {
		if recovered := recover(); recovered != nil {
			utils.WarnWithFormat("[Discovery] 入库处理异常 %s: %v", discoveryTrackLabel(j.Track), recovered)
			resultErr = s.Store.Finish(context.Background(), j, Failed, "下载处理异常，请检查处理器日志后重试", "", 0)
		}
	}()
	tasteRecommended := j.Track.TasteRecommended
	sourceCard := j.Track.SourceCard
	inlineResult := j.Track.InlineResult
	finish := func(state, message, result string, next int64) error {
		j.Track.TasteRecommended = tasteRecommended
		j.Track.SourceCard = sourceCard
		j.Track.InlineResult = inlineResult
		err := s.Store.Finish(ctx, j, state, message, result, next)
		logDiscoveryJob(j, state, message, err)
		return err
	}
	if s.Authorized != nil && !s.Authorized(j.User, j.Chat) {
		return finish(Failed, "用户授权已变更，任务未执行", "", 0)
	}
	retry := func(err error) error {
		state := Queued
		next := time.Now().Add(time.Duration(j.Attempts) * time.Minute).Unix()
		if j.Attempts >= 4 {
			state = Failed
		}
		return finish(state, err.Error(), "", next)
	}
	t, skip, err := s.Provider.Enrich(ctx, j.Track)
	if err != nil {
		return retry(err)
	}
	j.Track = t
	if t.Verified {
		unique, e := s.Store.AdoptIdentity(ctx, j)
		if e != nil {
			return retry(e)
		}
		if !unique {
			return finish(Ignored, "已合并到同一首歌曲的任务", "", 0)
		}
	}
	if skip {
		return finish(Ignored, "不是可归档的音乐单曲", "", 0)
	}
	if !t.Verified && !t.Approved {
		return finish(NeedsConfirmation, "无法明确识别音乐单曲，需确认原链接音频", "", 0)
	}
	owned, ambiguous, err := s.downloadOwnership(ctx, t)
	if err != nil {
		return retry(err)
	}
	if owned {
		return finish(Owned, "曲库已有该版本", "", 0)
	}
	if s.Pending != nil {
		pending, e := s.Pending(ctx, t)
		if e != nil {
			return retry(e)
		}
		if pending {
			return finish(PendingUpload, "等待近期下载或上传完成", "", 0)
		}
	}
	if ambiguous && !t.Approved {
		return finish(NeedsConfirmation, "曲库里有同名歌曲，请确认是否下载这个版本", "", 0)
	}
	result, err := s.Download(ctx, t)
	if err != nil {
		if state, reason := audioDuplicateOutcome(err); state != "" {
			return finish(state, reason, "", 0)
		}
		if t.Approved {
			return retry(err)
		}
		if errors.Is(err, errMetadataAmbiguous) {
			return finish(NeedsConfirmation, err.Error(), "", 0)
		}
		alternate, e := s.resolveIngestAlternate(ctx, t)
		if e != nil {
			if errors.Is(e, ErrAmbiguousRecording) {
				return finish(NeedsConfirmation, "原平台不可用，其他平台版本存疑；可确认重试原链接或跳过", "", 0)
			}
			return retry(fmt.Errorf("原平台下载失败，未找到明确同版替代；%w", err))
		}
		// Recheck against the actual library after resolving a cross-platform ID.
		owned, ambiguous, e = s.downloadOwnership(ctx, alternate)
		if e != nil {
			return retry(e)
		}
		if owned {
			return finish(Owned, "曲库已有该版本", "", 0)
		}
		if ambiguous {
			j.Track = alternate
			return finish(NeedsConfirmation, "替代音源与曲库中的歌曲同名，请确认是否下载这个版本", "", 0)
		}
		result, err = s.Download(ctx, alternate)
		if err != nil {
			if state, reason := audioDuplicateOutcome(err); state != "" {
				j.Track = alternate
				return finish(state, reason, "", 0)
			}
			return retry(err)
		}
	}
	if result.Track != nil {
		j.Track = *result.Track
	}
	if j.SourceAccount == "" || inlineResult {
		j.File = result.File
	}
	state := Completed
	if result.Pending {
		state = PendingUpload
	}
	if err := finish(state, "", result.Detail, 0); err != nil {
		return err
	}
	if state == Completed && j.File != nil && s.NotifyIngested != nil {
		stored, err := s.Store.Job(ctx, j.ID)
		if err != nil {
			return err
		}
		return s.notifyIngestedJob(ctx, stored)
	}
	return nil
}

func (s *Service) resolveIngestAlternate(ctx context.Context, t Track) (Track, error) {
	if !t.TasteRecommended {
		return s.Provider.Resolve(ctx, t, t.Platform)
	}
	platform := "qq"
	if t.Platform == "qq" {
		platform = "netease"
	}
	return s.Provider.ResolveOn(ctx, t, platform)
}

func audioDuplicateOutcome(err error) (state, reason string) {
	var match *audiodupe.LibraryMatch
	if errors.As(err, &match) {
		switch match.Decision {
		case audiodupe.DecisionSkip:
			return Owned, match.Error()
		case audiodupe.DecisionConfirm:
			return NeedsConfirmation, match.Error()
		}
	}
	return "", ""
}

func (s *Service) downloadOwnership(ctx context.Context, t Track) (owned, ambiguous bool, err error) {
	if library, ok := s.Library.(interface {
		matchOwnership(context.Context, Track) (bool, bool, error)
	}); ok {
		return library.matchOwnership(ctx, t)
	}
	owned, err = s.Library.Contains(ctx, t)
	return owned, false, err
}

func (s *Service) Reconcile(ctx context.Context, user int64) error {
	jobs, err := s.Store.PendingJobs(ctx, user)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.State != PendingUpload {
			continue
		}
		owned, e := s.Library.Contains(ctx, j.Track)
		if e != nil {
			return e
		}
		if owned {
			if j.File != nil {
				ready, verifyErr := uploadedDiscoveryFile(j.File)
				if verifyErr != nil {
					utils.WarnWithFormat("[Discovery] 无法核对待上传歌曲 %s: %v", discoveryTrackLabel(j.Track), verifyErr)
				}
				if !ready {
					continue
				}
			}
			completed, e := s.Store.completePending(ctx, j)
			if e != nil {
				utils.WarnWithFormat("[Discovery] 待上传歌曲没能标成已入库 %s: %v", discoveryTrackLabel(j.Track), e)
				return e
			}
			if completed {
				utils.InfoWithFormat("[Discovery] 待上传歌曲已入库 %s", discoveryTrackLabel(j.Track))
			}
		}
	}
	return nil
}

func StateLabel(state string) string {
	switch state {
	case Queued:
		return "排队"
	case Running:
		return "下载中"
	case PendingUpload:
		return "待上传／待曲库确认"
	case Completed:
		return "已入库"
	case Owned:
		return "曲库已有"
	case NeedsConfirmation:
		return "待确认"
	case Failed:
		return "失败"
	case Ignored:
		return "已跳过"
	}
	return state
}

func (s *Service) Digest(ctx context.Context) error {
	if s.Notify == nil && s.NotifyIngested == nil {
		return nil
	}
	_ = s.Reconcile(ctx, 0)
	jobs, err := s.Store.Jobs(ctx, 0, true)
	if err != nil {
		return err
	}
	groups := map[int64][]Job{}
	for _, j := range jobs {
		if j.State == Completed && j.File != nil && s.NotifyIngested != nil {
			if err := s.notifyIngestedJob(ctx, j); err != nil {
				return err
			}
			continue
		}
		if j.State != Queued && j.State != Running {
			groups[j.Chat] = append(groups[j.Chat], j)
		}
	}
	if s.Notify == nil && s.NotifySong == nil {
		return nil
	}
	for chat, list := range groups {
		if s.Authorized != nil && !s.Authorized(list[0].User, chat) {
			continue
		}
		for _, j := range list {
			if j.State == Failed || j.State == NeedsConfirmation {
				utils.InfoWithFormat("[Discovery] %s未再推送汇总，可在 /favorites 查看：%s", StateLabel(j.State), discoveryTrackLabel(j.Track))
			}
			if err = s.Store.NotifyDone(ctx, j.ID, j.Updated, j.State); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) notifyIngestedJob(ctx context.Context, j Job) error {
	if j.State != Completed || (s.Authorized != nil && !s.Authorized(j.User, j.Chat)) {
		return nil
	}
	if err := s.NotifyIngested(j); err != nil {
		utils.WarnWithFormat("[Discovery] 入库操作卡片发送失败，将在汇总时重试: %v", err)
		return nil
	}
	return s.Store.NotifyDone(ctx, j.ID, j.Updated, j.State)
}

func discoveryTrackLabel(track Track) string {
	title := strings.TrimSpace(track.Title)
	if title == "" {
		title = strings.TrimSpace(track.ID)
	}
	if title == "" {
		title = "未命名"
	}
	label := freshPlatformLabel(track.Platform) + "《" + truncateRunes(title, 40) + "》"
	if artist := strings.TrimSpace(track.Artist); artist != "" {
		label += truncateRunes(artist, 24)
	}
	return label
}

func logDiscoveryJob(job Job, state, message string, err error) {
	label := discoveryTrackLabel(job.Track)
	if err != nil {
		utils.WarnWithFormat("[Discovery] 入库状态没能写入 %s → %s: %v", label, state, err)
		return
	}
	note := clipDiscoveryLog(message)
	switch state {
	case Failed, NeedsConfirmation:
		utils.WarnWithFormat("[Discovery] 入库结束 %s → %s：%s", label, StateLabel(state), note)
	case Queued:
		utils.WarnWithFormat("[Discovery] 入库稍后重试 %s：%s", label, note)
	default:
		if note != "" {
			utils.InfoWithFormat("[Discovery] 入库结束 %s → %s：%s", label, StateLabel(state), note)
			return
		}
		utils.InfoWithFormat("[Discovery] 入库结束 %s → %s", label, StateLabel(state))
	}
}

func clipDiscoveryLog(value string) string {
	return truncateRunes(strings.Join(strings.Fields(value), " "), 180)
}
