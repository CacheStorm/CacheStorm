package store

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// JSONPath is a parsed RedisJSON path. A path starting with "$." or "$["
// (or "$" alone, "$~", a parenthesized group, a signed rooted operand or a
// function call) is JSONPath; anything else is the legacy syntax, which
// RedisJSON rewrites to JSONPath ("." to "$", ".a" to "$.a", "a" to "$.a")
// and answers with its first match. Either may be a computed expression
// (a projection such as "$.a + 1" or "$.obj.keys()") instead of a path:
// only JSON.GET, JSON.MGET and JSON.RESP evaluate those.
type JSONPath struct {
	Text   string
	Legacy bool
	// Projection reports a computed expression; Compute evaluates it, and
	// it selects nothing.
	Projection bool
	steps      []jpStep
	expr       *pnode
}

type jpStepKind uint8

const (
	jpKeys jpStepKind = iota
	jpWildcard
	jpIndexes
	jpSlice
	jpFilter
)

type jpStep struct {
	kind    jpStepKind
	deep    bool
	keys    []string
	indexes []int64
	rng     jpRange
	filter  *pnode
}

// jpRange is a slice [start:end:step]: a nil bound is the array's start
// or end; the step is at least 1.
type jpRange struct {
	start, end *int64
	step       uint64
}

// JSONPathError is a path syntax error, as RedisJSON prints a pest error.
type JSONPathError struct {
	Pos int
	Msg string
	// Bare is an error reported without pest's "Error at position" part.
	Bare bool
}

func (e *JSONPathError) Error() string {
	if e.Bare {
		return fmt.Sprintf("Error occurred at position %d, %s", e.Pos, e.Msg)
	}
	return fmt.Sprintf("Error occurred at position %d, Error at position %d: %s", e.Pos, e.Pos, e.Msg)
}

// ErrJSONProjection is the reply of every command but JSON.GET, JSON.MGET
// and JSON.RESP to a computed expression.
var ErrJSONProjection = errors.New("ERR computed/projection expressions are only supported by JSON.GET/JSON.MGET/JSON.RESP")

// isJSONPathV2 is RedisJSON's Path::is_jsonpath: whether s is JSONPath
// rather than a legacy path.
func isJSONPathV2(s string) bool {
	skipSpaces := func(i int) int {
		for i < len(s) && s[i] == ' ' {
			i++
		}
		return i
	}
	rootedOrParen := func(i int) bool {
		if i >= len(s) {
			return false
		}
		switch s[i] {
		case '$':
			return i+1 >= len(s) || s[i+1] == '.' || s[i+1] == '[' || s[i+1] == '~'
		case '(':
			return true
		}
		return false
	}
	if s == "" {
		return false
	}
	switch c := s[0]; {
	case c == '$':
		return rootedOrParen(0)
	case c == '(':
		return true
	case c == '-' || c == '+':
		return rootedOrParen(skipSpaces(1))
	case isASCIIAlpha(c) || c == '_':
		n := 0
		for n < len(s) && (isASCIIAlnum(s[n]) || s[n] == '_') {
			n++
		}
		i := skipSpaces(n)
		return i < len(s) && s[i] == '('
	}
	return false
}

// JSONPathLegacy reports whether RedisJSON reads s as a legacy path.
func JSONPathLegacy(s string) bool { return !isJSONPathV2(s) }

// ParseJSONPath parses a RedisJSON path; a syntax error is a
// *JSONPathError with RedisJSON's text, its position counted in the path
// as rewritten from the legacy syntax.
func ParseJSONPath(s string) (*JSONPath, error) {
	if len(s) > jpCacheMaxLen {
		return parseJSONPath(s)
	}
	jpCache.RLock()
	c, ok := jpCache.m[s]
	jpCache.RUnlock()
	if !ok {
		c.path, c.err = parseJSONPath(s)
		jpCache.Lock()
		if len(jpCache.m) >= jpCacheSize {
			clear(jpCache.m)
		}
		jpCache.m[s] = c
		jpCache.Unlock()
	}
	if c.err != nil {
		return nil, c.err
	}
	// A parsed path is never changed: callers share its steps and tree.
	cp := *c.path
	return &cp, nil
}

// jpCache keeps recently parsed paths, as commands parse the same few
// paths over and over; it is emptied when it fills.
var jpCache = struct {
	sync.RWMutex
	m map[string]jpCached
}{m: make(map[string]jpCached)}

type jpCached struct {
	path *JSONPath
	err  error
}

const (
	jpCacheSize   = 4096
	jpCacheMaxLen = 512
)

func parseJSONPath(s string) (*JSONPath, error) {
	path := &JSONPath{Text: s}
	fixed := s
	if !isJSONPathV2(s) {
		path.Legacy = true
		switch {
		case s == ".":
			fixed = "$"
		case strings.HasPrefix(s, "."):
			fixed = "$" + s
		default:
			fixed = "$." + s
		}
	}
	expr, err := pegParse(fixed)
	if err != nil {
		return nil, err
	}
	jpCompile(expr)
	if root, ok := jpPathRoot(expr); ok {
		if root != nil {
			path.steps = root.steps
		}
		return path, nil
	}
	path.Projection = true
	path.expr = expr
	return path, nil
}

// ParseJSONPathNoProjection is ParseJSONPath for the commands that take a
// path to a value: a computed expression is ErrJSONProjection.
func ParseJSONPathNoProjection(s string) (*JSONPath, error) {
	path, err := ParseJSONPath(s)
	if err == nil && path.Projection {
		return nil, ErrJSONProjection
	}
	return path, err
}

// jpPathRoot is RedisJSON's classify_query: a top-level expression that is
// a single $-rooted term (in any number of parentheses), with no operator,
// sign or method, is a path; it returns the path's root (nil for "$").
func jpPathRoot(expr *pnode) (*pnode, bool) {
	if len(expr.kids) != 1 || len(expr.kids[0].kids) != 1 {
		return nil, false
	}
	factor := expr.kids[0].kids[0]
	if len(factor.kids) != 1 {
		return nil, false
	}
	switch prim := factor.kids[0]; prim.rule {
	case rFromRoot:
		if len(prim.kids) == 0 {
			return nil, true
		}
		return prim.kids[0], true
	case rArithExpr:
		return jpPathRoot(prim)
	}
	return nil, false
}

// jpCompile prepares a parse tree for evaluation: each root's steps and
// each array or object literal's value.
func jpCompile(n *pnode) {
	for _, k := range n.kids {
		jpCompile(k)
	}
	switch n.rule {
	case rRoot:
		n.steps = jpSteps(n.kids)
	case rArrayLiteral, rObjectLiteral:
		n.lit = jpBuildLiteral(n)
	}
}

func jpSteps(kids []*pnode) []jpStep {
	var steps []jpStep
	deep := false
	for _, k := range kids {
		step := jpStep{deep: deep}
		deep = false
		switch k.rule {
		case rFullScan:
			deep = true
			continue
		case rLiteral:
			step.kind, step.keys = jpKeys, []string{k.text}
		case rAll:
			step.kind = jpWildcard
		case rStringList:
			step.kind = jpKeys
			for _, v := range k.kids {
				step.keys = append(step.keys, jpUnescape(v))
			}
		case rNumbersList:
			step.kind = jpIndexes
			for _, v := range k.kids {
				step.indexes = append(step.indexes, jpParseIndex(v.text))
			}
		case rNumbersRange:
			step.kind, step.rng = jpSlice, jpParseRange(k.kids[0])
		case rFilter:
			step.kind, step.filter = jpFilter, k
		}
		steps = append(steps, step)
	}
	return steps
}

// jpUnescape is RedisJSON's unescape_string_value.
func jpUnescape(n *pnode) string {
	switch n.rule {
	case rStringValueEscape1:
		return strings.ReplaceAll(strings.ReplaceAll(n.text, `\\`, `\`), `\"`, `"`)
	case rStringValueEscape2:
		return strings.ReplaceAll(strings.ReplaceAll(n.text, `\\`, `\`), `\'`, `'`)
	}
	return n.text
}

// jpParseIndex reads an index, saturating as RedisJSON's parse_index does.
func jpParseIndex(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		if strings.HasPrefix(s, "-") {
			return math.MinInt64
		}
		return math.MaxInt64
	}
	return n
}

func jpParseRange(r *pnode) jpRange {
	out := jpRange{step: 1}
	var nums []int64
	for _, k := range r.kids {
		if k.rule == rPosNumber {
			step, err := strconv.ParseUint(k.text, 10, 64)
			if err != nil {
				step = math.MaxUint64
			}
			out.step = step
			continue
		}
		nums = append(nums, jpParseIndex(k.text))
	}
	switch r.rule {
	case rRightRange:
		out.end = &nums[0]
	case rLeftRange:
		out.start = &nums[0]
	case rFullRange:
		out.start, out.end = &nums[0], &nums[1]
	}
	return out
}

// jpAbsIndex is RedisJSON's calc_abs_index.
func jpAbsIndex(i int64, n int) int {
	if i >= 0 {
		return int(min(i, int64(n)))
	}
	return int(max(i+int64(n), 0))
}

func (r jpRange) indexes(n int) []int {
	start, end := 0, n
	if r.start != nil {
		start = jpAbsIndex(*r.start, n)
	}
	if r.end != nil {
		end = jpAbsIndex(*r.end, n)
	}
	var out []int
	for i := start; i < end; {
		out = append(out, i)
		if r.step >= uint64(end-i) {
			break
		}
		i += int(r.step)
	}
	return out
}

// Static reports whether the path names at most one value: only plain keys
// and single indexes, no descent, wildcard, slice or filter.
func (path *JSONPath) Static() bool {
	for _, st := range path.steps {
		if st.deep || st.kind == jpKeys && len(st.keys) != 1 || st.kind == jpIndexes && len(st.indexes) != 1 ||
			st.kind != jpKeys && st.kind != jpIndexes {
			return false
		}
	}
	return true
}

// RootJSONPath is the legacy path ".", the default of commands whose path
// is optional.
func RootJSONPath() *JSONPath { return &JSONPath{Text: ".", Legacy: true} }

// IsRoot reports whether the path names the document itself.
func (path *JSONPath) IsRoot() bool { return !path.Projection && len(path.steps) == 0 }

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

// JSONStep is one key, or one array index, of a JSONMatch's path.
type JSONStep struct {
	Key     string
	Index   int
	IsIndex bool
}

func (m JSONMatch) childKey(n, c *JNode, k string) JSONMatch {
	out := JSONMatch{Node: c, Parent: n, Key: k}
	if m.Path != nil {
		out.Path = append(append(make([]JSONStep, 0, len(m.Path)+1), m.Path...), JSONStep{Key: k})
	}
	return out
}

func (m JSONMatch) childIndex(n, c *JNode, i int) JSONMatch {
	out := JSONMatch{Node: c, Parent: n, Index: i}
	if m.Path != nil {
		out.Path = append(append(make([]JSONStep, 0, len(m.Path)+1), m.Path...), JSONStep{Index: i, IsIndex: true})
	}
	return out
}

// TopLevel drops the matches nested in another match, keeping one match
// per value, as RedisJSON's prepare_paths_for_updating does before it
// deletes or replaces values.
func TopLevel(matches []JSONMatch) []JSONMatch {
	if len(matches) < 2 {
		return matches
	}
	seen := make(map[string]bool, len(matches))
	keyOf := func(p []JSONStep) string {
		var b strings.Builder
		for _, st := range p {
			if st.IsIndex {
				fmt.Fprintf(&b, "[%d]", st.Index)
			} else {
				b.WriteString("." + strconv.Quote(st.Key))
			}
		}
		return b.String()
	}
	for _, m := range matches {
		seen[keyOf(m.Path)] = true
	}
	out := matches[:0:0]
	kept := make(map[string]bool, len(matches))
	for _, m := range matches {
		k := keyOf(m.Path)
		nested := false
		for i := range m.Path {
			if seen[keyOf(m.Path[:i])] {
				nested = true
				break
			}
		}
		if !nested && !kept[k] {
			kept[k] = true
			out = append(out, m)
		}
	}
	return out
}

// EvalPaths is Eval with each match's Path filled in.
func (path *JSONPath) EvalPaths(root *JNode) []JSONMatch {
	if path.Projection {
		return nil
	}
	return newJPEval(root).from(JSONMatch{Node: root, Path: []JSONStep{}}, path.steps)
}

// Follow finds m's path again in root, as RedisJSON reaches each value it
// writes; false when an earlier write removed it.
// JSONWriteFits reports whether v may be written at path: RedisJSON 8.12
// refuses a write that would nest the document JSONMaxDepth levels deep.
func JSONWriteFits(path []JSONStep, v *JNode) bool {
	return len(path)+JSONValueDepth(v) < JSONMaxDepth
}

// JSONCanMerge is RedisJSON 8.12's can_merge: whether merging patch into
// doc, depth levels down, keeps every value it writes under JSONMaxDepth.
func JSONCanMerge(doc, patch *JNode, depth int) bool {
	if depth >= JSONMaxDepth {
		return false
	}
	if patch.Kind != JObject || doc == nil || doc.Kind != JObject {
		return depth+JSONValueDepth(patch) < JSONMaxDepth
	}
	for i, k := range patch.Keys {
		v := patch.Vals[i]
		if v.Kind == JNull {
			continue
		}
		child := doc.Get(k)
		if child == nil {
			child = &JNode{Kind: JNull}
		}
		if !JSONCanMerge(child, v, depth+1) {
			return false
		}
	}
	return true
}

func (m JSONMatch) Follow(root *JNode) (JSONMatch, bool) {
	cur := JSONMatch{Node: root, Path: m.Path}
	for _, st := range m.Path {
		n := cur.Node
		switch {
		case st.IsIndex && n.Kind == JArray && st.Index < len(n.Arr):
			cur = JSONMatch{Node: n.Arr[st.Index], Parent: n, Index: st.Index, Path: m.Path}
		case !st.IsIndex && n.Kind == JObject && n.Get(st.Key) != nil:
			cur = JSONMatch{Node: n.Get(st.Key), Parent: n, Key: st.Key, Path: m.Path}
		default:
			return JSONMatch{}, false
		}
	}
	return cur, true
}

// Eval returns the values path selects in root, in RedisJSON's order; a
// computed expression selects nothing.
func (path *JSONPath) Eval(root *JNode) []JSONMatch {
	if path.Projection {
		return nil
	}
	return newJPEval(root).from(JSONMatch{Node: root}, path.steps)
}

func (ev *jpEval) from(start JSONMatch, steps []jpStep) []JSONMatch {
	cur := []JSONMatch{start}
	for _, step := range steps {
		var next []JSONMatch
		for _, m := range cur {
			if step.deep {
				next = ev.deepApply(m, step, next)
			} else {
				next = ev.applyStep(m, step, next)
			}
		}
		cur = next
	}
	return cur
}

// deepApply applies step to n and every value under it: a node's own
// matches first, then each child's, as RedisJSON orders a descendant search.
func (ev *jpEval) deepApply(m JSONMatch, step jpStep, out []JSONMatch) []JSONMatch {
	out = ev.applyStep(m, step, out)
	n := m.Node
	switch n.Kind {
	case JArray:
		for i, c := range n.Arr {
			out = ev.deepApply(m.childIndex(n, c, i), step, out)
		}
	case JObject:
		for i, c := range n.Vals {
			out = ev.deepApply(m.childKey(n, c, n.Keys[i]), step, out)
		}
	}
	return out
}

// applyStep applies step to the value m holds. As in RedisJSON, an index
// below the start of an array selects its first element. A filter tests
// the children of an array or object only: Redis 8.2 tested a scalar
// itself (so $..[?(...)] matched values twice), Redis 8.10 no longer does.
func (ev *jpEval) applyStep(m JSONMatch, step jpStep, out []JSONMatch) []JSONMatch {
	n := m.Node
	switch step.kind {
	case jpKeys:
		if n.Kind == JObject {
			for _, k := range step.keys {
				if v := n.Get(k); v != nil {
					out = append(out, m.childKey(n, v, k))
				}
			}
		}
	case jpWildcard:
		out = appendChildren(m, out, nil)
	case jpIndexes:
		if n.Kind == JArray {
			for _, i := range step.indexes {
				if j := jpAbsIndex(i, len(n.Arr)); j < len(n.Arr) {
					out = append(out, m.childIndex(n, n.Arr[j], j))
				}
			}
		}
	case jpSlice:
		if n.Kind == JArray {
			for _, i := range step.rng.indexes(len(n.Arr)) {
				out = append(out, m.childIndex(n, n.Arr[i], i))
			}
		}
	case jpFilter:
		out = appendChildren(m, out, func(c *JNode) bool { return ev.filter(step.filter.kids, c) })
	}
	return out
}

func appendChildren(m JSONMatch, out []JSONMatch, keep func(*JNode) bool) []JSONMatch {
	n := m.Node
	switch n.Kind {
	case JArray:
		for i, c := range n.Arr {
			if keep == nil || keep(c) {
				out = append(out, m.childIndex(n, c, i))
			}
		}
	case JObject:
		for i, c := range n.Vals {
			if keep == nil || keep(c) {
				out = append(out, m.childKey(n, c, n.Keys[i]))
			}
		}
	}
	return out
}

// ErrJSONStaticPath is a write to a path that selects nothing and is not
// static, so there is nowhere to create the value.
var ErrJSONStaticPath = errors.New("Err wrong static path") //nolint:staticcheck // RedisJSON's reply text

// ErrJSONPathEndKey is JSON.SET NX to a path to the root other than "$".
var ErrJSONPathEndKey = errors.New("Err path must end with object key to set") //nolint:staticcheck // RedisJSON's reply text

// UpdateTargets is RedisJSON's find_paths for JSON.SET, JSON.MERGE and
// JSON.MSET: the values path selects (none with nx), or else where a value
// can be created, a match with a nil Node naming a parent and key that is
// added only when the parent is an object without that key. xx creates
// nothing; a path that is not static, or that ends in an array index, is
// an error.
func (path *JSONPath) UpdateTargets(root *JNode, nx, xx bool) ([]JSONMatch, error) {
	if !nx {
		if matches := path.EvalPaths(root); len(matches) > 0 {
			return matches, nil
		}
	}
	if xx {
		return nil, nil
	}
	if len(path.steps) == 0 {
		// RedisJSON handles "$" itself; another path to the root, such as
		// "($)", has no key to create with NX.
		return nil, ErrJSONPathEndKey
	}
	if !path.Static() {
		return nil, ErrJSONStaticPath
	}
	last := path.steps[len(path.steps)-1]
	if last.kind == jpIndexes {
		if len(path.Eval(root)) == 0 {
			return nil, ErrJSONIndexRange
		}
		return nil, nil
	}
	var out []JSONMatch
	// The new key's path, for the depth RedisJSON checks the write against.
	for _, p := range newJPEval(root).from(JSONMatch{Node: root, Path: []JSONStep{}}, path.steps[:len(path.steps)-1]) {
		at := append(append(make([]JSONStep, 0, len(p.Path)+1), p.Path...), JSONStep{Key: last.keys[0]})
		out = append(out, JSONMatch{Parent: p.Node, Key: last.keys[0], Path: at})
	}
	return out, nil
}

// MutationOrder is the order RedisJSON 8.10 edits matches in for the
// commands that move array elements (ARRINSERT, ARRPOP, ARRTRIM), so that
// every path stays valid while the others are edited: paths compare step by
// step, object keys ascending and before indexes, higher indexes first, and
// a path before any path it is a prefix of. It returns indexes into
// matches.
func MutationOrder(matches []JSONMatch) []int {
	order := make([]int, len(matches))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		return compareMutationPaths(matches[order[a]].Path, matches[order[b]].Path) < 0
	})
	return order
}

func compareMutationPaths(p1, p2 []JSONStep) int {
	for i := 0; i < len(p1) || i < len(p2); i++ {
		switch {
		case i >= len(p2):
			return -1 // the longer path first
		case i >= len(p1):
			return 1
		}
		n1, ok1 := p1[i].mutationIndex()
		n2, ok2 := p2[i].mutationIndex()
		switch {
		case !ok1 && !ok2:
			if c := strings.Compare(p1[i].Key, p2[i].Key); c != 0 {
				return c
			}
		case ok1 && !ok2:
			return 1 // keys before indexes
		case !ok1 && ok2:
			return -1
		case n1 != n2:
			if n1 > n2 {
				return -1 // higher indexes first
			}
			return 1
		}
	}
	return 0
}

// mutationIndex is the step as RedisJSON compares it: an index, or a key
// that reads as an unsigned number (Rust's usize parse) counts as one.
func (s JSONStep) mutationIndex() (uint64, bool) {
	if s.IsIndex {
		return uint64(s.Index), true
	}
	n, err := strconv.ParseUint(strings.TrimPrefix(s.Key, "+"), 10, 64)
	return n, err == nil
}
