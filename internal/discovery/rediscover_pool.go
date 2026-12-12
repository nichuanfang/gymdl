package discovery

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nichuanfang/gymdl/utils"
)

const (
	rediscoverPoolTarget     = 10
	rediscoverPoolLow        = 3
	rediscoverPoolTTL        = 30 * time.Minute
	rediscoverRefillTimeout  = 35 * time.Second
	rediscoverRefillCooldown = time.Minute
	rediscoverPoolMaxKeys    = 64
)

type rediscoverCandidate struct {
	source Track
	track  Track
}

type rediscoverPoolKey struct {
	user     int64
	platform string
}

type bufferedRediscoverCandidate struct {
	rediscoverCandidate
	expires        time.Time
	coverScheduled bool
}

type rediscoverPoolEntry struct {
	candidates []bufferedRediscoverCandidate
	filling    bool
	retryAfter time.Time
}

type rediscoverRefill struct {
	key   rediscoverPoolKey
	shown Track
}

type rediscoverBuffer struct {
	mu       sync.Mutex
	entries  map[rediscoverPoolKey]*rediscoverPoolEntry
	requests chan rediscoverRefill
}

func (p *rediscoverBuffer) queueLocked() chan rediscoverRefill {
	if p.requests == nil {
		p.requests = make(chan rediscoverRefill, 8)
		p.entries = make(map[rediscoverPoolKey]*rediscoverPoolEntry)
	}
	return p.requests
}

func (p *rediscoverBuffer) pruneLocked(now time.Time) {
	for key, entry := range p.entries {
		entry.candidates = slices.DeleteFunc(entry.candidates, func(candidate bufferedRediscoverCandidate) bool {
			return !now.Before(candidate.expires)
		})
		if len(entry.candidates) == 0 && !entry.filling && !now.Before(entry.retryAfter) {
			delete(p.entries, key)
		}
	}
}

func (p *rediscoverBuffer) snapshot(key rediscoverPoolKey) []bufferedRediscoverCandidate {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked(time.Now())
	if entry := p.entries[key]; entry != nil {
		return slices.Clone(entry.candidates)
	}
	return nil
}

func (p *rediscoverBuffer) remove(key rediscoverPoolKey, candidate bufferedRediscoverCandidate) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked(time.Now())
	entry := p.entries[key]
	if entry == nil {
		return false
	}
	for i, current := range entry.candidates {
		// Artwork may be enriched after the snapshot was read. Match the
		// immutable slot so enrichment cannot turn a cache hit into a search.
		if candidate.source == current.source && candidate.track.ID == current.track.ID &&
			candidate.track.Platform == current.track.Platform && candidate.expires.Equal(current.expires) {
			entry.candidates = slices.Delete(entry.candidates, i, i+1)
			return true
		}
	}
	return false
}

// RediscoverBuffered takes one candidate for a Telegram card. Read-only previews
// use Rediscover so a Web or AI preview does not drain this buffer.
func (s *Service) RediscoverBuffered(ctx context.Context, user int64, platform string, limit int) (RediscoverBatch, error) {
	return s.RediscoverAfter(ctx, user, platform, limit, nil)
}

// RediscoverAfter also excludes tracks already on the current Telegram card.
func (s *Service) RediscoverAfter(ctx context.Context, user int64, platform string, limit int, seen []Track) (RediscoverBatch, error) {
	return s.rediscoverAfter(ctx, user, platform, limit, seen, false)
}

// RediscoverAutoAfter checks both buffers before starting a catalog search.
func (s *Service) RediscoverAutoAfter(ctx context.Context, user int64, platform string, limit int, seen []Track) (RediscoverBatch, error) {
	return s.rediscoverAfter(ctx, user, platform, limit, seen, true)
}

func (s *Service) rediscoverAfter(ctx context.Context, user int64, platform string, limit int, seen []Track, auto bool) (RediscoverBatch, error) {
	if err := validateRediscoverRequest(platform, limit); err != nil {
		return RediscoverBatch{}, err
	}
	hardExclusions, shownAt, err := s.Store.exclusionsWithShown(ctx, user, true, true)
	if err != nil {
		return RediscoverBatch{}, err
	}
	// Fresh searches may reconsider older shown songs, but buffered candidates
	// must honor the full 30-day exclusion. Derive both views from one DB scan.
	exclusions := make(map[string]string, len(hardExclusions))
	for identity, reason := range hardExclusions {
		if reason != ExcludedShown {
			exclusions[identity] = reason
		}
	}
	// Stock prepared under the previous policy must not bypass hard display
	// exclusions. The queue itself may contain older candidates while the
	// current request still orders all fresh results by shown time.
	for _, track := range seen {
		identity := Identity(track)
		if exclusions[identity] == "" {
			exclusions[identity] = ExcludedShown
		}
	}
	state := newRecommendPickWithShown(exclusions, shownAt)
	platforms := []string{platform}
	if auto {
		other := "qq"
		if platform == other {
			other = "netease"
		}
		platforms = append(platforms, other)
	}
	for _, catalog := range platforms {
		found, err := s.takeRediscover(ctx, user, catalog, state, hardExclusions)
		if err != nil {
			return RediscoverBatch{}, err
		}
		if found {
			// Covers were prepared by the worker. A click must not wait for
			// optional artwork requests, even when the provider is unavailable.
			return s.cachedRediscoverBatch(state), nil
		}
	}
	if !auto {
		return s.searchRediscover(ctx, user, platform, limit, state)
	}
	var batch RediscoverBatch
	var lastErr error
	incomplete := false
	for _, catalog := range platforms {
		query, cancel := context.WithTimeout(ctx, 25*time.Second)
		result, err := s.searchRediscover(query, user, catalog, limit, newRecommendPickWithShown(exclusions, shownAt))
		cancel()
		if len(result.Tracks) > 0 || ctx.Err() != nil {
			return result, err
		}
		batch = result
		if err != nil {
			lastErr = err
		}
		incomplete = incomplete || result.Unavailable > 0
	}
	if lastErr == nil && incomplete {
		lastErr = ErrRecordingSearchIncomplete
	}
	return batch, lastErr
}

func (s *Service) takeRediscover(ctx context.Context, user int64, platform string, state *recommendPick, hardExclusions map[string]string) (bool, error) {
	key := rediscoverPoolKey{user: user, platform: platform}
	for _, candidate := range s.rediscoverPool.snapshot(key) {
		// Rediscover refresh ordering changes, but buffered candidates must
		// still honor the normal 30-day display exclusion.
		if sourceIdentity := Identity(candidate.source); hardExclusions[sourceIdentity] == ExcludedShown {
			state.markDistinct(state.excludedShown, candidate.source)
			s.rediscoverPool.remove(key, candidate)
			continue
		}
		if trackIdentity := Identity(candidate.track); hardExclusions[trackIdentity] == ExcludedShown {
			state.markDistinct(state.excludedShown, candidate.track)
			s.rediscoverPool.remove(key, candidate)
			continue
		}
		eligible, err := s.checkBufferedRediscover(ctx, state, user, candidate.rediscoverCandidate)
		if err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if s.rediscoverPool.remove(key, candidate) && eligible {
			state.picks = append(state.picks, candidate.rediscoverCandidate)
			// Candidates prepared by the worker never repeat optional artwork
			// requests, including when background enrichment is still running.
			if !candidate.coverScheduled {
				state.picks[len(state.picks)-1].track = s.hydrateRediscoverCovers(ctx, []Track{candidate.track})[0]
			}
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) checkBufferedRediscover(ctx context.Context, state *recommendPick, user int64, candidate rediscoverCandidate) (bool, error) {
	sourceID, trackID := Identity(candidate.source), Identity(candidate.track)
	if state.exclude(sourceID, candidate.source) || state.exclude(trackID, candidate.track) {
		return false, nil
	}
	if candidate.source.Favorite {
		// A user may un-like the track or rebind the source account while it waits.
		active, err := s.Store.isActiveFavorite(ctx, user, candidate.source)
		if err != nil || !active {
			return false, err
		}
	}
	if sourceID != trackID {
		eligible, err := s.rediscoverEligible(ctx, state, candidate.source, true)
		if err != nil || !eligible {
			return false, err
		}
	}
	return s.rediscoverEligible(ctx, state, candidate.track, true)
}

// WarmRediscover schedules one bounded refill for a platform after a card was
// shown. The service worker handles it independently of the Telegram request.
func (s *Service) WarmRediscover(user int64, platform string, shown Track) {
	if user <= 0 || validateRediscoverRequest(platform, 1) != nil || s.Store == nil || s.Provider == nil || s.Library == nil {
		return
	}
	key := rediscoverPoolKey{user: user, platform: platform}
	pool := &s.rediscoverPool
	pool.mu.Lock()
	defer pool.mu.Unlock()
	queue := pool.queueLocked()
	now := time.Now()
	pool.pruneLocked(now)
	entry := pool.entries[key]
	if entry == nil {
		if len(pool.entries) >= rediscoverPoolMaxKeys {
			return
		}
		entry = &rediscoverPoolEntry{}
		pool.entries[key] = entry
	}
	if entry.filling || len(entry.candidates) > rediscoverPoolLow || now.Before(entry.retryAfter) {
		return
	}
	select {
	case queue <- rediscoverRefill{key: key, shown: shown}:
		entry.filling = true
	default:
	}
}

func (s *Service) runRediscoverRefills(ctx context.Context) {
	pool := &s.rediscoverPool
	pool.mu.Lock()
	queue := pool.queueLocked()
	pool.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-queue:
			if ctx.Err() != nil {
				return
			}
			s.refillRediscover(ctx, request)
		}
	}
}

func (s *Service) refillRediscover(ctx context.Context, request rediscoverRefill) {
	pool, key := &s.rediscoverPool, request.key
	defer func() {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		now := time.Now()
		pool.pruneLocked(now)
		entry := pool.entries[key]
		entry.filling = false
		if len(entry.candidates) < rediscoverPoolTarget {
			entry.retryAfter = now.Add(rediscoverRefillCooldown)
		}
	}()

	if s.Authorized != nil && !s.Authorized(key.user, key.user) {
		return
	}
	query, cancel := context.WithTimeout(ctx, rediscoverRefillTimeout)
	defer cancel()
	exclusions, shownAt, err := s.Store.exclusionsWithShown(query, key.user, true, false)
	if err != nil {
		return
	}
	state := newRecommendPickWithShown(exclusions, shownAt)
	// Avoid preparing the current card or duplicating the unconsumed stock,
	// even when the current platform credits differ from historical metadata.
	state.picks = append(state.picks, rediscoverCandidate{track: request.shown})
	stock := pool.snapshot(key)
	for _, candidate := range stock {
		state.picks = append(state.picks, candidate.rediscoverCandidate)
		state.exclusions[Identity(candidate.source)] = ExcludedOther
	}
	state.onPick = func(candidate rediscoverCandidate) {
		if !candidate.track.Verified || candidate.track.URL == "" || candidate.track.Platform != key.platform {
			return
		}
		if ctx.Err() != nil {
			return
		}
		buffered := bufferedRediscoverCandidate{rediscoverCandidate: candidate, expires: time.Now().Add(rediscoverPoolTTL), coverScheduled: true}
		pool.mu.Lock()
		entry := pool.entries[key]
		if len(entry.candidates) >= rediscoverPoolTarget {
			pool.mu.Unlock()
			return
		}
		entry.candidates = append(entry.candidates, buffered)
		pool.mu.Unlock()
		// Make the playable candidate available before fetching optional art.
		// If a click consumes it meanwhile, the enrichment is simply discarded.
		enriched := s.hydrateRediscoverCovers(query, []Track{candidate.track})[0]
		pool.mu.Lock()
		defer pool.mu.Unlock()
		for i, current := range entry.candidates {
			if current == buffered {
				entry.candidates[i].track = enriched
				break
			}
		}
	}
	ranked, err := s.rankRediscover(query, key.user, key.platform, state, false)
	if err == nil {
		// One small search budget per round keeps background traffic bounded.
		err = s.pickTracks(query, state, ranked, rediscoverPoolTarget-len(stock), key.platform, rediscoverPoolTarget)
	}
	if err != nil && query.Err() == nil {
		utils.WarnWithFormat("[Discovery] 遗珠候选补充失败 platform=%s", key.platform)
	}
}
