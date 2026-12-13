package musicrag

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/internal/musicinfo"
)

type evidenceEmbed struct {
	calls  int
	fail   bool
	before func()
}

func (e *evidenceEmbed) Embed(context.Context, string) ([]float32, error) {
	e.calls++
	if e.before != nil {
		e.before()
	}
	if e.fail {
		return nil, errors.New("provider secret URL")
	}
	return []float32{1, 2}, nil
}

type evidenceVectors struct {
	calls, deletes int
	fail           bool
	meta           map[string]string
}

func (v *evidenceVectors) Upsert(_ context.Context, _ string, _ []float32, meta map[string]string) error {
	v.calls++
	if v.fail {
		return errors.New("secret")
	}
	v.meta = meta
	return nil
}
func (v *evidenceVectors) Delete(context.Context, string) error { v.deletes++; return nil }
func lookupEvidence(_ context.Context, s Song) ([]musicinfo.Source, error) {
	return []musicinfo.Source{{ID: "1", URL: "https://example.org/song", Text: s.Title + " " + s.Artist + "，钢琴独奏，纯音乐，180 BPM。"}}, nil
}
func extractEvidence(_ context.Context, _ Song, _ []musicinfo.Source) ([]musicinfo.Fact, error) {
	return []musicinfo.Fact{{Field: "instruments", Value: "钢琴", SourceID: "1", Quote: "钢琴独奏，纯音乐"}, {Field: "vocals", Value: "instrumental", SourceID: "1", Quote: "钢琴独奏，纯音乐"}}, nil
}

func TestEnrichmentBatchPersistsProgressAndNeverRewritesLegacy(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	for _, id := range []string{"a", "b", "c"} {
		if err := s.Enqueue(ctx, Song{MusicID: id, Title: "夜色", Artist: "甲", Genre: "旧流派", Description: "旧描述", Status: StatusReady}); err != nil {
			t.Fatal(err)
		}
	}
	e := &evidenceEmbed{}
	v := &evidenceVectors{}
	stats, err := EnrichPending(ctx, s, lookupEvidence, extractEvidence, e, v, 2)
	if err != nil || stats.Attempted != 2 || stats.Enriched != 2 || e.calls != 2 {
		t.Fatalf("%+v %v calls=%d", stats, err, e.calls)
	}
	stats, err = EnrichPending(ctx, s, lookupEvidence, extractEvidence, e, v, 2)
	if err != nil || stats.Attempted != 1 || e.calls != 3 {
		t.Fatalf("progress lost: %+v %v", stats, err)
	}
	song, _, _ := s.Get(ctx, "a")
	if song.Genre != "旧流派" || song.Description != "旧描述" {
		t.Fatal(song)
	}
	if strings.Contains(v.meta["text"], "https://") || strings.Contains(v.meta["verified_fields"], "https://") {
		t.Fatal("source leaked into vector")
	}
	if v.deletes != 0 {
		t.Fatal("deleted active vector")
	}
}

func TestEnrichmentFailureRetainsOldStatusAndReusesStagedEvidence(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	song := Song{MusicID: "a", Title: "夜色", Artist: "甲", Status: StatusReady}
	if err := s.Enqueue(ctx, song); err != nil {
		t.Fatal(err)
	}
	e := &evidenceEmbed{fail: true}
	v := &evidenceVectors{}
	lookups := 0
	lookup := func(ctx context.Context, s Song) ([]musicinfo.Source, error) {
		lookups++
		return lookupEvidence(ctx, s)
	}
	stats, err := EnrichPending(ctx, s, lookup, extractEvidence, e, v, 1)
	if err != nil || stats.Failed != 1 || v.calls != 0 {
		t.Fatalf("%+v %v", stats, err)
	}
	row, _, _ := s.Get(ctx, "a")
	if row.Status != StatusReady {
		t.Fatal("old ready state lost")
	}
	stats, err = EnrichPending(ctx, s, lookup, extractEvidence, e, v, 1)
	if err != nil || stats.Attempted != 0 {
		t.Fatalf("backoff ignored: %+v %v", stats, err)
	}
	if _, err := s.db.Exec(`UPDATE music_rag_enrichment SET next_run=0`); err != nil {
		t.Fatal(err)
	}
	e.fail = false
	stats, err = EnrichPending(ctx, s, lookup, extractEvidence, e, v, 1)
	if err != nil || stats.Enriched != 1 || lookups != 1 || v.deletes != 0 {
		t.Fatalf("staged facts not reused: %+v err=%v lookups=%d", stats, err, lookups)
	}
}

func TestEnrichmentNoEvidencePreservesExistingAndIndexesOnlyLiteralNewMetadata(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	for _, song := range []Song{{MusicID: "old", Title: "旧", Artist: "甲", Status: StatusReady}, {MusicID: "new", Title: "新", Artist: "乙", Status: StatusPending}} {
		if err := s.Enqueue(ctx, song); err != nil {
			t.Fatal(err)
		}
	}
	e := &evidenceEmbed{}
	v := &evidenceVectors{}
	stats, err := EnrichPending(ctx, s, func(context.Context, Song) ([]musicinfo.Source, error) { return nil, nil }, func(context.Context, Song, []musicinfo.Source) ([]musicinfo.Fact, error) {
		t.Fatal("called model without evidence")
		return nil, nil
	}, e, v, 20)
	if err != nil || stats.Unverified != 2 || e.calls != 1 {
		t.Fatalf("%+v %v calls=%d", stats, err, e.calls)
	}
	if strings.Contains(v.meta["text"], "钢琴") || v.meta["provenance"] != "legacy_unverified" {
		t.Fatal(v.meta)
	}
	jobs, err := s.enrichmentJobs(ctx, 20, time.Now())
	if err != nil || len(jobs) != 0 {
		t.Fatalf("negative cache missing: %d %v", len(jobs), err)
	}
}

func TestEnrichmentChannelOutageStopsRound(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	for _, id := range []string{"a", "b"} {
		_ = s.Enqueue(ctx, Song{MusicID: id, Title: id, Artist: "甲", Status: StatusReady})
	}
	calls := 0
	stats, err := EnrichPending(ctx, s, func(context.Context, Song) ([]musicinfo.Source, error) { calls++; return nil, ErrEvidenceUnavailable }, extractEvidence, &evidenceEmbed{}, &evidenceVectors{}, 20)
	if !errors.Is(err, ErrEvidenceUnavailable) || calls != 1 || stats.Attempted != 1 {
		t.Fatalf("%+v %v calls=%d", stats, err, calls)
	}
}

func TestManualEditDuringEmbeddingInvalidatesPublication(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	_ = s.Enqueue(ctx, Song{MusicID: "a", Title: "夜色", Artist: "甲", Status: StatusReady})
	e := &evidenceEmbed{before: func() {
		song, _, err := s.Get(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}
		song.Mood = "人工听感"
		if err := s.SaveFields(ctx, song); err != nil {
			t.Fatal(err)
		}
	}}
	v := &evidenceVectors{}
	stats, err := EnrichPending(ctx, s, lookupEvidence, extractEvidence, e, v, 1)
	if err != nil || stats.Failed != 1 || v.calls != 0 {
		t.Fatalf("stale vector published: %+v %v calls=%d", stats, err, v.calls)
	}
	song, _, _ := s.Get(ctx, "a")
	if song.Mood != "人工听感" {
		t.Fatal(song)
	}
}

func TestEnrichmentProtectsExplicitEmptyHumanField(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	_ = s.Enqueue(ctx, Song{MusicID: "a", Title: "夜色", Artist: "甲", Status: StatusReady})
	if err := s.LockFields(ctx, "a", []string{"language"}); err != nil {
		t.Fatal(err)
	}
	_, err := EnrichPending(ctx, s, lookupEvidence, extractEvidence, &evidenceEmbed{}, &evidenceVectors{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.RetrievalByIDs(ctx, []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rows["a"].Manual["language"]; !ok {
		t.Fatal("explicit empty field lock lost")
	}
	for _, f := range rows["a"].Evidence.Facts {
		if f.Field == "vocals" {
			t.Fatal("vocal inference overrode manual language")
		}
	}
}

func TestEnrichmentReadyUpsertFailureKeepsActivePayload(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	_ = s.Enqueue(ctx, Song{MusicID: "a", Title: "夜色", Artist: "甲", Status: StatusReady})
	e := &evidenceEmbed{}
	v := &evidenceVectors{}
	if _, err := EnrichPending(ctx, s, lookupEvidence, extractEvidence, e, v, 1); err != nil {
		t.Fatal(err)
	}
	before, _, _, _ := s.enrichment(ctx, "a")
	_ = s.LockFields(ctx, "a", []string{"mood"})
	v.fail = true
	stats, err := EnrichPending(ctx, s, lookupEvidence, func(ctx context.Context, song Song, sources []musicinfo.Source) ([]musicinfo.Fact, error) {
		facts, _ := extractEvidence(ctx, song, sources)
		return append(facts, musicinfo.Fact{Field: "bpm", Value: "180", Quote: "纯音乐，180 BPM", SourceID: "1"}), nil
	}, e, v, 1)
	if err != nil || stats.Failed != 1 {
		t.Fatalf("%+v %v", stats, err)
	}
	after, _, _, _ := s.enrichment(ctx, "a")
	if len(before.Facts) != len(after.Facts) || v.deletes != 0 {
		t.Fatalf("failed upsert published new overlay: before=%+v after=%+v", before, after)
	}
	row, _, _ := s.Get(ctx, "a")
	if row.Status != StatusReady {
		t.Fatal(row)
	}
}

func TestChangedIdentityInvalidatesOverlayAndPreservesHumanIdentity(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	song := Song{MusicID: "a", Title: "夜色", Artist: "甲", Status: StatusReady}
	_ = s.Enqueue(ctx, song)
	e := &evidenceEmbed{}
	v := &evidenceVectors{}
	if _, err := EnrichPending(ctx, s, lookupEvidence, extractEvidence, e, v, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SyncLibrary(ctx, s, []LibrarySong{{ID: "a", Title: "夜色 Live", Artist: "甲"}}); err != nil {
		t.Fatal(err)
	}
	row, _, _ := s.Get(ctx, "a")
	_, overlay, err := s.EffectiveSong(ctx, row)
	if err != nil || len(overlay.Facts) != 0 {
		t.Fatal("old edition evidence survived")
	}
	row.Title = "人工曲名"
	if err := s.SaveFields(ctx, row); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SyncLibrary(ctx, s, []LibrarySong{{ID: "a", Title: "夜色 Live", Artist: "甲"}}); err != nil {
		t.Fatal(err)
	}
	row, _, _ = s.Get(ctx, "a")
	if row.Title != "人工曲名" {
		t.Fatal(row)
	}
}

func TestEnrichmentDoesNotEmbedUnchangedEvidenceTwice(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	_ = s.Enqueue(ctx, Song{MusicID: "a", Title: "夜色", Artist: "甲", Status: StatusReady})
	e := &evidenceEmbed{}
	v := &evidenceVectors{}
	if _, err := EnrichPending(ctx, s, lookupEvidence, extractEvidence, e, v, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE music_rag_enrichment SET state='failed',next_run=0`); err != nil {
		t.Fatal(err)
	}
	stats, err := EnrichPending(ctx, s, lookupEvidence, extractEvidence, e, v, 1)
	if err != nil || stats.Enriched != 1 || stats.Embedded != 0 || e.calls != 1 {
		t.Fatalf("%+v %v calls=%d", stats, err, e.calls)
	}
}

func TestEnrichmentWorkerDoesNotOverlap(t *testing.T) {
	s := openTestStore(t)
	_ = s.Enqueue(t.Context(), Song{MusicID: "a", Title: "夜色", Artist: "甲", Status: StatusReady})
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := EnrichPending(context.Background(), s, func(ctx context.Context, song Song) ([]musicinfo.Source, error) {
			close(entered)
			<-release
			return nil, nil
		}, extractEvidence, &evidenceEmbed{}, &evidenceVectors{}, 1)
		done <- err
	}()
	<-entered
	stats, err := EnrichPending(t.Context(), s, lookupEvidence, extractEvidence, &evidenceEmbed{}, &evidenceVectors{}, 1)
	close(release)
	if workerErr := <-done; workerErr != nil {
		t.Fatal(workerErr)
	}
	if err != nil || stats.Attempted != 0 {
		t.Fatalf("overlap: %+v %v", stats, err)
	}
}

func TestEmbedConfirmedFailureKeepsReadyStatus(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	song := Song{MusicID: "a", Title: "夜色", Artist: "甲", Genre: "爵士", Mood: "安静", Language: "国语", Description: "旧描述", Status: StatusReady}
	if err := s.Enqueue(ctx, song); err != nil {
		t.Fatal(err)
	}
	v := &evidenceVectors{}
	if err := EmbedConfirmed(ctx, s, &evidenceEmbed{fail: true}, v, song); err == nil {
		t.Fatal("expected failure")
	}
	row, _, _ := s.Get(ctx, "a")
	if row.Status != StatusReady || row.Description != "旧描述" || v.deletes != 0 || v.calls != 0 {
		t.Fatalf("row=%+v vectors=%+v", row, v)
	}
}

func TestEnrichmentProgressSurvivesStoreReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.sqlite3")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if err := store.Enqueue(t.Context(), Song{MusicID: id, Title: "夜色", Artist: "甲", Status: StatusReady}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := EnrichPending(t.Context(), store, lookupEvidence, extractEvidence, &evidenceEmbed{}, &evidenceVectors{}, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	seen := ""
	stats, err := EnrichPending(t.Context(), store, func(ctx context.Context, song Song) ([]musicinfo.Source, error) {
		seen = song.MusicID
		return lookupEvidence(ctx, song)
	}, extractEvidence, &evidenceEmbed{}, &evidenceVectors{}, 20)
	if err != nil || stats.Attempted != 1 || seen != "b" {
		t.Fatalf("restart reprocessed completed work: %+v %v seen=%s", stats, err, seen)
	}
}

func TestEnrichmentRejectsEvidenceForWrongRecording(t *testing.T) {
	store := openTestStore(t)
	_ = store.Enqueue(t.Context(), Song{MusicID: "a", Title: "夜色 Live", Artist: "甲", Status: StatusReady})
	embed := &evidenceEmbed{}
	stats, err := EnrichPending(t.Context(), store, func(context.Context, Song) ([]musicinfo.Source, error) {
		return []musicinfo.Source{{ID: "1", URL: "https://example.org/studio", Text: "夜色 甲，钢琴独奏的纯音乐"}}, nil
	}, extractEvidence, embed, &evidenceVectors{}, 1)
	if err != nil || stats.Unverified != 1 || embed.calls != 0 {
		t.Fatalf("wrong recording accepted: %+v %v", stats, err)
	}
}

func TestEmbedConfirmedDoesNotMarkOverConcurrentEdit(t *testing.T) {
	store := openTestStore(t)
	ctx := t.Context()
	song := Song{MusicID: "a", Title: "夜色", Artist: "甲", Genre: "爵士", Mood: "安静", Language: "国语", Description: "原描述", Status: StatusReady}
	if err := store.Enqueue(ctx, song); err != nil {
		t.Fatal(err)
	}
	embed := &evidenceEmbed{before: func() {
		next := song
		next.Description = "新人工描述"
		if err := store.SaveFields(ctx, next); err != nil {
			t.Fatal(err)
		}
	}}
	vectors := &evidenceVectors{}
	if err := EmbedConfirmed(ctx, store, embed, vectors, song); err == nil {
		t.Fatal("stale generation accepted")
	}
	current, _, _ := store.Get(ctx, "a")
	if current.Description != "新人工描述" || current.Status != StatusReady || current.Error != "" || vectors.calls != 0 {
		t.Fatalf("concurrent edit overwritten: %+v", current)
	}
}
