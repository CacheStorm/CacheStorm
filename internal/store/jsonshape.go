package store

import (
	"hash/maphash"
	"slices"
	"sync/atomic"
)

// The documents of a collection of keys mostly have the same few objects, and
// share the lists of their keys, which do not change. jsonShapes has the lists
// met lately: one gets in the second time it is met, so that objects used as
// maps, each with keys of its own, leave nothing there.
type jsonShape struct {
	keys []string
	// plain is set when all keys are in a text as they are.
	plain bool
	// small is set for a list worth keeping for other documents.
	small bool
}

const (
	jsonShapeSlots   = 4096
	jsonShapeMaxKeys = 64
	jsonShapeMaxText = 1024
)

var jsonShapes [jsonShapeSlots]struct {
	seen  atomic.Uint64
	shape atomic.Pointer[jsonShape]
}

// shape returns the keys called names as a list to keep, and whether that is
// others' too.
func (p *jsonParser) shape(names []string) (s jsonShape, shared bool) {
	hash, text := uint64(len(names)), 0
	for _, k := range names {
		hash = hash*0x9E3779B97F4A7C15 ^ maphash.String(keySeed, k)
		text += len(k)
	}
	slot := &jsonShapes[hash%jsonShapeSlots]
	if kept := slot.shape.Load(); kept != nil && slices.Equal(kept.keys, names) {
		return *kept, true
	}
	s = jsonShape{keys: make([]string, len(names)), plain: true}
	for i, k := range names {
		s.keys[i] = p.key(k)
		s.plain = s.plain && jsonPlain(k, 0) == len(k)
	}
	s.small = len(names) > 0 && len(names) <= jsonShapeMaxKeys && text <= jsonShapeMaxText
	if !s.small {
		return s, false
	}
	if slot.seen.Swap(hash) == hash {
		slot.shape.Store(&s)
	}
	return s, false
}
