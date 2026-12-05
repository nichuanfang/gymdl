package discovery

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func TestRecommendTasteSeedUsesOnlyThatArtist(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	favorite := testTrack("1", "旧收藏", "歌手甲")
	if _, _, err := store.Apply(ctx, 1, 1, snapshot("qq-account", favorite), true); err != nil {
		t.Fatal(err)
	}
	var artists []string
	var artistsMu sync.Mutex
	svc := &Service{Store: store, Library: stubLibrary{}, Taste: &TasteSources{
		Similar: func(context.Context, string) ([]string, error) { return []string{"相近艺人"}, nil },
		SearchPage: func(_ context.Context, platform, artist string, _ int) ([]Track, error) {
			artistsMu.Lock()
			artists = append(artists, artist)
			artistsMu.Unlock()
			if artist != "周杰伦" && artist != "相近艺人" {
				t.Fatalf("searched %s instead of the library seed", artist)
			}
			if artist != "周杰伦" {
				return nil, nil
			}
			return []Track{tasteTestTrack(platform, "seed-hit", "新歌", artist)}, nil
		},
	}}
	got, err := svc.RecommendTaste(ctx, 1, TasteRequest{Platform: "qq", SeedTitle: "晴天", SeedArtist: "周杰伦"})
	if err != nil || got.Track == nil || got.Track.ID != "seed-hit" || !strings.HasPrefix(got.Reason, "根据曲库里的《晴天》") {
		t.Fatalf("seeded recommendation = %+v %v artists=%v", got, err, artists)
	}
	if !containsString(artists, "周杰伦") || containsString(artists, "歌手甲") {
		t.Fatalf("artists = %v", artists)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
