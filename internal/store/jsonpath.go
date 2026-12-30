package store

import (
	"errors"
	"math"
	"strings"
	"sync"
)

// JSONPath is a parsed path. A path starting with "$" is JSONPath and
// selects any number of values; anything else is the legacy syntax, read as
// a JSONPath below the root, whose first match is the answer. Either may be
// a computed expression ("$.a + 1", "$.obj.keys()") instead of a path.
type JSONPath struct {
	Text   string
	Legacy bool
	// Projection reports a computed expression: Compute evaluates it, and
	// it selects nothing.
	Projection bool
	steps      []pathStep
	expr       termFunc
}

type stepKind uint8

const (
	stepKeys stepKind = iota
	stepIndexes
	stepSlice
	stepAll
	stepFilter
	// stepSelf selects the value itself; with deep, it and everything
	// below it.
	stepSelf
)

// pathStep is one selector of a path. With deep it applies to the value and
// to everything below it, parents before children.
type pathStep struct {
	kind    stepKind
	deep    bool
	keys    []string
	indexes []int
	slice   sliceStep
	test    testFunc
}

// key is the one object key the step names, if that is all it does.
func (s *pathStep) key() (string, bool) {
	if s.kind == stepKeys && len(s.keys) == 1 && !s.deep {
		return s.keys[0], true
	}
	return "", false
}

type sliceStep struct {
	from, to, by int
	hasTo        bool
}

func (s sliceStep) bounds(n int) (from, to int) {
	clamp := func(i int) int {
		if i < 0 {
			i += n
		}
		return min(max(i, 0), n)
	}
	from, to = clamp(s.from), n
	if s.hasTo {
		to = clamp(s.to)
	}
	return from, to
}

// ErrJSONProjection refuses a computed expression where a path is needed.
var ErrJSONProjection = errors.New("ERR computed/projection expressions are only supported by JSON.GET/JSON.MGET/JSON.RESP")

const jsonPathCacheSize = 1024

// jsonPathCache keeps parsed paths, which are immutable. When it is full it
// is emptied.
var jsonPathCache = struct {
	sync.RWMutex
	m map[string]*JSONPath
}{m: make(map[string]*JSONPath)}

// ParseJSONPath parses a path or a computed expression. A syntax error is a
// *JSONPathError.
func ParseJSONPath(s string) (*JSONPath, error) {
	jsonPathCache.RLock()
	p := jsonPathCache.m[s]
	jsonPathCache.RUnlock()
	if p != nil {
		return p, nil
	}
	p, err := parseJSONPath(s)
	if err != nil {
		return nil, err
	}
	if len(s) <= 1024 {
		text := strings.Clone(s)
		jsonPathCache.Lock()
		if len(jsonPathCache.m) >= jsonPathCacheSize {
			clear(jsonPathCache.m)
		}
		jsonPathCache.m[text] = p
		jsonPathCache.Unlock()
	}
	return p, nil
}

// ParseJSONPathNoProjection parses a path, refusing a computed expression.
func ParseJSONPathNoProjection(s string) (*JSONPath, error) {
	p, err := ParseJSONPath(s)
	if err == nil && p.Projection {
		return nil, ErrJSONProjection
	}
	return p, err
}

// RootJSONPath is the legacy path of the whole document.
func RootJSONPath() *JSONPath { return &JSONPath{Text: ".", Legacy: true} }

// IsRoot reports whether the path is the document itself.
func (path *JSONPath) IsRoot() bool { return !path.Projection && len(path.steps) == 0 }

// Static reports whether the path names one place: only single keys and
// single indexes.
func (path *JSONPath) Static() bool {
	if path.Projection {
		return false
	}
	for i := range path.steps {
		s := &path.steps[i]
		if s.deep || s.kind != stepKeys && s.kind != stepIndexes || len(s.keys)+len(s.indexes) != 1 {
			return false
		}
	}
	return true
}

// JSONStep is one key, or one array index, of a JSONMatch's path.
type JSONStep struct {
	Key     string
	Index   int
	IsIndex bool
}

// JSONMatch is one value a path selects, with where it sits so it can be
// replaced or removed. Parent is nil for the document itself.
type JSONMatch struct {
	Node   *JNode
	Parent *JNode
	Key    string
	Index  int
	// Path is the keys and indexes from the root, set by EvalPaths.
	Path []JSONStep
}

// Eval returns the values the path selects, in document order of each step.
func (path *JSONPath) Eval(root *JNode) []JSONMatch { return path.matches(root, path.steps, false) }

// EvalPaths is Eval with each match's Path.
func (path *JSONPath) EvalPaths(root *JNode) []JSONMatch {
	return path.matches(root, path.steps, true)
}

func (path *JSONPath) matches(root *JNode, steps []pathStep, paths bool) []JSONMatch {
	if path.Projection {
		return nil
	}
	var out []JSONMatch
	w := walker{root: root, tracked: paths, emit: func(m JSONMatch) { out = append(out, m) }}
	w.walk(JSONMatch{Node: root}, steps)
	return out
}

// Compute returns the values of a computed expression. A number that is
// not finite, which JSON cannot hold, is left out.
func (path *JSONPath) Compute(root *JNode) []*JNode {
	if !path.Projection {
		return selectNodes(root, root, path.steps, nil)
	}
	out := path.expr(&scope{root: root, cur: root}).items
	if len(out) == 1 && out[0].Kind == JFloat && (math.IsInf(out[0].Float(), 0) || math.IsNaN(out[0].Float())) {
		return nil
	}
	return out
}

// walker follows steps from a value and emits every match. Steps are
// followed depth first, which visits the matches of each step in order.
type walker struct {
	root    *JNode
	tracked bool
	trail   []JSONStep
	emit    func(JSONMatch)
}

func (w *walker) walk(m JSONMatch, steps []pathStep) {
	if len(steps) == 0 {
		if w.tracked {
			m.Path = append([]JSONStep(nil), w.trail...)
		}
		w.emit(m)
		return
	}
	s, rest := &steps[0], steps[1:]
	w.apply(m, s, rest)
	if !s.deep {
		return
	}
	for i, k := range m.Node.Keys() {
		w.enterKey(m.Node, k, m.Node.Vals()[i], steps)
	}
	if m.Node.form != jsonNodes && s.kind != stepSelf {
		return // no step selects anything in a number
	}
	for i := range m.Node.Len() {
		w.enterIndex(m.Node, i, m.Node.At(i), steps)
	}
}

func (w *walker) enterKey(parent *JNode, key string, v *JNode, steps []pathStep) {
	if w.tracked {
		w.trail = append(w.trail, JSONStep{Key: key})
	}
	w.walk(JSONMatch{Node: v, Parent: parent, Key: key}, steps)
	if w.tracked {
		w.trail = w.trail[:len(w.trail)-1]
	}
}

func (w *walker) enterIndex(parent *JNode, i int, v *JNode, steps []pathStep) {
	if w.tracked {
		w.trail = append(w.trail, JSONStep{Index: i, IsIndex: true})
	}
	w.walk(JSONMatch{Node: v, Parent: parent, Index: i}, steps)
	if w.tracked {
		w.trail = w.trail[:len(w.trail)-1]
	}
}

func (w *walker) apply(m JSONMatch, s *pathStep, rest []pathStep) {
	n := m.Node
	switch s.kind {
	case stepSelf:
		w.walk(m, rest)
	case stepKeys:
		for _, k := range s.keys {
			if v := n.Get(k); v != nil {
				w.enterKey(n, k, v, rest)
			}
		}
	case stepIndexes:
		for _, at := range s.indexes {
			if i, ok := arrayIndex(at, n.Len()); ok {
				w.enterIndex(n, i, n.At(i), rest)
			}
		}
	case stepSlice:
		from, to := s.slice.bounds(n.Len())
		for i := from; i < to; i += s.slice.by {
			w.enterIndex(n, i, n.At(i), rest)
			if s.slice.by >= to-i {
				break
			}
		}
	case stepAll, stepFilter:
		sc := scope{root: w.root}
		for i, k := range n.Keys() {
			if sc.cur = n.Vals()[i]; s.kind == stepAll || s.test(&sc) {
				w.enterKey(n, k, n.Vals()[i], rest)
			}
		}
		if s.kind == stepAll {
			for i, v := range n.Arr() {
				w.enterIndex(n, i, v, rest)
			}
			return
		}
		var tmp JNode
		for i := range n.Len() {
			if sc.cur = n.elem(i, &tmp); s.test(&sc) {
				w.enterIndex(n, i, n.At(i), rest)
			}
		}
	}
}

// arrayIndex resolves an index of an array of n elements. One before the
// start is the first element.
func arrayIndex(i, n int) (int, bool) {
	if i < 0 {
		i = max(i+n, 0)
	}
	return i, i < n
}

// selectNodes appends the values steps select from n. A path of single
// keys and indexes, the usual operand of a filter, is followed directly.
func selectNodes(root, n *JNode, steps []pathStep, out []*JNode) []*JNode {
	for len(steps) > 0 {
		s := &steps[0]
		if s.deep {
			break
		}
		if s.kind == stepKeys && len(s.keys) == 1 {
			if n = n.Get(s.keys[0]); n == nil {
				return out
			}
		} else if s.kind == stepIndexes && len(s.indexes) == 1 {
			i, ok := arrayIndex(s.indexes[0], n.Len())
			if !ok {
				return out
			}
			n = n.At(i)
		} else {
			break
		}
		steps = steps[1:]
	}
	if len(steps) == 0 {
		return append(out, n)
	}
	w := walker{root: root, emit: func(m JSONMatch) { out = append(out, m.Node) }}
	w.walk(JSONMatch{Node: n}, steps)
	return out
}
