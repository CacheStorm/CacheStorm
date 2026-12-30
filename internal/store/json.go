package store

import (
	"errors"
	"sync"
)

// JSONValue is a JSON document, RedisJSON's ReJSON-RL type.
type JSONValue struct {
	mu   sync.RWMutex
	Root *JNode
	// size is the size of Root once it was counted. Lock forgets it, and
	// keeps it in was for a writer that tells what its changes add.
	size sizeCounter
	was  int64
}

// ErrJSONIndexRange is JSON.SET's error for an index past an array's end.
var ErrJSONIndexRange = errors.New("ERR array index out of range")

func (v *JSONValue) Lock() {
	v.mu.Lock()
	v.was = v.size.v.Swap(0)
}

// TrackSize is called by a writer, before it changes anything, that calls
// Resized for all it changes, so that the document need not be counted again.
func (v *JSONValue) TrackSize() {
	if v.was != 0 {
		v.size.v.Store(v.was)
		v.was = 0
	}
}

// Resized tells that a change made the document larger by delta. It does
// nothing in a write without TrackSize.
func (v *JSONValue) Resized(delta int64) { v.size.add(delta) }

// SetRoot replaces the whole document, whose size is known again then. The
// caller holds the lock.
func (v *JSONValue) SetRoot(n *JNode) {
	v.Root, v.was = n, 0
	v.size.set(n.HeapSize())
}

func (v *JSONValue) Unlock()  { v.mu.Unlock() }
func (v *JSONValue) RLock()   { v.mu.RLock() }
func (v *JSONValue) RUnlock() { v.mu.RUnlock() }

// ParseJSONValue parses a stored document, with no recursion limit.
func ParseJSONValue(data []byte) (*JSONValue, error) {
	root, err := ParseJSONUnlimited(viewOf(data))
	if err != nil {
		return nil, err
	}
	return &JSONValue{Root: root}, nil
}

// MustParseJSONValue parses a document known to be valid.
func MustParseJSONValue(data string) *JSONValue {
	v, err := ParseJSONValue([]byte(data))
	if err != nil {
		panic(err)
	}
	return v
}

// Bytes returns the document serialized.
func (v *JSONValue) Bytes() []byte {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return AppendJSON(nil, v.Root)
}

func (v *JSONValue) Type() DataType { return DataTypeJSON }

func (v *JSONValue) SizeOf() int64 {
	if n, ok := v.size.load(); ok {
		return n
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	n := v.Root.HeapSize()
	v.size.set(n)
	return n
}

func (v *JSONValue) String() string { return string(v.Bytes()) }

func (v *JSONValue) Clone() Value {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return &JSONValue{Root: v.Root.Clone()}
}
