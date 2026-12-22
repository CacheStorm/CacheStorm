package store

import (
	"errors"
	"math"
	"math/bits"
	"sync"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/vectorset"
)

// ErrModuleNoCopy is COPY's error for a value of a module type that, as in
// Redis, cannot be copied.
var ErrModuleNoCopy = errors.New("ERR not supported for this module key")

// MaxVectorDim is the largest vector dimension Redis accepts.
const MaxVectorDim = 1 << 16

// vectorSetUIDs numbers the vector sets of this process, as Redis's
// vset-uid does from 0.
var vectorSetUIDs atomic.Uint64

// VectorElem is the value each graph node carries: the element and its JSON
// attributes, nil when it has none.
type VectorElem struct {
	Name string
	Attr []byte
}

// VectorSetValue is a vector set: an HNSW graph of the elements' vectors,
// the element-to-node map, and the projection matrix of a set made with
// REDUCE. Readers hold mu for reading, so searches run concurrently;
// changes hold it for writing.
type VectorSetValue struct {
	mu         sync.RWMutex
	Index      *vectorset.Index
	Elems      map[string]*vectorset.Node
	Proj       []float32
	ProjInput  uint32
	NumAttribs uint64
	UID        uint64
}

// NewVectorSet creates an empty vector set of vectors of dim components.
func NewVectorSet(dim uint32, quant vectorset.Quant, m uint32) *VectorSetValue {
	return &VectorSetValue{
		Index: vectorset.New(dim, quant, m),
		Elems: map[string]*vectorset.Node{},
		UID:   vectorSetUIDs.Add(1) - 1,
	}
}

func (v *VectorSetValue) Lock()    { v.mu.Lock() }
func (v *VectorSetValue) Unlock()  { v.mu.Unlock() }
func (v *VectorSetValue) RLock()   { v.mu.RLock() }
func (v *VectorSetValue) RUnlock() { v.mu.RUnlock() }

func (v *VectorSetValue) Type() DataType { return DataTypeVectorSet }
func (v *VectorSetValue) String() string { return "vectorset" }

// NoCopy marks a value COPY refuses, as Redis does for a module type with
// no copy callback.
func (v *VectorSetValue) NoCopy() {}

func (v *VectorSetValue) SizeOf() int64 {
	v.mu.RLock()
	defer v.mu.RUnlock()
	size := int64(96) + v.Index.MemUsage() + int64(len(v.Proj))*4
	for name, n := range v.Elems {
		size += int64(len(name))*2 + 64
		if e, ok := n.Value.(*VectorElem); ok {
			size += int64(len(e.Attr))
		}
	}
	return size
}

// Clone copies the set, keeping the graph.
func (v *VectorSetValue) Clone() Value {
	v.mu.RLock()
	defer v.mu.RUnlock()
	c := &VectorSetValue{
		Elems:      make(map[string]*vectorset.Node, len(v.Elems)),
		Proj:       append([]float32(nil), v.Proj...),
		ProjInput:  v.ProjInput,
		NumAttribs: v.NumAttribs,
		UID:        vectorSetUIDs.Add(1) - 1,
	}
	c.Index = v.Index.Clone(func(n *vectorset.Node) any {
		e := *n.Value.(*VectorElem)
		return &e
	})
	for _, n := range c.Index.Nodes() {
		c.Elems[n.Value.(*VectorElem).Name] = n
	}
	return c
}

// Project applies the set's projection matrix to an input vector.
func (v *VectorSetValue) Project(in []float32) []float32 {
	out := make([]float32, v.Index.Dim())
	for i := range out {
		row := v.Proj[i*len(in):][:len(in)]
		for j, x := range in {
			out[i] += float32(row[j] * x)
		}
	}
	return out
}

// ProjectionMatrix returns the matrix REDUCE projects vectors of input
// components to output ones with, row by row: the top left corner of the
// Walsh-Hadamard matrix, whose sign at (i, j) is the parity of i&j, scaled to
// keep lengths. It needs no seed, so every server computes the same one, the
// one Redis uses.
func ProjectionMatrix(input, output uint32) []float32 {
	m := make([]float32, 0, int(input)*int(output))
	scale := float32(1 / math.Sqrt(float64(input)))
	signs := [2]float32{scale, -scale}
	for i := range output {
		for j := range input {
			m = append(m, signs[bits.OnesCount32(i&j)&1])
		}
	}
	return m
}

// Insert adds the element with vector vec (already projected), or, if it
// exists, reinserts it with the new vector. attr nil leaves an existing element's attributes as they are; an
// empty attr removes them. It reports whether the element is new.
func (v *VectorSetValue) Insert(name string, vec []float32, attr []byte, ef int) bool {
	if n, ok := v.Elems[name]; ok {
		e := n.Value.(*VectorElem)
		v.Index.Delete(n)
		v.Elems[name] = v.Index.Insert(vec, e, ef)
		if attr != nil {
			v.setAttr(e, attr)
		}
		return false
	}
	// A new element keeps even an empty SETATTR, as Redis does.
	e := &VectorElem{Name: name}
	if attr != nil {
		e.Attr = append([]byte{}, attr...)
		v.NumAttribs++
	}
	v.Elems[name] = v.Index.Insert(vec, e, ef)
	return true
}

// SetAttr sets an element's attributes, removing them when attr is empty.
func (v *VectorSetValue) SetAttr(name string, attr []byte) bool {
	n, ok := v.Elems[name]
	if !ok {
		return false
	}
	v.setAttr(n.Value.(*VectorElem), attr)
	return true
}

func (v *VectorSetValue) setAttr(e *VectorElem, attr []byte) {
	if e.Attr != nil {
		v.NumAttribs--
	}
	e.Attr = nil
	if len(attr) > 0 {
		e.Attr = append([]byte(nil), attr...)
		v.NumAttribs++
	}
}

// Remove deletes an element and reports whether it was there.
func (v *VectorSetValue) Remove(name string) bool {
	n, ok := v.Elems[name]
	if !ok {
		return false
	}
	if n.Value.(*VectorElem).Attr != nil {
		v.NumAttribs--
	}
	delete(v.Elems, name)
	v.Index.Delete(n)
	return true
}

// Len is the number of elements.
func (v *VectorSetValue) Len() int {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return len(v.Elems)
}
