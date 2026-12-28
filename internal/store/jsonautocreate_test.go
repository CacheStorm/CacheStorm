package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func mustJSON(t *testing.T, s string) *JNode {
	t.Helper()
	n, err := ParseJSON(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return n
}

func mustPath(t *testing.T, s string) *JSONPath {
	t.Helper()
	p, err := ParseJSONPath(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return p
}

// autoCreate prepares and attaches a write of leaf and returns the document
// it leaves.
func autoCreate(t *testing.T, doc, path, leaf string, replace bool) (string, error) {
	t.Helper()
	root := mustJSON(t, doc)
	_, additions, buildErr, err := mustPath(t, path).PrepareAutoCreate(root, mustJSON(t, leaf), replace)
	if err != nil {
		return "", err
	}
	if got := string(AppendJSON(nil, root)); got != doc {
		t.Errorf("%s: preparing changed %s to %s", path, doc, got)
	}
	_, err = AttachJSONAdditions(root, additions, buildErr)
	return string(AppendJSON(nil, root)), err
}

func TestJSONAutoCreateDocuments(t *testing.T) {
	for _, c := range []struct{ name, doc, path, want string }{
		{"everything exists", `{"shop":{"name":"x"}}`, "$.shop.name", `{"shop":{"name":"x"}}`},
		{"one key", `{"shop":{}}`, "$.shop.name", `{"shop":{"name":0}}`},
		{"a chain", `{"shop":{}}`, "$.shop.owner.address.city", `{"shop":{"owner":{"address":{"city":0}}}}`},
		{"from the root", `{}`, "$.shop.owner", `{"shop":{"owner":0}}`},
		{"legacy path", `{}`, "shop.owner", `{"shop":{"owner":0}}`},
		{"scalar in the way", `{"shop":"closed"}`, "$.shop.owner", `{"shop":"closed"}`},
		{"array in the way", `{"shop":[{}]}`, "$.shop.owner", `{"shop":[{}]}`},
		{"no array elements", `{"shop":{"items":[]}}`, "$.shop.items[0]", `{"shop":{"items":[]}}`},
		{"below an element", `{"items":[{},{}]}`, "$.items[-1].price.net", `{"items":[{},{"price":{"net":0}}]}`},
		{"below a missing element", `{"items":[{}]}`, "$.items[4].price", `{"items":[{}]}`},
		{"every element", `{"items":[{"price":1},{},7,{}]}`, "$.items[*].price", `{"items":[{"price":1},{"price":0},7,{"price":0}]}`},
		{"a slice", `[{},{},{}]`, "$[1:].on", `[{},{"on":0},{"on":0}]`},
		{"a filter", `[{"n":1},{"n":2}]`, "$[?@.n > 1].big", `[{"n":1},{"n":2,"big":0}]`},
		{"a union", `{"l":{},"r":{"v":1}}`, "$['l','r'].v", `{"l":{"v":0},"r":{"v":1}}`},
		{"a union is not created", `{}`, "$['l','r']", `{}`},
		{"a repeated name", `{"l":{}}`, "$['l','l'].v", `{"l":{"v":0}}`},
		{"quoted keys", `{"x y":{}}`, `$["x y"]["p.q"]['\\']`, `{"x y":{"p.q":{"\\":0}}}`},
		{"a descent", `{"l":{"m":{}},"n":[{}]}`, "$..id", `{"l":{"m":{"id":0},"id":0},"n":[{"id":0}],"id":0}`},
		{"a descent that overlaps", `{"p":{}}`, "$..p.p.q", `{"p":{"p":{"q":0,"p":{"q":0}}}}`},
	} {
		got, err := autoCreate(t, c.doc, c.path, "0", false)
		if err != nil || got != c.want {
			t.Errorf("%s: %s on %s = %s, %v; want %s", c.name, c.path, c.doc, got, err, c.want)
		}
	}
}

// The targets are the places the write acts on, in the path's order, with
// repeated ones and without a Node where it creates.
func TestJSONAutoCreateTargets(t *testing.T) {
	root := mustJSON(t, `{"l":{"v":1},"m":{},"r":{"v":"s"},"z":0}`)
	targets, _, _, err := mustPath(t, "$['r','m','l','z','l'].v").PrepareAutoCreate(root, mustJSON(t, "0"), false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, target := range targets {
		value := "new"
		if target.Node != nil {
			value = string(AppendJSON(nil, target.Node))
		}
		got = append(got, target.Path[0].Key+"."+target.Path[1].Key+"="+value)
	}
	if want := []string{`r.v="s"`, "m.v=new", "l.v=1", "l.v=1"}; !slices.Equal(got, want) {
		t.Errorf("targets %q, want %q", got, want)
	}
	// Those that exist are what the path selects.
	for _, path := range []string{"$..v", "$.*.v", "$.l.v", "$.*.no.v", "$.no"} {
		p := mustPath(t, path)
		targets, _, _, err := p.PrepareAutoCreate(root, mustJSON(t, "0"), false)
		if err != nil {
			t.Fatal(err)
		}
		targets = slices.DeleteFunc(targets, func(target JSONWriteTarget) bool { return target.Node == nil })
		if !slices.EqualFunc(targets, p.EvalPaths(root), func(a JSONWriteTarget, b JSONMatch) bool {
			return a.Node == b.Node && slices.Equal(a.Path, b.Path)
		}) {
			t.Errorf("%s: the existing targets are not its matches", path)
		}
	}
}

// Chains that overlap become one branch.
func TestJSONAutoCreateOverlappingChains(t *testing.T) {
	const doc = `{"p":{}}`
	for _, c := range []struct{ leaf, want string }{
		{`{"id":7}`, `{"p":{"p":{"id":7,"p":{"id":7}}}}`},
		{`{"p":null,"id":7}`, `{"p":{"p":{"p":{"p":null,"id":7},"id":7}}}`},
	} {
		if got, err := autoCreate(t, doc, "$..p.p", c.leaf, false); err != nil || got != c.want {
			t.Errorf("leaf %s: %s, %v; want %s", c.leaf, got, err, c.want)
		}
	}
	// A number cannot hold the rest of a longer chain.
	if got, err := autoCreate(t, doc, "$..p.p", "7", false); !errors.Is(err, ErrJSONBadObject) || got != doc {
		t.Errorf("number: %s, %v", got, err)
	}
	// Nothing is created below a value the write replaces.
	const nested = `{"p":{"p":{}}}`
	if got, err := autoCreate(t, nested, "$..p.p", "7", true); err != nil || got != nested {
		t.Errorf("replace: %s, %v", got, err)
	}
	if got, err := autoCreate(t, nested, "$..p.p", `{"id":7}`, false); err != nil || got != `{"p":{"p":{"p":{"id":7,"p":{"id":7}}}}}` {
		t.Errorf("keep: %s, %v", got, err)
	}
}

func TestJSONAutoCreateNestingLimit(t *testing.T) {
	chain := func(n int) string { return "$" + strings.Repeat(".k", n) }
	for _, c := range []struct {
		keys int
		leaf string
		ok   bool
	}{
		{JSONMaxDepth - 1, "1", true},
		{JSONMaxDepth, "1", false},
		{JSONMaxDepth - 1, "[]", false},
		{JSONMaxDepth - 2, "[]", true},
		{2000, "1", false},
	} {
		if _, err := autoCreate(t, "{}", chain(c.keys), c.leaf, false); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrJSONRecursionLimit) {
			t.Errorf("%d keys around %s: %v", c.keys, c.leaf, err)
		}
		keys, _ := mustPath(t, chain(c.keys)).RootKeyChain()
		if _, err := NestInObjects(keys, mustJSON(t, c.leaf)); (err == nil) != c.ok {
			t.Errorf("nesting %d keys around %s: %v", c.keys, c.leaf, err)
		}
	}
	// A blocked place creates nothing, however long the chain.
	if got, err := autoCreate(t, `{"k":1}`, chain(2000), "1", false); err != nil || got != `{"k":1}` {
		t.Errorf("blocked: %s, %v", got, err)
	}
	for doc, want := range map[string]int{`"s"`: 0, "{}": 1, "[]": 1, `[1,{"k":[]},[]]`: 3} {
		if got := JSONValueDepth(mustJSON(t, doc)); got != want {
			t.Errorf("depth of %s = %d, want %d", doc, got, want)
		}
	}
}

// Attaching stops at a place that changed after it was prepared.
func TestJSONAutoCreateAttachStops(t *testing.T) {
	root := mustJSON(t, `[{},{},{}]`)
	_, additions, _, err := mustPath(t, "$[*].id").PrepareAutoCreate(root, mustJSON(t, "7"), false)
	if err != nil || len(additions) != 3 {
		t.Fatal(additions, err)
	}
	root.Arr()[1].Put("id", mustJSON(t, "0"))
	n, err := AttachJSONAdditions(root, additions, nil)
	if got := string(AppendJSON(nil, root)); n != 1 || err == nil || got != `[{"id":7},{"id":0},{}]` {
		t.Errorf("attached %d, %v: %s", n, err, got)
	}
}

func TestJSONRootKeyChain(t *testing.T) {
	for path, want := range map[string]string{
		"$.l.m": "l m", "l.m": "l m", `$['l']["m"]`: "l m",
		"$": "", "$..l": "", "$.l[0]": "", "$.l[0].m": "", "$.*": "", "$['l','m']": "",
	} {
		keys, ok := mustPath(t, path).RootKeyChain()
		if ok != (want != "") || ok && strings.Join(keys, " ") != want {
			t.Errorf("%s: %q, %v", path, keys, ok)
		}
	}
}

func TestJSONWriteWithoutTarget(t *testing.T) {
	const doc = `{"l":{"v":1},"n":3,"list":[{}]}`
	root := mustJSON(t, doc)
	for path, want := range map[string]bool{
		"$.l.v": true, "$.l.w": true, "$.w": true, "$['n','l'].w": true, "$.list[0]": true, "$.list[0].w": true,
		"$.n.w": false, "$.list[1]": false, "$.no[*].w": false,
	} {
		if got := mustPath(t, path).HasWriteTarget(root); got != want {
			t.Errorf("%s has a target: %v", path, got)
		}
	}
	for path, want := range map[string]error{
		"$.n.w": nil, "$.list[1]": ErrJSONIndexRange, "$.no[0]": ErrJSONIndexRange, "$.list[0]": nil,
		"$.no[*].w": ErrJSONStaticPath, "$..[5]": ErrJSONStaticPath, "$": ErrJSONPathEndKey,
	} {
		if got := mustPath(t, path).NothingToWrite(root); !errors.Is(got, want) {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

// Changing matches in MutationOrder leaves the later ones where they were.
func TestJSONMutationOrder(t *testing.T) {
	root := mustJSON(t, `{"b":[[1,2],3],"a":4,"10":5,"9":6}`)
	matches := mustPath(t, "$..*").EvalPaths(root)
	var got []string
	for _, i := range MutationOrder(matches) {
		got = append(got, string(AppendJSON(nil, matches[i].Node)))
	}
	if want := "4 3 2 1 [1,2] [[1,2],3] 5 6"; strings.Join(got, " ") != want {
		t.Errorf("order %q, want %q", got, want)
	}
	top := TopLevel(mustPath(t, "$['b','a','b']..*").EvalPaths(root))
	if len(top) != 2 || top[0].Node.Kind != JArray || top[1].Node.Int() != 3 {
		t.Errorf("outermost matches: %v", top)
	}
}

func TestJSONPathNestingLimit(t *testing.T) {
	for _, wrap := range []func(n int) string{
		func(n int) string { return strings.Repeat("(", n) + "$" + strings.Repeat(")", n) },
		func(n int) string { return strings.Repeat("length(", n) + "$" + strings.Repeat(")", n) },
		func(n int) string { return "$" + strings.Repeat("[?@", n) + strings.Repeat("]", n) },
		func(n int) string { return "$[?" + strings.Repeat("!(", n-1) + "@" + strings.Repeat(")", n-1) + "]" },
	} {
		for n, ok := range map[int]bool{128: true, 129: false, 100000: false} {
			if _, err := ParseJSONPath(wrap(n)); (err == nil) != ok {
				t.Errorf("%.12s... %d deep: %v", wrap(n), n, err)
			}
		}
	}
}
