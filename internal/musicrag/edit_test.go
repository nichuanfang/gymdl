package musicrag

import (
	"context"
	"errors"
	"testing"
)

func TestEmbedConfirmedNeverClassifiesIncompleteMeta(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.Enqueue(ctx, Song{MusicID: "song", Title: "晴天", Artist: "周杰伦", URL: "keep", Status: StatusReady}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveFields(ctx, Song{MusicID: "song", Title: "晴天", Artist: "周杰伦", Genre: "爵士"}); err != nil {
		t.Fatal(err)
	}
	embed := &countingEmbed{}
	vectors := &countingVectors{}
	err := EmbedConfirmed(ctx, store, embed, vectors, Song{MusicID: "song", Title: "晴天", Artist: "周杰伦", Genre: "爵士"})
	if !errors.Is(err, ErrMetaIncomplete) || embed.calls != 0 || vectors.deletes != 0 {
		t.Fatalf("incomplete meta was embedded: err=%v calls=%d deletes=%d", err, embed.calls, vectors.deletes)
	}
	row, ok, err := store.Get(ctx, "song")
	if err != nil || !ok || row.URL != "keep" || row.Status != StatusReady || row.Genre != "爵士" {
		t.Fatalf("row changed without an embedding: %#v ok=%v err=%v", row, ok, err)
	}
}

func TestSaveFieldsKeepsStatusAndOtherRows(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.Enqueue(ctx, Song{MusicID: "keep", Title: "旧", Status: StatusReady, URL: "url"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveFields(ctx, Song{MusicID: "keep", Title: "新", Artist: "甲", Genre: "爵士", Mood: "晴", Language: "国语", Description: "一段完整的介绍，用来确认状态和地址没有被覆盖掉。"}); err != nil {
		t.Fatal(err)
	}
	row, _, err := store.Get(ctx, "keep")
	if err != nil || row.Title != "新" || row.Status != StatusReady || row.URL != "url" {
		t.Fatalf("overlay = %#v err=%v", row, err)
	}
}

type countingEmbed struct{ calls int }

func (c *countingEmbed) Embed(context.Context, string) ([]float32, error) {
	c.calls++
	return []float32{1}, nil
}

type countingVectors struct{ deletes int }

func (c *countingVectors) Delete(context.Context, string) error {
	c.deletes++
	return nil
}

func (c *countingVectors) Upsert(context.Context, string, []float32, map[string]string) error {
	return nil
}
