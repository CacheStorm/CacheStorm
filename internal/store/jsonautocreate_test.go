package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Ported from RedisJSON 8.12's auto_create.rs tests.

func jsonDoc(t *testing.T, s string) *JNode {
	t.Helper()
	n, err := ParseJSON(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return n
}

func jsonPath(t *testing.T, s string) *JSONPath {
	t.Helper()
	p, err := ParseJSONPath(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return p
}

func stepsText(path []JSONStep) string {
	var parts []string
	for _, st := range path {
		if st.IsIndex {
			parts = append(parts, fmt.Sprint(st.Index))
		} else {
			parts = append(parts, st.Key)
		}
	}
	return strings.Join(parts, "/")
}

// additionsText shows additions as parent:key=value.
func additionsText(additions []JSONAddition) []string {
	var out []string
	for _, a := range additions {
		out = append(out, stepsText(a.Parent)+":"+a.Key+"="+string(AppendJSON(nil, a.Value)))
	}
	return out
}

func prepareMissing(t *testing.T, path, doc string) []string {
	t.Helper()
	root := jsonDoc(t, doc)
	before := string(AppendJSON(nil, root))
	_, additions, buildErr, err := jsonPath(t, path).PrepareAutoCreate(root, jsonDoc(t, "5"), false)
	if err != nil || buildErr != nil {
		t.Fatalf("%s on %s: %v %v", path, doc, err, buildErr)
	}
	if after := string(AppendJSON(nil, root)); after != before {
		t.Fatalf("%s: preparing changed the document to %s", path, after)
	}
	return additionsText(additions)
}

func TestJSONAutoCreatePrepare(t *testing.T) {
	for _, c := range []struct {
		path, doc string
		want      []string
	}{
		{"$.a.b.c", `{"a":{"b":{"c":1}}}`, nil},
		{"$.a.b", `{"a":{}}`, []string{"a:b=5"}},
		{"$.a.b.c.d", `{"a":{}}`, []string{`a:b={"c":{"d":5}}`}},
		{"$.a.b.c", `{}`, []string{`:a={"b":{"c":5}}`}},
		// Blocked by a scalar or an array.
		{"$.a.b.c", `{"a":3}`, nil},
		{"$.a.b.c", `{"a":{"b":"str"}}`, nil},
		{"$.a.b", `{"a":[1,2]}`, nil},
		// An array element is never made up.
		{"$.a.b[0]", `{"a":{"b":[]}}`, nil},
		{"$.a[0]", `{}`, nil},
		{"$..[0]", `{"a":[]}`, nil},
		{"$.a[0]", `{"a":[1]}`, nil},
		{"$.a[0].b", `{}`, nil},
		{"$.a[1].b.c", `{"a":[{},{}]}`, []string{`a/1:b={"c":5}`}},
		// A union is evaluated, never created.
		{"$['a','b'].c", `{"a":{},"b":{"c":1}}`, []string{"a:c=5"}},
		{"$['a','b'].c", `{"a":{},"b":{}}`, []string{"a:c=5", "b:c=5"}},
		{"$['a','b']", `{}`, nil},
		{"$.a[0:2].b", `{"a":[{},{},{}]}`, []string{"a/0:b=5", "a/1:b=5"}},
		{"$.*.n", `{"a":{},"b":{},"s":"str"}`, []string{"a:n=5", "b:n=5"}},
		{"$..*.n", `{"a":{"b":{}},"x":[{}],"s":"str"}`, []string{"a:n=5", "a/b:n=5", "x/0:n=5"}},
		// $..k peels to a bare descent, which matches the root too.
		{"$..k", `{"a":{}}`, []string{":k=5", "a:k=5"}},
		{`$["a b"]["c.d"]`, `{"a b":{}}`, []string{"a b:c.d=5"}},
		{`$["a"]["\\"]`, `{"a":{}}`, []string{`a:\=5`}},
		// Duplicate targets share one attachment.
		{"$['b','a','a','c','d','b'].n", `{"a":{"n":1},"b":{},"c":{"n":"wrong"},"d":3}`, []string{"b:n=5"}},
		{"$..a.a.b", `{"a":{}}`, []string{`a:a={"b":5,"a":{"b":5}}`}},
		{"$.users[*].settings.ui.tags", `{"users":[{},{}]}`,
			[]string{`users/0:settings={"ui":{"tags":5}}`, `users/1:settings={"ui":{"tags":5}}`}},
	} {
		if got := prepareMissing(t, c.path, c.doc); strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%s on %s: %q, want %q", c.path, c.doc, got, c.want)
		}
	}
}

// Every target is reported in the path's order, duplicates and the
// values of the wrong type included, with nil for the ones to create.
func TestJSONAutoCreateTargetsKeepOrder(t *testing.T) {
	root := jsonDoc(t, `{"a":{"n":1},"b":{},"c":{"n":"wrong"},"d":3}`)
	targets, _, _, err := jsonPath(t, "$['b','a','a','c','d'].n").PrepareAutoCreate(root, jsonDoc(t, "5"), false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tg := range targets {
		kind := "new"
		if tg.Node != nil {
			kind = tg.Node.TypeName()
		}
		got = append(got, stepsText(tg.Path)+"="+kind)
	}
	if want := "b/n=new a/n=integer a/n=integer c/n=string"; strings.Join(got, " ") != want {
		t.Errorf("targets %q, want %q", got, want)
	}
	// The existing targets are the path's matches.
	for _, path := range []string{"$.*.n", "$..n", "$['b','a','a','c','d'].n", "$.*.missing.x", "$.a.n", "$.unknown.a"} {
		targets, _, _, err := jsonPath(t, path).PrepareAutoCreate(root, jsonDoc(t, "5"), false)
		if err != nil {
			t.Fatal(err)
		}
		var existing, matches []string
		for _, tg := range targets {
			if tg.Node != nil {
				existing = append(existing, stepsText(tg.Path))
			}
		}
		for _, m := range jsonPath(t, path).EvalPaths(root) {
			matches = append(matches, stepsText(m.Path))
		}
		if strings.Join(existing, " ") != strings.Join(matches, " ") {
			t.Errorf("%s: existing targets %q, matches %q", path, existing, matches)
		}
	}
}

func TestJSONAutoCreateOverlaps(t *testing.T) {
	root := jsonDoc(t, `{"a":{}}`)
	for _, leaf := range []string{`{"a":1,"keep":2}`, `{"a":{"old":1},"keep":2}`} {
		_, additions, buildErr, err := jsonPath(t, "$..a.a").PrepareAutoCreate(root, jsonDoc(t, leaf), false)
		if err != nil || buildErr != nil {
			t.Fatal(err, buildErr)
		}
		want := fmt.Sprintf(`a:a={"a":%s,"keep":2}`, leaf)
		if got := additionsText(additions); len(got) != 1 || got[0] != want {
			t.Errorf("leaf %s: %q, want %q", leaf, got, want)
		}
	}
	// A scalar leaf cannot take the keys of a longer overlapping path, and
	// nothing is attached.
	_, additions, buildErr, err := jsonPath(t, "$..a.a").PrepareAutoCreate(root, jsonDoc(t, "5"), false)
	if err != nil || !errors.Is(buildErr, ErrJSONBadObject) || additions != nil {
		t.Errorf("scalar overlap: %v %v %v", additions, buildErr, err)
	}
	if n, err := AttachJSONAdditions(root, additions, buildErr); n != 0 || !errors.Is(err, ErrJSONBadObject) {
		t.Errorf("attaching a failed preparation: %d %v", n, err)
	}
	// Overlapping object leaves keep their members.
	paths := [][]string{{}, {"a", "b"}, {"a", "b"}, {`c"d`}}
	built, err := buildJSONSubtree(paths, nil, jsonDoc(t, `{"keep":null,"a":{"old":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(AppendJSON(nil, built)), `{"keep":null,"a":{"old":1,"b":{"keep":null,"a":{"old":1}}},"c\"d":{"keep":null,"a":{"old":1}}}`; got != want {
		t.Errorf("subtree %s, want %s", got, want)
	}
}

// Replacing a value drops whatever would be created below it, before the
// depth of those branches is checked.
func TestJSONAutoCreateReplacementDropsBranches(t *testing.T) {
	_, additions, buildErr, err := jsonPath(t, "$..a.a").PrepareAutoCreate(jsonDoc(t, `{"a":{"a":{}}}`), jsonDoc(t, "5"), true)
	if err != nil || buildErr != nil || len(additions) != 0 {
		t.Errorf("%v %v %v", additions, buildErr, err)
	}
	deep := "{}"
	for range JSONMaxDepth - 2 {
		deep = `{"a":` + deep + "}"
	}
	_, additions, buildErr, err = jsonPath(t, "$..a.a").PrepareAutoCreate(jsonDoc(t, deep), jsonDoc(t, "5"), true)
	if err != nil || buildErr != nil || len(additions) != 0 {
		t.Errorf("deep: %v %v %v", additions, buildErr, err)
	}
}

func TestJSONAutoCreateDepth(t *testing.T) {
	root := newJSONObject()
	for i := range 64 {
		root.Put(fmt.Sprintf("p%d", i), newJSONObject())
	}
	for _, depth := range []int{JSONMaxDepth - 2, JSONMaxDepth, 1500} {
		var keys []string
		for i := range depth {
			keys = append(keys, fmt.Sprintf("x%d", i))
		}
		for _, prefix := range []string{"$.*", "$..*"} {
			path := jsonPath(t, prefix+"."+strings.Join(keys, "."))
			targets, additions, buildErr, err := path.PrepareAutoCreate(root, jsonDoc(t, "5"), false)
			if depth >= JSONMaxDepth {
				if !errors.Is(err, ErrJSONRecursionLimit) || targets != nil {
					t.Errorf("%s depth %d: %v %d targets", prefix, depth, err, len(targets))
				}
			} else if err != nil || buildErr != nil || len(additions) != 64 || len(targets) != 64 {
				t.Errorf("%s depth %d: %v %v %d %d", prefix, depth, err, buildErr, len(additions), len(targets))
			}
			// Blocked matches give no targets, whatever their depth.
			targets, _, _, err = path.PrepareAutoCreate(jsonDoc(t, `{"a":{"x0":1},"b":3}`), jsonDoc(t, "5"), false)
			if err != nil || len(targets) != 0 {
				t.Errorf("%s blocked: %v %d", prefix, err, len(targets))
			}
		}
	}
	if _, err := NestInObjects(make([]string, JSONMaxDepth-1), jsonDoc(t, "1")); err != nil {
		t.Errorf("127 keys around a scalar: %v", err)
	}
	if _, err := NestInObjects(make([]string, JSONMaxDepth-1), jsonDoc(t, "[]")); !errors.Is(err, ErrJSONRecursionLimit) {
		t.Errorf("127 keys around an array: %v", err)
	}
	for _, c := range []struct {
		json  string
		depth int
	}{{"1", 0}, {"[]", 1}, {"{}", 1}, {`{"a":[1,[2]]}`, 3}, {`[{},[]]`, 2}} {
		if got := JSONValueDepth(jsonDoc(t, c.json)); got != c.depth {
			t.Errorf("depth of %s = %d, want %d", c.json, got, c.depth)
		}
	}
}

// An attachment that fails leaves the ones before it, and says how many.
func TestJSONAutoCreateAttachProgress(t *testing.T) {
	root := jsonDoc(t, `{"a":{},"b":{},"c":{}}`)
	_, additions, buildErr, err := jsonPath(t, "$.*.x").PrepareAutoCreate(root, jsonDoc(t, "5"), false)
	if err != nil || buildErr != nil || len(additions) != 3 {
		t.Fatal(additions, buildErr, err)
	}
	root.Get("b").Put("x", jsonDoc(t, "0")) // b.x appears before attaching
	n, err := AttachJSONAdditions(root, additions, nil)
	if n != 1 || err == nil {
		t.Errorf("attached %d, %v", n, err)
	}
	if got := string(AppendJSON(nil, root)); got != `{"a":{"x":5},"b":{"x":0},"c":{}}` {
		t.Errorf("document %s", got)
	}
}

func TestJSONAutoCreatePathHelpers(t *testing.T) {
	for _, c := range []struct {
		path string
		keys string
		ok   bool
	}{
		{"$.a.b", "a b", true},
		{"a.b", "a b", true},
		{`$["a"]['b']`, "a b", true},
		{"$.a[0].b", "", false},
		{"$..a", "", false},
		{"$.*.a", "", false},
		{"$['a','b']", "", false},
		{"$", "", false},
	} {
		keys, ok := jsonPath(t, c.path).RootKeyChain()
		if ok != c.ok || ok && strings.Join(keys, " ") != c.keys {
			t.Errorf("RootKeyChain(%s) = %q %v", c.path, keys, ok)
		}
	}
	root := jsonDoc(t, `{"a":{"n":1},"b":{},"c":3,"items":[{}]}`)
	for _, c := range []struct {
		path string
		want bool
	}{
		{"$['a','b'].n", true}, {"$['b','a'].n", true}, {"$.a.n", true}, {"$.b.n", true},
		{"$.items[0]", true}, {"$.items[0].n", true}, {"$.items[1]", false}, {"$.c.n", false}, {"$.absent[*].n", false},
	} {
		if got := jsonPath(t, c.path).HasWriteTarget(root); got != c.want {
			t.Errorf("HasWriteTarget(%s) = %v", c.path, got)
		}
	}
	for _, c := range []struct {
		path, doc string
		want      error
	}{
		{"$.a.b[0]", `{"a":{"b":[]}}`, ErrJSONIndexRange},
		{"$.a[0]", `{}`, ErrJSONIndexRange},
		{"$..[0]", `{"a":[]}`, ErrJSONStaticPath},
		{"$['a','b'].c", `{}`, ErrJSONStaticPath},
		{"$.*.n", `{"p":{},"q":{}}`, ErrJSONStaticPath},
		{"$.a.b", `{"a":3}`, nil},
		{"$.a[0]", `{"a":[1]}`, nil},
	} {
		if got := jsonPath(t, c.path).NothingToWrite(jsonDoc(t, c.doc)); !errors.Is(got, c.want) {
			t.Errorf("NothingToWrite(%s, %s) = %v, want %v", c.path, c.doc, got, c.want)
		}
	}
}
