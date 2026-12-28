package store

import (
	"math"
	"slices"
	"strings"
	"unsafe"
)

// JNode is one JSON value. It is Kind and what that kind needs: a number in
// bits, a string or an array by its address with the length in bits, or an
// object by the address of its jsonMembers. Of the methods that read a value
// each returns the zero value for a node of another kind.
type JNode struct {
	Kind JKind
	yes  bool
	// sharedKeys is set while an object's list of keys is another's too, which
	// then answers for its size.
	sharedKeys bool
	bits       uint64
	at         unsafe.Pointer
}

// jsonMembers are an object's members in the order they were added. A list of
// keys can be shared by several objects, so what is in it does not change: a
// key is added past the end of a list without room, which copies it, and taken
// out of a copy.
type jsonMembers struct {
	keys []string
	vals []*JNode
}

func NewJBool(b bool) *JNode     { return &JNode{Kind: JBool, yes: b} }
func NewJInt(i int64) *JNode     { return &JNode{Kind: JInt, bits: uint64(i)} }
func NewJUint(u uint64) *JNode   { return &JNode{Kind: JUint, bits: u} }
func NewJFloat(f float64) *JNode { return &JNode{Kind: JFloat, bits: math.Float64bits(f)} }

func NewJString(s string) *JNode {
	return &JNode{Kind: JString, bits: uint64(len(s)), at: unsafe.Pointer(unsafe.StringData(s))}
}

// jsonText is a string's node with the string behind it.
type jsonText[T any] struct {
	JNode
	text T
}

// newJText returns a string node of a copy of s, a short one in the same
// allocation as the node.
func newJText(s string) *JNode {
	var n *JNode
	var text []byte
	switch (len(s) + 7) / 8 {
	case 0:
		return &JNode{Kind: JString}
	case 1:
		t := &jsonText[[8]byte]{}
		n, text = &t.JNode, t.text[:]
	case 2, 3:
		t := &jsonText[[24]byte]{}
		n, text = &t.JNode, t.text[:]
	case 4, 5:
		t := &jsonText[[40]byte]{}
		n, text = &t.JNode, t.text[:]
	default:
		return NewJString(strings.Clone(s))
	}
	copy(text, s)
	n.Kind, n.bits, n.at = JString, uint64(len(s)), unsafe.Pointer(unsafe.SliceData(text))
	return n
}

// NewJArray returns an array of nodes, which it keeps.
func NewJArray(nodes []*JNode) *JNode {
	n := &JNode{Kind: JArray}
	n.SetArr(nodes)
	return n
}

// NewJObject returns an object of members with different keys, whose lists it
// keeps.
func NewJObject(keys []string, vals []*JNode) *JNode {
	o := &struct {
		JNode
		m jsonMembers
	}{JNode{Kind: JObject}, jsonMembers{keys, vals}}
	o.at = unsafe.Pointer(&o.m)
	return &o.JNode
}

func (n *JNode) Bool() bool { return n.yes }

func (n *JNode) Int() int64 {
	if n.Kind != JInt {
		return 0
	}
	return int64(n.bits)
}

// Uint is the value of a JUint.
func (n *JNode) Uint() uint64 {
	if n.Kind != JUint {
		return 0
	}
	return n.bits
}

// Float is the value of a JFloat; Number is that of any number.
func (n *JNode) Float() float64 {
	if n.Kind != JFloat {
		return 0
	}
	return math.Float64frombits(n.bits)
}

func (n *JNode) Str() string {
	if n.Kind != JString {
		return ""
	}
	return unsafe.String((*byte)(n.at), int(n.bits))
}

const jsonArrBits = 32

// Arr is the list of an array's elements itself: an element put into it is put
// into the array.
func (n *JNode) Arr() []*JNode {
	if n.Kind != JArray || n.at == nil {
		return nil
	}
	return unsafe.Slice((**JNode)(n.at), n.bits>>jsonArrBits)[:n.bits&(1<<jsonArrBits-1)]
}

func (n *JNode) members() *jsonMembers {
	if n.Kind != JObject || n.at == nil {
		return nil
	}
	return (*jsonMembers)(n.at)
}

// Keys are an object's keys. The list must not be changed.
func (n *JNode) Keys() []string {
	if m := n.members(); m != nil {
		return m.keys
	}
	return nil
}

// Vals are the values of an object's keys.
func (n *JNode) Vals() []*JNode {
	if m := n.members(); m != nil {
		return m.vals
	}
	return nil
}

func (n *JNode) SetBool(b bool)     { n.yes = b }
func (n *JNode) SetFloat(f float64) { n.bits = math.Float64bits(f) }
func (n *JNode) SetStr(s string)    { *n = *NewJString(s) }

// SetArr makes nodes the elements of an array.
func (n *JNode) SetArr(nodes []*JNode) {
	if uint64(cap(nodes)) >= 1<<jsonArrBits {
		nodes = slices.Clip(nodes)
	}
	n.at = unsafe.Pointer(unsafe.SliceData(nodes))
	n.bits = uint64(cap(nodes))<<jsonArrBits | uint64(len(nodes))
}

// ClearMembers takes all members out of an object.
func (n *JNode) ClearMembers() { *n = JNode{Kind: JObject} }

// Index returns the position of key in an object, or -1.
func (n *JNode) Index(key string) int { return slices.Index(n.Keys(), key) }

// Get returns the value of key in an object, or nil.
func (n *JNode) Get(key string) *JNode {
	if i := n.Index(key); i >= 0 {
		return n.Vals()[i]
	}
	return nil
}

// Put sets key in an object. A new key goes to the end.
func (n *JNode) Put(key string, v *JNode) {
	if i := n.Index(key); i >= 0 {
		n.Vals()[i] = v
		return
	}
	n.add(key, v)
}

// add is Put for a key that is not there.
func (n *JNode) add(key string, v *JNode) {
	m := n.members()
	if m == nil {
		m = &jsonMembers{}
		n.at = unsafe.Pointer(m)
	}
	m.keys = append(m.keys, key)
	m.vals = append(m.vals, v)
	n.sharedKeys = false
}

// Remove takes key out of an object and reports whether it was there. The
// last key takes its place.
func (n *JNode) Remove(key string) bool {
	i := n.Index(key)
	if i < 0 {
		return false
	}
	m := n.members()
	last := len(m.keys) - 1
	keys := slices.Clone(m.keys[:last])
	if i < last {
		keys[i], m.vals[i] = m.keys[last], m.vals[last]
	}
	m.vals[last] = nil
	m.keys, m.vals = keys, m.vals[:last]
	n.sharedKeys = false
	return true
}

// JObjectBuilder collects the members of an object. A repeated key replaces
// the value and keeps its place.
type JObjectBuilder struct {
	n  *JNode
	at map[string]int // where each key is, once there are many
}

const jsonBuilderScan = 16

func NewJObjectBuilder(size int) *JObjectBuilder {
	return &JObjectBuilder{n: NewJObject(make([]string, 0, size), make([]*JNode, 0, size))}
}

func (b *JObjectBuilder) Put(key string, v *JNode) {
	if b.at == nil {
		keys := b.n.Keys()
		if len(keys) < jsonBuilderScan {
			b.n.Put(key, v)
			return
		}
		b.at = make(map[string]int, 2*len(keys))
		for i, k := range keys {
			b.at[k] = i
		}
	}
	if i, ok := b.at[key]; ok {
		b.n.Vals()[i] = v
		return
	}
	b.at[key] = len(b.at)
	b.n.add(key, v)
}

func (b *JObjectBuilder) Node() *JNode { return b.n }

// Clone returns a copy that shares nothing that can change.
func (n *JNode) Clone() *JNode {
	switch n.Kind {
	case JString:
		return newJText(n.Str())
	case JArray:
		return NewJArray(cloneJNodes(n.Arr()))
	case JObject:
		if m := n.members(); m != nil {
			c := NewJObject(slices.Clip(m.keys), cloneJNodes(m.vals))
			c.sharedKeys = true
			return c
		}
	}
	c := *n
	return &c
}

func cloneJNodes(nodes []*JNode) []*JNode {
	if nodes == nil {
		return nil
	}
	out := make([]*JNode, len(nodes))
	for i, n := range nodes {
		out[i] = n.Clone()
	}
	return out
}

// HeapSize is about what n takes here, with all that is in it.
func (n *JNode) HeapSize() int64 {
	size := n.OwnSize()
	for _, v := range n.Arr() {
		size += v.HeapSize()
	}
	for _, v := range n.Vals() {
		size += v.HeapSize()
	}
	return size
}

// OwnSize is HeapSize without the elements or values in n.
func (n *JNode) OwnSize() int64 {
	const node, pointer, text = int64(unsafe.Sizeof(*n)), int64(unsafe.Sizeof(n)), int64(unsafe.Sizeof(""))
	switch n.Kind {
	case JString:
		return node + int64(n.bits)
	case JArray:
		return node + pointer*int64(cap(n.Arr()))
	case JObject:
		m := n.members()
		if m == nil {
			return node
		}
		size := node + int64(unsafe.Sizeof(*m)) + pointer*int64(cap(m.vals))
		if !n.sharedKeys {
			size += text * int64(cap(m.keys))
			for _, k := range m.keys {
				size += int64(len(k))
			}
		}
		return size
	}
	return node
}
