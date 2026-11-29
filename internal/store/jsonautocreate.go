package store

import (
	"errors"
	"sort"
	"strconv"
	"strings"
)

// RedisJSON 8.12's json-auto-create-deep-paths: with it on, a JSON write
// creates the missing object levels along its path instead of failing or
// replying nil. Only the trailing run of plain object keys of a path is
// ever created (objectSuffix); the rest, its prefix, is evaluated on the
// document as it is, and every prefix match is walked down those keys. A
// match the walk finds whole is an existing target; one that stops at a
// missing key is a target to create, attached to the deepest node that
// exists; one blocked by a value that is not an object is skipped.
//
// Everything is prepared before the document changes: the targets, the
// depth checks and every subtree to attach, so that preparing never
// leaves a half-made write behind (auto_create.rs in RedisJSON 8.12).

var (
	// ErrJSONRecursionLimit is RedisJSON's error for a write that would
	// nest a document JSONMaxDepth levels deep.
	ErrJSONRecursionLimit = errors.New("ERR recursion limit exceeded")
	// ErrJSONBadObject is RedisJSON's error for object keys to create
	// inside a value that is not an object, as overlapping created paths
	// can ask for ($..a.a with a scalar on {"a":{}}).
	ErrJSONBadObject = errors.New("ERR bad object type")
	// errJSONAttach is dict_add's failure to attach a created branch.
	errJSONAttach = errors.New("ERR Path does not exist")
)

// JSONValueDepth is RedisJSON's calculate_value_depth: 0 for a scalar,
// one more than its deepest member for an array or an object.
func JSONValueDepth(n *JNode) int {
	depth := 0
	switch n.Kind {
	case JArray:
		for _, c := range n.Arr {
			depth = max(depth, JSONValueDepth(c))
		}
	case JObject:
		for _, c := range n.Vals {
			depth = max(depth, JSONValueDepth(c))
		}
	default:
		return 0
	}
	return depth + 1
}

// JSONWriteTarget is one place an auto-creating write acts on: Node is the
// value there, nil for a value the write creates.
type JSONWriteTarget struct {
	Path []JSONStep
	Node *JNode
}

// JSONAddition is one created branch: Value, the whole missing chain,
// goes under Key of the existing object at Parent.
type JSONAddition struct {
	Parent []JSONStep
	Key    string
	Value  *JNode
}

// objectSuffix splits the path into the trailing run of plain object keys
// (a step naming exactly one key, as in $.a.b or $['b']) and the prefix
// before them. A descendant key ($..k) is the last key it takes, leaving a
// bare descendant (deep) at the end of the prefix, which matches the
// prefix's matches and every value below them.
func (path *JSONPath) objectSuffix() (prefix []jpStep, deep bool, keys []string) {
	i := len(path.steps)
	for i > 0 {
		st := path.steps[i-1]
		if st.kind != jpKeys || len(st.keys) != 1 {
			break
		}
		i--
		if st.deep {
			deep = true
			break
		}
	}
	for _, st := range path.steps[i:] {
		keys = append(keys, st.keys[0])
	}
	return path.steps[:i], deep, keys
}

// RootKeyChain returns the object keys a path names from the document
// root (["a","b"] for $.a.b), or false when it is anything else: there is
// no document to evaluate a wildcard, a filter or an index on yet.
func (path *JSONPath) RootKeyChain() ([]string, bool) {
	prefix, deep, keys := path.objectSuffix()
	return keys, len(prefix) == 0 && !deep && len(keys) > 0
}

// NestInObjects wraps v in an object per key, the outermost first; a
// result JSONMaxDepth deep is ErrJSONRecursionLimit.
func NestInObjects(keys []string, v *JNode) (*JNode, error) {
	if len(keys)+JSONValueDepth(v) >= JSONMaxDepth {
		return nil, ErrJSONRecursionLimit
	}
	return buildJSONBranch(keys, v), nil
}

func newJSONObject() *JNode {
	return &JNode{Kind: JObject, Keys: []string{}, Vals: []*JNode{}}
}

func buildJSONBranch(keys []string, leaf *JNode) *JNode {
	for i := len(keys) - 1; i >= 0; i-- {
		obj := newJSONObject()
		obj.Put(keys[i], leaf)
		leaf = obj
	}
	return leaf
}

// evalPrefix evaluates the prefix objectSuffix leaves, each match with
// its path.
func (path *JSONPath) evalPrefix(root *JNode, prefix []jpStep, deep bool) []JSONMatch {
	matches := newJPEval(root).from(JSONMatch{Node: root, Path: []JSONStep{}}, prefix)
	if !deep {
		return matches
	}
	var out []JSONMatch
	for _, m := range matches {
		out = appendSelfAndDescendants(m, out)
	}
	return out
}

// appendSelfAndDescendants is a bare descendant ($..): m, then every
// value under it, each before its children.
func appendSelfAndDescendants(m JSONMatch, out []JSONMatch) []JSONMatch {
	out = append(out, m)
	n := m.Node
	switch n.Kind {
	case JArray:
		for i, c := range n.Arr {
			out = appendSelfAndDescendants(m.childIndex(n, c, i), out)
		}
	case JObject:
		for i, c := range n.Vals {
			out = appendSelfAndDescendants(m.childKey(n, c, n.Keys[i]), out)
		}
	}
	return out
}

// walkSuffix follows keys down from n (at path): it returns the deepest
// existing node's path and the keys missing below it, with the node keys
// lead to when none is missing; false when a value that is not an object
// blocks the way.
func walkSuffix(n *JNode, keys []string, path []JSONStep) (parent []JSONStep, missing []string, found *JNode, ok bool) {
	parent = make([]JSONStep, len(path), len(path)+len(keys))
	copy(parent, path)
	for i, k := range keys {
		if n.Kind != JObject {
			return nil, nil, nil, false
		}
		c := n.Get(k)
		if c == nil {
			return parent, keys[i:], nil, true
		}
		parent = append(parent, JSONStep{Key: k})
		n = c
	}
	return parent, nil, n, true
}

// HasWriteTarget reports whether the path has a target in root, existing
// or creatable: JSON.MSET's check of a path before it writes anything.
func (path *JSONPath) HasWriteTarget(root *JNode) bool {
	prefix, deep, suffix := path.objectSuffix()
	for _, m := range path.evalPrefix(root, prefix, deep) {
		if _, _, _, ok := walkSuffix(m.Node, suffix, m.Path); ok {
			return true
		}
	}
	return false
}

// NothingToWrite is the reply of a write that matched nothing and could
// create nothing: an error for a path that could never have worked
// (one that is not static, the root, or an index past an array's end),
// nil otherwise.
func (path *JSONPath) NothingToWrite(root *JNode) error {
	if !path.Static() {
		return ErrJSONStaticPath
	}
	if len(path.steps) == 0 {
		return ErrJSONPathEndKey
	}
	if path.steps[len(path.steps)-1].kind == jpIndexes && len(path.Eval(root)) == 0 {
		return ErrJSONIndexRange
	}
	return nil
}

type jsonPending struct {
	prefixDepth int
	parent      []JSONStep
	missing     int
}

// PrepareAutoCreate resolves the path's targets in root and builds, off
// the document, every branch to create with leaf at its end, without
// changing root. replace says the write replaces existing targets (SET,
// a MERGE of anything but an object): a branch under one is dropped.
// Targets keep the order of the path's matches, duplicates included.
// err fails the whole write before anything is resolved (a key chain too
// long to ever fit); buildErr is a failure to build the branches, which
// leaves the targets usable.
func (path *JSONPath) PrepareAutoCreate(root, leaf *JNode, replace bool) (targets []JSONWriteTarget, additions []JSONAddition, buildErr, err error) {
	prefix, deep, suffix := path.objectSuffix()
	var pending []jsonPending
	for _, m := range path.evalPrefix(root, prefix, deep) {
		parent, missing, found, ok := walkSuffix(m.Node, suffix, m.Path)
		if !ok {
			continue
		}
		full := parent
		if found == nil {
			if len(suffix) >= JSONMaxDepth {
				return nil, nil, nil, ErrJSONRecursionLimit
			}
			pending = append(pending, jsonPending{prefixDepth: len(m.Path), parent: parent, missing: len(missing)})
			full = append(append(make([]JSONStep, 0, len(parent)+len(missing)), parent...), keySteps(missing)...)
		}
		targets = append(targets, JSONWriteTarget{Path: full, Node: found})
	}
	additions, buildErr = buildJSONAdditions(pending, targets, suffix, leaf, replace)
	return targets, additions, buildErr, nil
}

func keySteps(keys []string) []JSONStep {
	out := make([]JSONStep, len(keys))
	for i, k := range keys {
		out[i] = JSONStep{Key: k}
	}
	return out
}

// jsonStepsKey is a path as RedisJSON compares concrete paths: each step a
// string, an index in decimal.
func jsonStepsKey(path []JSONStep) string {
	var b strings.Builder
	for _, st := range path {
		if st.IsIndex {
			b.WriteString(strconv.Quote(strconv.Itoa(st.Index)))
		} else {
			b.WriteString(strconv.Quote(st.Key))
		}
		b.WriteByte(',')
	}
	return b.String()
}

type jsonCreationGroup struct {
	parent []JSONStep
	key    string
	paths  [][]string
}

// buildJSONAdditions drops branches under replaced targets, checks every
// branch's depth, then builds one subtree per parent and first missing
// key, overlapping paths combined.
func buildJSONAdditions(pending []jsonPending, targets []JSONWriteTarget, suffix []string, leaf *JNode, replace bool) ([]JSONAddition, error) {
	if len(pending) == 0 {
		return nil, nil
	}
	// A selector can match a descendant before its ancestor: go by depth.
	sort.SliceStable(pending, func(i, j int) bool { return pending[i].prefixDepth < pending[j].prefixDepth })
	replaced := map[string]bool{}
	if replace {
		for _, t := range targets {
			if t.Node != nil {
				replaced[jsonStepsKey(t.Path)] = true
			}
		}
	}
	var groups []*jsonCreationGroup
	index := map[string]int{}
	leafDepth := -1
	for _, p := range pending {
		dropped := false
		for l := 0; l <= len(p.parent) && len(replaced) > 0; l++ {
			if replaced[jsonStepsKey(p.parent[:l])] {
				dropped = true
				break
			}
		}
		if dropped {
			continue
		}
		if leafDepth < 0 {
			leafDepth = JSONValueDepth(leaf)
		}
		if len(p.parent)+p.missing+leafDepth >= JSONMaxDepth {
			return nil, ErrJSONRecursionLimit
		}
		missing := suffix[len(suffix)-p.missing:]
		k := jsonStepsKey(p.parent) + strconv.Quote(missing[0])
		i, ok := index[k]
		if !ok {
			i = len(groups)
			index[k] = i
			groups = append(groups, &jsonCreationGroup{parent: p.parent, key: missing[0]})
		}
		groups[i].paths = append(groups[i].paths, missing[1:])
	}
	additions := make([]JSONAddition, 0, len(groups))
	for _, g := range groups {
		sort.SliceStable(g.paths, func(i, j int) bool { return len(g.paths[i]) < len(g.paths[j]) })
		paths := g.paths[:1]
		for _, p := range g.paths[1:] {
			if !equalStrings(p, paths[len(paths)-1]) {
				paths = append(paths, p)
			}
		}
		var value *JNode
		if len(paths) == 1 {
			value = buildJSONBranch(paths[0], leaf.Clone())
		} else {
			v, err := buildJSONSubtree(paths, nil, leaf)
			if err != nil {
				return nil, err
			}
			value = v
		}
		additions = append(additions, JSONAddition{Parent: g.parent, Key: g.key, Value: value})
	}
	return additions, nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// buildJSONSubtree builds overlapping key paths (shortest first) into one
// value: an empty path puts leaf there, and the longer paths go inside it,
// leaf's own members kept; existing is what is already at this place.
func buildJSONSubtree(paths [][]string, existing, leaf *JNode) (*JNode, error) {
	replaces := len(paths) > 0 && len(paths[0]) == 0
	if replaces {
		existing = leaf
	}
	type branch struct {
		name  string
		paths [][]string
	}
	var branches []*branch
	byName := map[string]*branch{}
	for _, p := range paths {
		if len(p) == 0 {
			continue
		}
		b := byName[p[0]]
		if b == nil {
			b = &branch{name: p[0]}
			byName[p[0]] = b
			branches = append(branches, b)
		}
		b.paths = append(b.paths, p[1:])
	}
	if len(branches) == 0 {
		switch {
		case replaces:
			return leaf.Clone(), nil
		case existing != nil:
			return existing.Clone(), nil
		}
		return newJSONObject(), nil
	}
	obj := newJSONObject()
	if existing != nil {
		if existing.Kind != JObject {
			return nil, ErrJSONBadObject
		}
		for i, name := range existing.Keys {
			child := existing.Vals[i]
			if b := byName[name]; b != nil {
				v, err := buildJSONSubtree(b.paths, child, leaf)
				if err != nil {
					return nil, err
				}
				obj.Put(name, v)
			} else {
				obj.Put(name, child.Clone())
			}
		}
	}
	for _, b := range branches {
		if existing != nil && existing.Get(b.name) != nil {
			continue
		}
		v, err := buildJSONSubtree(b.paths, nil, leaf)
		if err != nil {
			return nil, err
		}
		obj.Put(b.name, v)
	}
	return obj, nil
}

// AttachJSONAdditions adds each prepared branch to root, as RedisJSON's
// dict_add does, and returns how many it added; it stops at the first it
// cannot add (the ones before stay). buildErr, the preparation's failure,
// is returned with nothing added.
func AttachJSONAdditions(root *JNode, additions []JSONAddition, buildErr error) (int, error) {
	if buildErr != nil {
		return 0, buildErr
	}
	for i, a := range additions {
		m, ok := JSONMatch{Path: a.Parent}.Follow(root)
		if !ok {
			return i, errJSONAttach
		}
		if len(a.Parent)+1+JSONValueDepth(a.Value) >= JSONMaxDepth {
			return i, ErrJSONRecursionLimit
		}
		if m.Node.Kind != JObject || m.Node.Get(a.Key) != nil {
			return i, errJSONAttach
		}
		m.Node.Put(a.Key, a.Value)
	}
	return len(additions), nil
}
