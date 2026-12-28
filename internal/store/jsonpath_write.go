package store

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrJSONStaticPath refuses to create a value at a path that does not
	// name one place.
	ErrJSONStaticPath = errors.New("ERR wrong static path")
	// ErrJSONPathEndKey refuses to create the document itself.
	ErrJSONPathEndKey = errors.New("Err path must end with object key to set") //nolint:staticcheck // Redis's reply text
	// ErrJSONRecursionLimit refuses a document nested too deeply.
	ErrJSONRecursionLimit = errors.New("ERR recursion limit exceeded")
	// ErrJSONBadObject refuses keys below a value that is not an object.
	ErrJSONBadObject = errors.New("ERR bad object type")

	errJSONAttach = errors.New("ERR Path does not exist")
)

// JSONValueDepth is how deeply a value nests; a scalar does not.
func JSONValueDepth(n *JNode) int {
	if n.Kind != JArray && n.Kind != JObject {
		return 0
	}
	deepest := 0
	for _, v := range n.Arr() {
		deepest = max(deepest, JSONValueDepth(v))
	}
	for _, v := range n.Vals() {
		deepest = max(deepest, JSONValueDepth(v))
	}
	return deepest + 1
}

// JSONWriteFits reports whether v at path stays within the nesting limit.
func JSONWriteFits(path []JSONStep, v *JNode) bool {
	return len(path)+JSONValueDepth(v) < JSONMaxDepth
}

// JSONCanMerge reports whether merging patch into doc, itself depth levels
// down, stays within the nesting limit.
func JSONCanMerge(doc, patch *JNode, depth int) bool {
	if patch.Kind != JObject || doc == nil || doc.Kind != JObject {
		return depth+JSONValueDepth(patch) < JSONMaxDepth
	}
	if depth+1 >= JSONMaxDepth {
		return false
	}
	for i, k := range patch.Keys() {
		if v := patch.Vals()[i]; v.Kind != JNull && !JSONCanMerge(doc.Get(k), v, depth+1) {
			return false
		}
	}
	return true
}

// Follow finds the match again from the root, by its Path.
func (m JSONMatch) Follow(root *JNode) (JSONMatch, bool) {
	out := JSONMatch{Node: root, Path: m.Path}
	for _, s := range m.Path {
		n := out.Node
		out.Parent, out.Key, out.Index = n, s.Key, s.Index
		if !s.IsIndex {
			out.Node = n.Get(s.Key)
		} else if out.Node = nil; s.Index < len(n.Arr()) {
			out.Node = n.Arr()[s.Index]
		}
		if out.Node == nil {
			return JSONMatch{}, false
		}
	}
	return out, true
}

// pathTree holds paths by their steps.
type pathTree struct {
	next map[JSONStep]*pathTree
	end  bool
}

func (t *pathTree) add(path []JSONStep) {
	for _, s := range path {
		child := t.next[s]
		if child == nil {
			if t.next == nil {
				t.next = make(map[JSONStep]*pathTree)
			}
			child = &pathTree{}
			t.next[s] = child
		}
		t = child
	}
	t.end = true
}

// covers reports whether the tree holds a path that path starts with.
func (t *pathTree) covers(path []JSONStep) bool {
	for _, s := range path {
		if t.end {
			return true
		}
		if t = t.next[s]; t == nil {
			return false
		}
	}
	return t.end
}

// TopLevel leaves out the matches that sit inside another one, and
// repeated ones.
func TopLevel(matches []JSONMatch) []JSONMatch {
	if len(matches) < 2 {
		return matches
	}
	shortest := slices.Clone(matches)
	slices.SortStableFunc(shortest, func(a, b JSONMatch) int { return cmp.Compare(len(a.Path), len(b.Path)) })
	var kept pathTree
	outer := make(map[*JNode]bool, len(matches))
	for _, m := range shortest {
		if !kept.covers(m.Path) {
			kept.add(m.Path)
			outer[m.Node] = true
		}
	}
	out := make([]JSONMatch, 0, len(outer))
	for _, m := range matches {
		if outer[m.Node] {
			delete(outer, m.Node)
			out = append(out, m)
		}
	}
	return out
}

// MutationOrder is the order to change matches in so that no change moves
// or removes a later one: what is inside a value before the value, and
// higher indexes first. Keys go in ascending order, and then those that
// are numbers, which count as indexes; the order shows in where the keys
// that stay end up.
func MutationOrder(matches []JSONMatch) []int {
	order := make([]int, len(matches))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int {
		a, b := matches[i].Path, matches[j].Path
		for k := range min(len(a), len(b)) {
			if c := mutationCompare(a[k], b[k]); c != 0 {
				return c
			}
		}
		return cmp.Compare(len(b), len(a))
	})
	return order
}

func mutationCompare(a, b JSONStep) int {
	if a == b {
		return 0
	}
	x, numberA := a.number()
	y, numberB := b.number()
	switch {
	case numberA && numberB:
		return cmp.Compare(y, x)
	case numberA:
		return 1
	case numberB:
		return -1
	}
	return strings.Compare(a.Key, b.Key)
}

func (s JSONStep) number() (uint64, bool) {
	if s.IsIndex {
		return uint64(s.Index), true //nolint:gosec // not negative
	}
	if s.Key == "" || s.Key[0] < '0' || s.Key[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseUint(s.Key, 10, 64)
	return n, err == nil
}

// UpdateTargets returns where a write acts: the values the path selects or,
// when it selects none and names a new key of an existing object, a match
// without a Node. With nx only a new key is a target, with xx only a value
// that exists.
func (path *JSONPath) UpdateTargets(root *JNode, nx, xx bool) ([]JSONMatch, error) {
	if xx {
		if nx {
			return nil, nil
		}
		return path.EvalPaths(root), nil
	}
	if !nx {
		if found := path.EvalPaths(root); len(found) > 0 {
			return found, nil
		}
	}
	if !path.Static() {
		return nil, ErrJSONStaticPath
	}
	if len(path.steps) == 0 {
		return nil, ErrJSONPathEndKey
	}
	last := len(path.steps) - 1
	key, ok := path.steps[last].key()
	if !ok {
		if nx && len(path.Eval(root)) > 0 {
			return nil, nil
		}
		return nil, ErrJSONIndexRange
	}
	for _, m := range path.matches(root, path.steps[:last], true) {
		if m.Node.Kind == JObject && m.Node.Get(key) == nil {
			return []JSONMatch{{Parent: m.Node, Key: key, Path: append(m.Path, JSONStep{Key: key})}}, nil
		}
	}
	return nil, nil
}

// JSONWriteTarget is one place an auto-creating write acts on: Node is the
// value there, nil for a value the write creates.
type JSONWriteTarget struct {
	Path []JSONStep
	Node *JNode
}

// JSONAddition is one created branch: Value, the whole missing chain, goes
// under Key of the existing object at Parent.
type JSONAddition struct {
	Parent []JSONStep
	Key    string
	Value  *JNode
}

// creatable splits the path into the steps that are evaluated and the run
// of single object keys after them that may be created. "..k" is a descent
// to every value followed by the key k.
func (path *JSONPath) creatable() (fixed []pathStep, keys []string) {
	at := len(path.steps)
	for at > 0 {
		s := path.steps[at-1]
		if s.kind != stepKeys || len(s.keys) != 1 {
			break
		}
		at--
		keys = append(keys, s.keys[0])
		if s.deep {
			fixed = append(slices.Clone(path.steps[:at]), pathStep{kind: stepSelf, deep: true})
			slices.Reverse(keys)
			return fixed, keys
		}
	}
	slices.Reverse(keys)
	return path.steps[:at], keys
}

// RootKeyChain returns the keys of a path made of object keys alone.
func (path *JSONPath) RootKeyChain() ([]string, bool) {
	fixed, keys := path.creatable()
	return keys, len(fixed) == 0 && len(keys) > 0
}

// NestInObjects wraps v in one object per key.
func NestInObjects(keys []string, v *JNode) (*JNode, error) {
	if len(keys)+JSONValueDepth(v) >= JSONMaxDepth {
		return nil, ErrJSONRecursionLimit
	}
	for i := len(keys) - 1; i >= 0; i-- {
		outer := &JNode{Kind: JObject}
		outer.Put(keys[i], v)
		v = outer
	}
	return v, nil
}

// descend follows keys from n as far as they exist. It returns the last
// value and how many keys led to it; blocked is when that value is no
// object although keys remain.
func descend(n *JNode, keys []string) (at *JNode, found int, blocked bool) {
	for i, k := range keys {
		if n.Kind != JObject {
			return n, i, true
		}
		v := n.Get(k)
		if v == nil {
			return n, i, false
		}
		n = v
	}
	return n, len(keys), false
}

// HasWriteTarget reports whether an auto-creating write finds or creates
// anything.
func (path *JSONPath) HasWriteTarget(root *JNode) bool {
	fixed, keys := path.creatable()
	for _, m := range path.matches(root, fixed, false) {
		if _, _, blocked := descend(m.Node, keys); !blocked {
			return true
		}
	}
	return false
}

// NothingToWrite is the error of a write that found no target: nil when
// the path names a place that some other value blocks.
func (path *JSONPath) NothingToWrite(root *JNode) error {
	if !path.Static() {
		return ErrJSONStaticPath
	}
	switch n := len(path.steps); {
	case n == 0:
		return ErrJSONPathEndKey
	case path.steps[n-1].kind == stepIndexes && len(path.Eval(root)) == 0:
		return ErrJSONIndexRange
	}
	return nil
}

// branch is a missing chain below one key of an existing object, with the
// paths in it that take the written value.
type branch struct {
	parent []JSONStep
	key    string
	leaves [][]string
}

// PrepareAutoCreate finds what a write of leaf changes, creating missing
// objects: every target in the path's order, and the branches to attach
// first. With replace the write replaces its targets, so nothing is created
// below one. buildErr is set when chains that overlap cannot be combined.
// The document is not changed.
func (path *JSONPath) PrepareAutoCreate(root, leaf *JNode, replace bool) (targets []JSONWriteTarget, additions []JSONAddition, buildErr, err error) {
	fixed, keys := path.creatable()
	leafDepth := JSONValueDepth(leaf)
	var existing pathTree
	var branches []branch
	for _, m := range path.matches(root, fixed, true) {
		at, found, blocked := descend(m.Node, keys)
		if blocked {
			continue
		}
		full := make([]JSONStep, 0, len(m.Path)+min(len(keys), JSONMaxDepth))
		full = append(full, m.Path...)
		for _, k := range keys[:found] {
			full = append(full, JSONStep{Key: k})
		}
		if found == len(keys) {
			targets = append(targets, JSONWriteTarget{Path: full, Node: at})
			existing.add(full)
			continue
		}
		if len(keys) >= JSONMaxDepth {
			return nil, nil, nil, ErrJSONRecursionLimit
		}
		parent := len(full)
		for _, k := range keys[found:] {
			full = append(full, JSONStep{Key: k})
		}
		targets = append(targets, JSONWriteTarget{Path: full})
		branches = append(branches, branch{parent: full[:parent], key: keys[found], leaves: [][]string{keys[found+1:]}})
	}
	if replace {
		branches = slices.DeleteFunc(branches, func(b branch) bool { return existing.covers(b.parent) })
	}
	for _, b := range branches {
		if len(b.parent)+1+len(b.leaves[0])+leafDepth >= JSONMaxDepth {
			return nil, nil, nil, ErrJSONRecursionLimit
		}
	}
	for _, b := range joinBranches(branches) {
		v, err := buildJSONSubtree(b.leaves, nil, leaf)
		if err != nil {
			return targets, nil, err, nil
		}
		additions = append(additions, JSONAddition{Parent: b.parent, Key: b.key, Value: v})
	}
	return targets, additions, nil, nil
}

// joinBranches combines the branches below the same key.
func joinBranches(branches []branch) []branch {
	type place struct {
		parent string
		key    string
	}
	seen := make(map[place]int, len(branches))
	var out []branch
	for _, b := range branches {
		p := place{parent: stepsKey(b.parent), key: b.key}
		if i, ok := seen[p]; ok {
			out[i].leaves = append(out[i].leaves, b.leaves...)
			continue
		}
		seen[p] = len(out)
		out = append(out, b)
	}
	return out
}

// stepsKey encodes a path as a map key.
func stepsKey(path []JSONStep) string {
	var b strings.Builder
	var num [4]byte
	for _, s := range path {
		n, tag := len(s.Key), byte('k')
		if s.IsIndex {
			n, tag = s.Index, 'i'
		}
		b.WriteByte(tag)
		for i := range num {
			num[i] = byte(n >> (8 * i)) //nolint:gosec // one byte at a time
		}
		b.Write(num[:])
		b.WriteString(s.Key)
	}
	return b.String()
}

// buildJSONSubtree returns base, or a new value, with a copy of leaf at
// each of paths. A shorter path is written before the ones below it.
func buildJSONSubtree(paths [][]string, base, leaf *JNode) (*JNode, error) {
	ordered := slices.Clone(paths)
	slices.SortStableFunc(ordered, func(a, b []string) int { return cmp.Compare(len(a), len(b)) })
	for i, path := range ordered {
		if i > 0 && slices.Equal(path, ordered[i-1]) {
			continue
		}
		if len(path) == 0 {
			base = leaf.Clone()
			continue
		}
		if base == nil {
			base = &JNode{Kind: JObject}
		}
		at := base
		for _, k := range path[:len(path)-1] {
			if at.Kind != JObject {
				return nil, ErrJSONBadObject
			}
			next := at.Get(k)
			if next == nil {
				next = &JNode{Kind: JObject}
				at.Put(k, next)
			}
			at = next
		}
		if at.Kind != JObject {
			return nil, ErrJSONBadObject
		}
		at.Put(path[len(path)-1], leaf.Clone())
	}
	return base, nil
}

// AttachJSONAdditions puts the prepared branches in the document. It stops
// at one whose place changed meanwhile and returns how many it attached.
func AttachJSONAdditions(root *JNode, additions []JSONAddition, buildErr error) (int, error) {
	if buildErr != nil {
		return 0, buildErr
	}
	for i, a := range additions {
		m, ok := JSONMatch{Node: root, Path: a.Parent}.Follow(root)
		if !ok || m.Node.Kind != JObject || m.Node.Get(a.Key) != nil {
			return i, errJSONAttach
		}
		if len(a.Parent)+1+JSONValueDepth(a.Value) >= JSONMaxDepth {
			return i, ErrJSONRecursionLimit
		}
		m.Node.Put(a.Key, a.Value)
	}
	return len(additions), nil
}
