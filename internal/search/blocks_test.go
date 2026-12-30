package search

import (
	"math/rand"
	"testing"
)

func TestBlocksKeepTheirPlaces(t *testing.T) {
	idx := &Index{Fields: []Field{{Name: "g", Type: FieldTag}}}
	docs := make([]*Document, 0, 2500)
	cache := &docCache{}
	cache.reset()
	for i := range 2500 {
		d := &Document{id: int64(i) - 5, fields: []docField{{strs: []string{"a", "b", "a"}}}}
		docs = append(docs, d)
		cache.addBlocks(idx, d)
	}
	if got := cache.blockTotal(); got != 6 {
		t.Fatalf("%d blocks of 2500 documents under two values, want 6", got)
	}
	for _, d := range docs[1000:1999] {
		cache.removeBlocks(idx, d)
	}
	if got := cache.blockTotal(); got != 6 {
		t.Errorf("%d blocks with one document left in the middle ones, want 6", got)
	}
	cache.removeBlocks(idx, docs[1999])
	if got := cache.blockTotal(); got != 4 {
		t.Errorf("%d blocks without the middle ones, want 4", got)
	}
	rest := append(append([]*Document(nil), docs[:1000]...), docs[2000:]...)
	rand.New(rand.NewSource(1)).Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
	for _, d := range rest {
		cache.removeBlocks(idx, d)
	}
	if len(cache.blocks.tags) != 0 {
		t.Errorf("%d lists left without documents", len(cache.blocks.tags))
	}
}
