package command

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// setJSONAutoCreate sets json-auto-create-deep-paths for one test. Tests
// that use it do not run in parallel: the setting is global.
func setJSONAutoCreate(t *testing.T, on bool) {
	t.Helper()
	was := jsonAutoCreate.Load()
	jsonAutoCreate.Store(on)
	t.Cleanup(func() { jsonAutoCreate.Store(was) })
}

func jsonAutoCreateRouter() *Router {
	router := NewRouter()
	RegisterJSONCommands(router)
	RegisterStringCommands(router)
	return router
}

// runJSONAuto runs one command and returns its raw reply and context.
func runJSONAuto(t *testing.T, router *Router, st *store.Store, args ...string) (string, *Context) {
	t.Helper()
	var out bytes.Buffer
	ctx := NewContext(strings.ToUpper(args[0]), bytesArgs(args[1:]...), st, resp.NewWriter(&out))
	if err := router.Execute(ctx); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	ctx.Writer.Flush()
	return out.String(), ctx
}

// The replies and documents were recorded from Redis 8.12.0 (RedisJSON
// 8.12) with json-auto-create-deep-paths yes, but "Err wrong static path",
// which CacheStorm keeps as Redis 8.2 spells it.
func TestJSONAutoCreateMatchesRedisJSON812(t *testing.T) {
	setJSONAutoCreate(t, true)
	router := jsonAutoCreateRouter()
	st := store.NewStore()
	for _, c := range []struct {
		doc   string
		args  []string
		reply string
		after string
	}{
		{"{\"a\":{}}", []string{"JSON.SET", "k", "$.a.b.c", "5"}, "+OK\r\n", "$19\r\n{\"a\":{\"b\":{\"c\":5}}}\r\n"},
		{"-", []string{"JSON.SET", "k", "$.a.b", "1"}, "+OK\r\n", "$13\r\n{\"a\":{\"b\":1}}\r\n"},
		{"-", []string{"JSON.SET", "k", "a.b", "1"}, "+OK\r\n", "$13\r\n{\"a\":{\"b\":1}}\r\n"},
		{"-", []string{"JSON.SET", "k", "$.a[0]", "1"}, "-ERR new objects must be created at the root\r\n", "$-1\r\n"},
		{"-", []string{"JSON.SET", "k", "$.*", "1"}, "-ERR new objects must be created at the root\r\n", "$-1\r\n"},
		{"-", []string{"JSON.SET", "k", "$.a.b", "1", "NX"}, "+OK\r\n", "$13\r\n{\"a\":{\"b\":1}}\r\n"},
		{"-", []string{"JSON.SET", "k", "$.a.b", "1", "XX"}, "$-1\r\n", "$-1\r\n"},
		{"-", []string{"JSON.MERGE", "k", "$.a.b", "{\"x\":null}"}, "+OK\r\n", "$22\r\n{\"a\":{\"b\":{\"x\":null}}}\r\n"},
		{"-", []string{"JSON.MSET", "k", "$.a.b", "1", "k", "$.c", "2"}, "+OK\r\n", "$19\r\n{\"a\":{\"b\":1},\"c\":2}\r\n"},
		{"-", []string{"JSON.MSET", "k", "$.a.b", "1", "k", "$[0]", "2"}, "$-1\r\n", "$13\r\n{\"a\":{\"b\":1}}\r\n"},
		{"-", []string{"JSON.SET", "k", "$.a.length()", "1"}, "-ERR computed/projection expressions are only supported by JSON.GET/JSON.MGET/JSON.RESP\r\n", "$-1\r\n"},
		{"{\"p\":{},\"q\":{}}", []string{"JSON.SET", "k", "$.*.n", "1"}, "+OK\r\n", "$25\r\n{\"p\":{\"n\":1},\"q\":{\"n\":1}}\r\n"},
		{"{\"p\":{},\"q\":{\"n\":3}}", []string{"JSON.SET", "k", "..n", "1"}, "+OK\r\n", "$31\r\n{\"p\":{\"n\":1},\"q\":{\"n\":1},\"n\":1}\r\n"},
		{"{\"p\":{},\"q\":{\"n\":3}}", []string{"JSON.SET", "k", "$..n", "1", "NX"}, "+OK\r\n", "$31\r\n{\"p\":{\"n\":1},\"q\":{\"n\":3},\"n\":1}\r\n"},
		{"{\"p\":{},\"q\":{\"n\":3}}", []string{"JSON.SET", "k", "$..n", "1", "XX"}, "+OK\r\n", "$20\r\n{\"p\":{},\"q\":{\"n\":1}}\r\n"},
		{"{\"p\":{\"n\":1},\"q\":{\"n\":3}}", []string{"JSON.SET", "k", "$.*.n", "1", "NX"}, "$-1\r\n", "$25\r\n{\"p\":{\"n\":1},\"q\":{\"n\":3}}\r\n"},
		{"{\"p\":3}", []string{"JSON.SET", "k", "$.p.x.y", "1"}, "$-1\r\n", "$7\r\n{\"p\":3}\r\n"},
		{"{\"p\":3}", []string{"JSON.SET", "k", "$.*.x.y", "1"}, "-Err wrong static path\r\n", "$7\r\n{\"p\":3}\r\n"},
		{"{\"p\":[]}", []string{"JSON.SET", "k", "$.p[0]", "1"}, "-ERR array index out of range\r\n", "$8\r\n{\"p\":[]}\r\n"},
		{"{\"p\":[]}", []string{"JSON.SET", "k", "$.p[0].x", "1"}, "$-1\r\n", "$8\r\n{\"p\":[]}\r\n"},
		{"{\"p\":[{}]}", []string{"JSON.SET", "k", "$.p[0].x.y", "1"}, "+OK\r\n", "$21\r\n{\"p\":[{\"x\":{\"y\":1}}]}\r\n"},
		{"{\"a\":{\"a\":{}}}", []string{"JSON.SET", "k", "$..a.a", "5"}, "+OK\r\n", "$13\r\n{\"a\":{\"a\":5}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.SET", "k", "$..a.a", "5"}, "-ERR bad object type\r\n", "$8\r\n{\"a\":{}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.SET", "k", "$..a.a.b", "5"}, "+OK\r\n", "$31\r\n{\"a\":{\"a\":{\"b\":5,\"a\":{\"b\":5}}}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.SET", "k", "$..a.a", "{\"a\":1,\"keep\":2}"}, "+OK\r\n", "$43\r\n{\"a\":{\"a\":{\"a\":{\"a\":1,\"keep\":2},\"keep\":2}}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.MERGE", "k", "$..a.a", "{\"a\":1,\"keep\":2}"}, "+OK\r\n", "$43\r\n{\"a\":{\"a\":{\"a\":{\"a\":1,\"keep\":2},\"keep\":2}}}\r\n"},
		{"{\"a\":{\"x\":1}}", []string{"JSON.MERGE", "k", "$.a.b.c", "{\"z\":null}"}, "+OK\r\n", "$34\r\n{\"a\":{\"x\":1,\"b\":{\"c\":{\"z\":null}}}}\r\n"},
		{"{\"a\":[{\"x\":1},{\"x\":2},{}]}", []string{"JSON.SET", "k", "$.a[?(@.x>1)].y.z", "1"}, "+OK\r\n", "$38\r\n{\"a\":[{\"x\":1},{\"x\":2,\"y\":{\"z\":1}},{}]}\r\n"},
		{"{\"a\":[{\"x\":1},{\"x\":2},{}]}", []string{"JSON.MERGE", "k", "$.a[*].x.q", "5"}, "+OK\r\n", "$37\r\n{\"a\":[{\"x\":1},{\"x\":2},{\"x\":{\"q\":5}}]}\r\n"},
		{"{\"x\":{\"y\":1}}", []string{"JSON.SET", "k", "$.x.q.r", "1", "NX"}, "+OK\r\n", "$25\r\n{\"x\":{\"y\":1,\"q\":{\"r\":1}}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.NUMINCRBY", "k", "$.a.b.c", "5"}, "$3\r\n[5]\r\n", "$19\r\n{\"a\":{\"b\":{\"c\":5}}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.NUMINCRBY", "k", "a.b.c", "5"}, "$1\r\n5\r\n", "$19\r\n{\"a\":{\"b\":{\"c\":5}}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.NUMMULTBY", "k", "$.a.b.c", "5"}, "$2\r\n[]\r\n", "$8\r\n{\"a\":{}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.NUMPOWBY", "k", "a.b.c", "5"}, "-ERR Path does not exist or does not contains a number\r\n", "$8\r\n{\"a\":{}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.NUMINCRBY", "k", "$.a.b.c", "\"x\""}, "-bad input number\r\n", "$8\r\n{\"a\":{}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.NUMINCRBY", "k", "$.a.b.c", "abc"}, "-ERR expected value at line 1 column 1\r\n", "$8\r\n{\"a\":{}}\r\n"},
		{"{\"a\":{\"b\":\"s\"}}", []string{"JSON.NUMINCRBY", "k", "$.a.b", "abc"}, "$6\r\n[null]\r\n", "$15\r\n{\"a\":{\"b\":\"s\"}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.STRAPPEND", "k", "$.a.b", "\"x\""}, "*1\r\n:1\r\n", "$15\r\n{\"a\":{\"b\":\"x\"}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.STRAPPEND", "k", "$.a.b", "5"}, "-WRONGTYPE wrong type of path value - expected string\r\n", "$8\r\n{\"a\":{}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.STRAPPEND", "k", "a.b", "\"x\""}, ":1\r\n", "$15\r\n{\"a\":{\"b\":\"x\"}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.ARRAPPEND", "k", "$.a.b", "1", "2"}, "*1\r\n:2\r\n", "$17\r\n{\"a\":{\"b\":[1,2]}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.ARRAPPEND", "k", "a.b", "1", "2"}, ":2\r\n", "$17\r\n{\"a\":{\"b\":[1,2]}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.ARRINSERT", "k", "$.a.b", "0", "1", "2"}, "*1\r\n:2\r\n", "$17\r\n{\"a\":{\"b\":[1,2]}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.ARRINSERT", "k", "$.a.b", "1", "1", "2"}, "*0\r\n", "$8\r\n{\"a\":{}}\r\n"},
		{"{\"users\":[{},{}]}", []string{"JSON.ARRAPPEND", "k", "$.users[*].settings.ui.tags", "\"dark\""}, "*2\r\n:1\r\n:1\r\n", "$87\r\n{\"users\":[{\"settings\":{\"ui\":{\"tags\":[\"dark\"]}}},{\"settings\":{\"ui\":{\"tags\":[\"dark\"]}}}]}\r\n"},
		{"{\"a\":{\"n\":1},\"b\":{},\"c\":{\"n\":\"wrong\"},\"d\":3}", []string{"JSON.NUMINCRBY", "k", "$['b','a','a','c','d','b'].n", "2"}, "$14\r\n[2,3,5,null,4]\r\n", "$49\r\n{\"a\":{\"n\":5},\"b\":{\"n\":4},\"c\":{\"n\":\"wrong\"},\"d\":3}\r\n"},
		{"{\"a\":{\"n\":1},\"b\":{},\"c\":{\"n\":\"wrong\"},\"d\":3}", []string{"JSON.STRAPPEND", "k", "$['b','a','c','d'].n", "\"!\""}, "*3\r\n:1\r\n$-1\r\n:6\r\n", "$52\r\n{\"a\":{\"n\":1},\"b\":{\"n\":\"!\"},\"c\":{\"n\":\"wrong!\"},\"d\":3}\r\n"},
		{"{\"n\":5000000000000000000}", []string{"JSON.NUMINCRBY", "k", "$['n','x','x']", "4000000000000000000"}, "$21\r\n[9000000000000000000]\r\n", "$25\r\n{\"n\":9000000000000000000}\r\n"},
		{"{\"n\":5000000000000000000,\"o\":{}}", []string{"JSON.NUMINCRBY", "k", "$['n','o'].x", "4000000000000000000"}, "$21\r\n[4000000000000000000]\r\n", "$55\r\n{\"n\":5000000000000000000,\"o\":{\"x\":4000000000000000000}}\r\n"},
		{"{\"n\":5000000000000000000,\"o\":{}}", []string{"JSON.NUMINCRBY", "k", "$['o','o'].n", "5000000000000000000"}, "-ERR numeric overflow\r\n", "$32\r\n{\"n\":5000000000000000000,\"o\":{}}\r\n"},
		{"{}", []string{"JSON.NUMINCRBY", "k", "$.x", "18446744073709551615"}, "$23\r\n[1.8446744073709552e19]\r\n", "$27\r\n{\"x\":1.8446744073709552e19}\r\n"},
		{"{}", []string{"JSON.NUMINCRBY", "k", "$.x", "1e400"}, "-ERR number out of range at line 1 column 5\r\n", "$2\r\n{}\r\n"},
		{"{}", []string{"JSON.NUMINCRBY", "k", "$.x", "1.0"}, "$5\r\n[1.0]\r\n", "$9\r\n{\"x\":1.0}\r\n"},
		{"-", []string{"JSON.NUMINCRBY", "k", "$.a", "1"}, "-ERR could not perform this operation on a key that doesn't exist\r\n", "$-1\r\n"},
		{"{\"a\":{},\"b\":{}}", []string{"JSON.ARRINSERT", "k", "a.c", "1", "2"}, "-ERR Path does not exist or not an array\r\n", "$15\r\n{\"a\":{},\"b\":{}}\r\n"},
		{"{\"a\":{},\"b\":{}}", []string{"JSON.ARRINSERT", "k", "$['a','b','a'].c.d", "0", "7", "8"}, "*3\r\n:2\r\n:2\r\n:4\r\n", "$49\r\n{\"a\":{\"c\":{\"d\":[7,8,7,8]}},\"b\":{\"c\":{\"d\":[7,8]}}}\r\n"},
		{"{\"a\":[{\"x\":1},{\"x\":2},{}]}", []string{"JSON.STRAPPEND", "k", "..s", "\"q\""}, ":1\r\n", "$57\r\n{\"a\":[{\"x\":1,\"s\":\"q\"},{\"x\":2,\"s\":\"q\"},{\"s\":\"q\"}],\"s\":\"q\"}\r\n"},
		{"{\"a\":[{\"x\":1},{\"x\":2},{}]}", []string{"JSON.ARRAPPEND", "k", "$..t", "1"}, "*4\r\n:1\r\n:1\r\n:1\r\n:1\r\n", "$57\r\n{\"a\":[{\"x\":1,\"t\":[1]},{\"x\":2,\"t\":[1]},{\"t\":[1]}],\"t\":[1]}\r\n"},
		{"{\"a\":{}}", []string{"JSON.MSET", "k", "$.a.b", "1", "k", "$..b.c", "4"}, "+OK\r\n", "$25\r\n{\"a\":{\"b\":1},\"b\":{\"c\":4}}\r\n"},
		{"{\"a\":{}}", []string{"JSON.MSET", "k", "$..a.a", "1", "k", "$.z", "2"}, "$-1\r\n", "$14\r\n{\"a\":{},\"z\":2}\r\n"},
		{"{\"a\":3}", []string{"JSON.MSET", "k", "$.*.n", "1", "k", "$.z", "2"}, "-Err wrong static path\r\n", "$7\r\n{\"a\":3}\r\n"},
		{"{\"a\":3}", []string{"JSON.MSET", "k", "$.z", "2", "k", "$.*.n", "1"}, "$-1\r\n", "$13\r\n{\"a\":3,\"z\":2}\r\n"},
		{"{\"a\":{}}", []string{"JSON.MSET", "k", "$", "{\"q\":{}}", "k", "$.q.r.s", "1"}, "+OK\r\n", "$19\r\n{\"q\":{\"r\":{\"s\":1}}}\r\n"},
		{"-", []string{"JSON.MSET", "k", "$.a.b", "1", "k", "$.a.b.e", "3"}, "$-1\r\n", "$13\r\n{\"a\":{\"b\":1}}\r\n"},
	} {
		runJSONAuto(t, router, st, "DEL", "k")
		if c.doc != "-" {
			runJSONAuto(t, router, st, "JSON.SET", "k", "$", c.doc)
		}
		if got, _ := runJSONAuto(t, router, st, c.args...); got != c.reply {
			t.Errorf("%s on %s = %q, want %q", strings.Join(c.args, " "), c.doc, got, c.reply)
		}
		if got, _ := runJSONAuto(t, router, st, "JSON.GET", "k"); got != c.after {
			t.Errorf("%s on %s left %q, want %q", strings.Join(c.args, " "), c.doc, got, c.after)
		}
	}
}

// With the setting off nothing is created and the replies are the ones
// CacheStorm always gave (Redis 8.2's).
func TestJSONAutoCreateOffCreatesNothing(t *testing.T) {
	setJSONAutoCreate(t, false)
	router := jsonAutoCreateRouter()
	st := store.NewStore()
	for _, c := range []struct {
		doc   string
		args  []string
		reply string
	}{
		{`{"a":{}}`, []string{"JSON.SET", "k", "$.a.b.c", "5"}, "$-1\r\n"},
		{"-", []string{"JSON.SET", "k", "$.a.b", "1"}, "-ERR new objects must be created at the root\r\n"},
		{"-", []string{"JSON.MERGE", "k", "$.a.b", "1"}, "-ERR new objects must be created at the root\r\n"},
		{"-", []string{"JSON.MSET", "k", "$.a.b", "1"}, "-ERR new objects must be created at the root\r\n"},
		{`{"p":{},"q":{}}`, []string{"JSON.SET", "k", "$.*.n", "1"}, "-Err wrong static path\r\n"},
		{`{"p":{},"q":{"n":3}}`, []string{"JSON.SET", "k", "..n", "1"}, "-Err wrong static path\r\n"},
		{`{"a":{}}`, []string{"JSON.NUMINCRBY", "k", "$.a.b.c", "5"}, "$2\r\n[]\r\n"},
		{`{"a":{}}`, []string{"JSON.STRAPPEND", "k", "$.a.b", `"x"`}, "*0\r\n"},
		{`{"a":{}}`, []string{"JSON.ARRAPPEND", "k", "$.a.b", "1"}, "*0\r\n"},
		{`{"a":{}}`, []string{"JSON.ARRINSERT", "k", "a.b", "0", "1"}, "-ERR Path does not exist or not an array\r\n"},
	} {
		runJSONAuto(t, router, st, "DEL", "k")
		if c.doc != "-" {
			runJSONAuto(t, router, st, "JSON.SET", "k", "$", c.doc)
		}
		before, _ := runJSONAuto(t, router, st, "JSON.GET", "k")
		if got, _ := runJSONAuto(t, router, st, c.args...); got != c.reply {
			t.Errorf("%s = %q, want %q", strings.Join(c.args, " "), got, c.reply)
		}
		if after, _ := runJSONAuto(t, router, st, "JSON.GET", "k"); after != before {
			t.Errorf("%s changed %q to %q", strings.Join(c.args, " "), before, after)
		}
	}
}

// Depth limits, checked against Redis 8.12: a created chain may not make
// the document 128 levels deep, and nothing is created when one target
// cannot fit, even when the others could.
func TestJSONAutoCreateDepthLimit(t *testing.T) {
	setJSONAutoCreate(t, true)
	router := jsonAutoCreateRouter()
	st := store.NewStore()
	chain := func(n int) string { return "$" + strings.Repeat(".a", n) }
	const tooDeep = "-ERR recursion limit exceeded\r\n"
	for _, c := range []struct {
		doc   string
		args  []string
		reply string
	}{
		{"-", []string{"JSON.SET", "k", chain(127), "1"}, "+OK\r\n"},
		{"-", []string{"JSON.SET", "k", chain(128), "1"}, tooDeep},
		{"-", []string{"JSON.SET", "k", chain(127), "{}"}, tooDeep},
		{"-", []string{"JSON.MSET", "k", chain(128), "1"}, tooDeep},
		{"{}", []string{"JSON.SET", "k", chain(127), "1"}, "+OK\r\n"},
		{"{}", []string{"JSON.SET", "k", chain(127), "[]"}, tooDeep},
		{"{}", []string{"JSON.SET", "k", chain(200), "1"}, tooDeep},
		{"{}", []string{"JSON.NUMINCRBY", "k", chain(127), "1"}, "$3\r\n[1]\r\n"},
		{"{}", []string{"JSON.ARRAPPEND", "k", chain(126), "1"}, "*1\r\n:1\r\n"},
		{"{}", []string{"JSON.ARRAPPEND", "k", chain(126), "[1]"}, tooDeep},
		{"{}", []string{"JSON.ARRINSERT", "k", chain(126), "0", "[1]"}, tooDeep},
		// The deep branch fails the shallow one too.
		{`{"shallow":{},"deep":` + strings.Repeat(`{"c":`, 70) + "{}" + strings.Repeat("}", 70) + "}",
			[]string{"JSON.SET", "k", "$..*" + strings.Repeat(".x", 60), "5"}, tooDeep},
		// MSET answers nil for a triplet that cannot fit and writes the
		// others (checked below).
		{"{}", []string{"JSON.MSET", "k", chain(128), "1", "k", "$.z", "2"}, "$-1\r\n"},
	} {
		runJSONAuto(t, router, st, "DEL", "k")
		if c.doc != "-" {
			runJSONAuto(t, router, st, "JSON.SET", "k", "$", c.doc)
		}
		before, _ := runJSONAuto(t, router, st, "JSON.GET", "k")
		got, _ := runJSONAuto(t, router, st, c.args...)
		if got != c.reply {
			t.Errorf("%s %s = %q, want %q", c.args[0], c.args[2][:min(len(c.args[2]), 20)], got, c.reply)
		}
		if after, _ := runJSONAuto(t, router, st, "JSON.GET", "k"); got == tooDeep && after != before {
			t.Errorf("%s %s failed but changed the document", c.args[0], c.args[2][:min(len(c.args[2]), 20)])
		}
	}
	if got, _ := runJSONAuto(t, router, st, "JSON.GET", "k", "$.z"); got != "$3\r\n[2]\r\n" {
		t.Errorf("MSET's other triplet: %q", got)
	}
}

// A write that creates something is recorded as the documents it left,
// so that replicas and the AOF converge whatever their own setting; one
// that creates nothing is recorded as itself.
func TestJSONAutoCreatePropagatesDocuments(t *testing.T) {
	setJSONAutoCreate(t, true)
	router := jsonAutoCreateRouter()
	st := store.NewStore()
	set := func(key, doc string) []ExecutedCommand {
		return []ExecutedCommand{{Name: "JSON.SET", Args: bytesArgs(key, "$", doc)}}
	}
	for _, c := range []struct {
		doc  string
		args []string
		want []ExecutedCommand // nil: the command itself, empty: nothing
	}{
		{"-", []string{"JSON.SET", "k", "$.a.b", "1"}, set("k", `{"a":{"b":1}}`)},
		{"-", []string{"JSON.SET", "k", "$", "1"}, nil},
		{`{"a":{}}`, []string{"JSON.SET", "k", "$.a.b.c", "5"}, set("k", `{"a":{"b":{"c":5}}}`)},
		{`{"a":{"b":1}}`, []string{"JSON.SET", "k", "$.a.b", "5"}, nil},
		// Nothing changed: nothing recorded (the setting off would answer
		// with an error).
		{`{"p":{"n":1},"q":{"n":1}}`, []string{"JSON.SET", "k", "$.*.n", "5", "NX"}, []ExecutedCommand{}},
		{`{"a":{"b":1}}`, []string{"JSON.SET", "k", "..zz", "5", "XX"}, []ExecutedCommand{}},
		{`{"a":{"b":1},"c":{}}`, []string{"JSON.SET", "k", "..b", "5"}, set("k", `{"a":{"b":5},"c":{"b":5},"b":5}`)},
		{`{"a":{"b":1}}`, []string{"JSON.SET", "k", "..b", "5", "XX"}, set("k", `{"a":{"b":5}}`)},
		{`{"a":{}}`, []string{"JSON.MERGE", "k", "$.a.b", `{"c":1}`}, set("k", `{"a":{"b":{"c":1}}}`)},
		{`{"a":{}}`, []string{"JSON.NUMINCRBY", "k", "$.a.n", "2"}, set("k", `{"a":{"n":2}}`)},
		{`{"a":{"n":1}}`, []string{"JSON.NUMINCRBY", "k", "$.a.n", "2"}, nil},
		{`{"a":{}}`, []string{"JSON.STRAPPEND", "k", "$.a.s", `"x"`}, set("k", `{"a":{"s":"x"}}`)},
		{`{"a":{}}`, []string{"JSON.ARRAPPEND", "k", "$.a.l", "1"}, set("k", `{"a":{"l":[1]}}`)},
		{`{"a":{}}`, []string{"JSON.ARRINSERT", "k", "$.a.l", "0", "1"}, set("k", `{"a":{"l":[1]}}`)},
		{`{"a":{"l":[]}}`, []string{"JSON.ARRINSERT", "k", "$.a.l", "0", "1"}, nil},
		{"-", []string{"JSON.MSET", "k", "$.a", "1", "k", "$.b", "2"},
			[]ExecutedCommand{{Name: "JSON.MSET", Args: bytesArgs("k", "$", `{"a":1,"b":2}`)}}},
		{`{"a":1}`, []string{"JSON.MSET", "k", "$.a", "2"}, nil},
		{`{"a":1}`, []string{"JSON.MSET", "k", "$.b.c", "2", "j", "$", "3"},
			[]ExecutedCommand{{Name: "JSON.MSET", Args: bytesArgs("k", "$", `{"a":1,"b":{"c":2}}`, "j", "$", "3")}}},
	} {
		runJSONAuto(t, router, st, "DEL", "k", "j")
		if c.doc != "-" {
			runJSONAuto(t, router, st, "JSON.SET", "k", "$", c.doc)
		}
		_, ctx := runJSONAuto(t, router, st, c.args...)
		got, set := ctx.Propagation()
		if c.want == nil {
			if set {
				t.Errorf("%v recorded as %v, want itself", c.args, got)
			}
			continue
		}
		if !set || len(got) != len(c.want) {
			t.Errorf("%v recorded as %v (%v), want %v", c.args, got, set, c.want)
			continue
		}
		for i := range got {
			if got[i].Name != c.want[i].Name || !equalByteArgs(got[i].Args, c.want[i].Args) {
				t.Errorf("%v recorded %s %q, want %s %q", c.args, got[i].Name, got[i].Args, c.want[i].Name, c.want[i].Args)
			}
		}
	}
}

func equalByteArgs(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

// Both settings are CONFIG parameters, yes/no as Redis 8.12 takes them.
func TestJSONAutoCreateConfig(t *testing.T) {
	setJSONAutoCreate(t, false)
	h := newLuaHarness(t)
	RegisterConfigCommands(h.router)
	saved := globalConfig.params
	t.Cleanup(func() {
		globalConfig.mu.Lock()
		globalConfig.params = saved
		globalConfig.mu.Unlock()
	})
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"CONFIG", "GET", "json-auto-create-deep-paths"}, "$2\r\nno"},
		{[]string{"CONFIG", "GET", "json-legacy-rdb-depth-limit"}, "$2\r\nno"},
		{[]string{"CONFIG", "SET", "json-auto-create-deep-paths", "maybe"}, "-ERR CONFIG SET failed (possibly related to argument 'json-auto-create-deep-paths') - argument must be 'yes' or 'no'"},
		{[]string{"CONFIG", "SET", "json-auto-create-deep-paths", "YES"}, "+OK"},
		{[]string{"CONFIG", "GET", "json-auto-create-deep-paths"}, "$3\r\nyes"},
		{[]string{"CONFIG", "SET", "json-legacy-rdb-depth-limit", "yes"}, "+OK"},
		{[]string{"CONFIG", "GET", "json-legacy-rdb-depth-limit"}, "$3\r\nyes"},
	} {
		if got := h.do(c.args...); !strings.Contains(got, c.want) {
			t.Errorf("%v: %q, want %q", c.args, got, c.want)
		}
	}
	if !jsonAutoCreate.Load() {
		t.Error("CONFIG SET json-auto-create-deep-paths yes left auto-creation off")
	}
	h.do("CONFIG", "SET", "json-auto-create-deep-paths", "no", "json-legacy-rdb-depth-limit", "no")
	if jsonAutoCreate.Load() {
		t.Error("CONFIG SET json-auto-create-deep-paths no left auto-creation on")
	}
}
