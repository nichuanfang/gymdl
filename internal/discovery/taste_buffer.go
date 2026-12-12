package discovery

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	tasteBufferSize           = 16
	tasteBufferLow            = 3
	tasteBufferTTL            = 30 * time.Minute
	tasteBufferRefillCooldown = time.Minute
	tasteBufferRefillTimeout  = 45 * time.Second
	tasteBufferMaxKeys        = 64
)

type tasteBufferKey struct {
	user     int64
	platform string
	filter   TasteFilter
}

type tasteBufferStock struct {
	choices    []tasteChoice
	expires    time.Time
	refilling  bool
	retryAfter time.Time
}

type tasteBufferRefill struct {
	key     tasteBufferKey
	request TasteRequest
	shown   Track
}

type tasteBuffer struct {
	mu      sync.Mutex
	stock   map[tasteBufferKey]*tasteBufferStock
	refills chan tasteBufferRefill
}

// stockLocked keeps the cache bounded even when users try many different filters.
func (p *tasteBuffer) stockLocked(key tasteBufferKey, now time.Time, create bool) *tasteBufferStock {
	for k, stock := range p.stock {
		if !now.Before(stock.expires) {
			stock.choices = nil
		}
		if len(stock.choices) == 0 && !stock.refilling && !now.Before(stock.retryAfter) {
			delete(p.stock, k)
		}
	}
	stock := p.stock[key]
	if stock == nil && create && len(p.stock) < tasteBufferMaxKeys {
		if p.stock == nil {
			p.stock = make(map[tasteBufferKey]*tasteBufferStock)
		}
		stock = &tasteBufferStock{}
		p.stock[key] = stock
	}
	return stock
}

func (p *tasteBuffer) list(key tasteBufferKey) []tasteChoice {
	p.mu.Lock()
	defer p.mu.Unlock()
	if stock := p.stockLocked(key, time.Now(), false); stock != nil {
		return slices.Clone(stock.choices)
	}
	return nil
}

func (p *tasteBuffer) remove(key tasteBufferKey, choice tasteChoice) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if stock := p.stockLocked(key, time.Now(), false); stock != nil {
		if i := slices.Index(stock.choices, choice); i >= 0 {
			stock.choices = slices.Delete(stock.choices, i, i+1)
			return true
		}
	}
	return false
}

func (p *tasteBuffer) add(key tasteBufferKey, choices []tasteChoice) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.addLocked(key, time.Now(), choices)
}

func (p *tasteBuffer) addLocked(key tasteBufferKey, now time.Time, choices []tasteChoice) {
	if len(choices) == 0 {
		return
	}
	stock := p.stockLocked(key, now, true)
	if stock == nil {
		return
	}
	if len(stock.choices) == 0 {
		stock.expires = now.Add(tasteBufferTTL)
	}
	for _, choice := range choices {
		if len(stock.choices) >= tasteBufferSize {
			break
		}
		if !slices.ContainsFunc(stock.choices, func(existing tasteChoice) bool {
			return tasteSameSong(existing.track, choice.track)
		}) {
			stock.choices = append(stock.choices, choice)
		}
	}
}

func (s *Service) takeBufferedTaste(ctx context.Context, user int64, req TasteRequest, profile tasteProfile) (TasteResult, error) {
	key := tasteBufferKey{user: user, platform: req.Platform, filter: req.Filter}
	choices := s.tasteBuffer.list(key)
	// Prefer the requested lane but use the other lane if it is all that remains.
	for _, explore := range [2]bool{req.ExploreFirst, !req.ExploreFirst} {
		for _, choice := range choices {
			if choice.explore != explore {
				continue
			}
			track := choice.track
			if profile.exclusions[Identity(track)] != "" || tasteHasSong(track, profile.known[ownershipTitle(track.Title)]) {
				s.tasteBuffer.remove(key, choice)
				continue
			}
			owned, pending, err := s.checkTasteAvailability(ctx, track)
			if err != nil {
				return TasteResult{}, err
			}
			if err := ctx.Err(); err != nil {
				return TasteResult{}, err
			}
			if s.tasteBuffer.remove(key, choice) && !owned && !pending {
				result := choice.result([]string{profile.notice})
				result.Source = req.Platform + "_buffer"
				return result, nil
			}
		}
	}
	return TasteResult{}, nil
}

func (s *Service) recommendSearchTaste(ctx context.Context, user int64, req TasteRequest, profile tasteProfile) (TasteResult, error) {
	buffered, err := s.takeBufferedTaste(ctx, user, req, profile)
	if err != nil || buffered.Track != nil {
		return buffered, err
	}
	if req.Page >= tasteSearchPages {
		return TasteResult{Notice: "再往下也没有更多单曲了。可以换个场景或平台。"}, nil
	}
	choices, notices, err := s.searchTasteChoices(ctx, req, profile, []string{req.Platform})
	if err != nil {
		return TasteResult{}, err
	}
	if len(choices) == 0 {
		return TasteResult{Notice: strings.Join(notices, " · ")}, nil
	}
	key := tasteBufferKey{user: user, platform: req.Platform, filter: req.Filter}
	s.tasteBuffer.add(key, choices[1:])
	return choices[0].result(notices), nil
}

// WarmTaste prepares the next songs after Telegram successfully shows a card.
// Automatic cards warm both catalogs; pinned cards only warm their catalog.
func (s *Service) WarmTaste(user int64, req TasteRequest, shown Track) {
	platforms := []string{req.Platform}
	if req.AutoPlatform {
		other := "qq"
		if req.Platform == other {
			other = "netease"
		}
		platforms = append(platforms, other)
	}
	for _, platform := range platforms {
		next := req
		if platform != req.Platform {
			next.Platform, next.Page = platform, 0
		}
		s.warmTasteBuffer(user, next, shown)
	}
}

func (s *Service) warmTasteBuffer(user int64, req TasteRequest, shown Track) {
	if (req.Platform != "qq" && req.Platform != "netease") || (s.SlowNetease && req.Platform == "netease") || req.Page >= tasteSearchPages || user <= 0 || strings.TrimSpace(req.SeedArtist) != "" {
		return
	}
	pool := &s.tasteBuffer
	pool.mu.Lock()
	defer pool.mu.Unlock()
	key := tasteBufferKey{user: user, platform: req.Platform, filter: req.Filter}
	now := time.Now()
	stock := pool.stockLocked(key, now, true)
	if stock == nil || stock.refilling || len(stock.choices) > tasteBufferLow || now.Before(stock.retryAfter) {
		return
	}
	select {
	case pool.queueLocked() <- tasteBufferRefill{key: key, request: req, shown: shown}:
		stock.refilling = true
	default:
	}
}

func (p *tasteBuffer) queueLocked() chan tasteBufferRefill {
	if p.refills == nil {
		p.refills = make(chan tasteBufferRefill, 8)
	}
	return p.refills
}

func (s *Service) runTasteBufferRefills(ctx context.Context) {
	pool := &s.tasteBuffer
	pool.mu.Lock()
	queue := pool.queueLocked()
	pool.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case refill := <-queue:
			if ctx.Err() != nil {
				return
			}
			s.refillTasteBuffer(ctx, refill)
		}
	}
}

func (s *Service) refillTasteBuffer(ctx context.Context, refill tasteBufferRefill) {
	pool, key := &s.tasteBuffer, refill.key
	var choices []tasteChoice
	defer func() {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		now := time.Now()
		if ctx.Err() == nil {
			pool.addLocked(key, now, choices)
		}
		stock := pool.stock[key]
		stock.refilling = false
		stock.retryAfter = now.Add(tasteBufferRefillCooldown)
	}()

	if s.Authorized != nil && !s.Authorized(key.user, key.user) {
		return
	}
	query, cancel := context.WithTimeout(ctx, tasteBufferRefillTimeout)
	defer cancel()
	profile, err := s.loadTasteProfile(query, key.user)
	if err != nil {
		return
	}
	// Treat the visible song and remaining stock as known while filling so
	// they don't occupy shortlist slots or return with a different ID.
	for _, choice := range pool.list(key) {
		track := choice.track
		title := ownershipTitle(track.Title)
		profile.known[title] = append(profile.known[title], track)
	}
	title := ownershipTitle(refill.shown.Title)
	profile.known[title] = append(profile.known[title], refill.shown)
	choices, _, _ = s.searchTasteChoices(query, refill.request, profile, []string{key.platform})
}
