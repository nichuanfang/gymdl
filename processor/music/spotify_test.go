package music

import (
	"context"
	"errors"
	"testing"
)

func TestSpotifyWorkflowFailsExplicitlyWithoutPanicking(t *testing.T) {
	p := &SpotifyProcessor{}
	songs, err := RunWorkflow(context.Background(), p, "https://open.spotify.com/track/example", nil)
	if !errors.Is(err, ErrSpotifyUnsupported) || len(songs) != 0 {
		t.Fatalf("unsupported Spotify workflow = %v, %v", songs, err)
	}
	if p.DownloadCommand("") != nil || p.NeedRemoveDRM() || len(p.EncryptedExts()) != 0 || len(p.DecryptedExts()) != 0 {
		t.Fatal("unsupported Spotify processor exposed runnable operations")
	}
	for _, run := range []func() error{p.BeforeTidy, p.DRMRemove, p.TidyMusic} {
		if !errors.Is(run(), ErrSpotifyUnsupported) {
			t.Fatal("unsupported Spotify operation did not fail explicitly")
		}
	}
}
