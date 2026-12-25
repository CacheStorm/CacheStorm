package store

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

// The expected texts were taken from Redis 8.2's RedisJSON.
func TestJSONParseAndFormatMatchRedisJSON(t *testing.T) {
	for _, c := range []struct{ in, out string }{
		{`[1.0, 1.5, 1e16, 1e15, 1.5e-5, 1e-6, 0.1, -0.0, 1E3, 9223372036854775808, -9223372036854775809, 1e300, 2.5e-300]`,
			`[1.0,1.5,1e16,1000000000000000.0,0.000015,1e-6,0.1,-0.0,1000.0,9223372036854775808,-9.223372036854776e18,1e300,2.5e-300]`},
		{`{"b":1,"a":2,"b":3}`, `{"b":3,"a":2}`},
		{"\"a\\u00e9\\u0001\\n\\t\\\"\\\\/<>&\\u2028x\"", "\"aé\\u0001\\n\\t\\\"\\\\/<>& x\""},
		{" { \"k\" : [ ] } ", `{"k":[]}`},
	} {
		n, err := ParseJSON(c.in)
		if err != nil {
			t.Fatalf("ParseJSON(%s): %v", c.in, err)
		}
		if got := string(AppendJSON(nil, n)); got != c.out {
			t.Errorf("format(%s) = %s, want %s", c.in, got, c.out)
		}
	}
	for _, c := range []struct{ in, err string }{
		{`x`, "expected value at line 1 column 1"},
		{`{"a":1`, "EOF while parsing an object at line 1 column 6"},
		{`[1,]`, "trailing comma at line 1 column 4"},
		{`01`, "invalid number at line 1 column 2"},
		{`nan`, "expected ident at line 1 column 2"},
		{`{`, "EOF while parsing an object at line 1 column 1"},
		{`1e400`, "number out of range at line 1 column 5"},
		{`1 2`, "trailing characters at line 1 column 3"},
		{`1e99999999999`, "number out of range at line 1 column 12"},
		{`[1,`, "EOF while parsing a value at line 1 column 3"},
		{`{"a":1,`, "EOF while parsing a value at line 1 column 7"},
		{`"\u12g4"`, "invalid escape at line 1 column 7"},
		{`"\ud800`, "EOF while parsing a string at line 1 column 7"},
		{`"\ud800x"`, "unexpected end of hex escape at line 1 column 8"},
		{`"\ud800\n"`, "unexpected end of hex escape at line 1 column 9"},
		{"\"a\nb\"", "control character (\\u0000-\\u001F) found while parsing a string at line 2 column 0"},
		// serde_json fails on the 128th bracket (Redis 8.2 and 8.12).
		{strings.Repeat("[", JSONMaxDepth+1), "recursion limit exceeded at line 1 column 128"},
		{strings.Repeat("[", JSONMaxDepth) + strings.Repeat("]", JSONMaxDepth), "recursion limit exceeded at line 1 column 128"},
	} {
		if _, err := ParseJSON(c.in); err == nil || err.Error() != c.err {
			t.Errorf("ParseJSON(%q) error = %v, want %q", c.in, err, c.err)
		}
	}
}

func TestJSONObjectRemoveMovesLastKey(t *testing.T) {
	n, _ := ParseJSON(`{"a":1,"b":2,"c":3,"d":4}`)
	n.Remove("a")
	n.Remove("c")
	if got := string(AppendJSON(nil, n)); got != `{"d":4,"b":2}` {
		t.Fatalf("after removals = %s", got)
	}
}

func TestJSONPathEvaluationOrder(t *testing.T) {
	doc, _ := ParseJSON(`{"a":{"b":[1,{"c":2}]},"x":[{"c":3},{"c":"str"}],"arr":[1,2,3,2]}`)
	for _, c := range []struct{ path, want string }{
		{"$..*", `[{"b":[1,{"c":2}]},[{"c":3},{"c":"str"}],[1,2,3,2],[1,{"c":2}],1,{"c":2},2,{"c":3},{"c":"str"},3,"str",1,2,3,2]`},
		{"$..c", `[2,3,"str"]`},
		{"$..[0]", `[1,{"c":3},1]`},
		{"$.x[?(@.c>=3 || @.c=='str')].c", `[3,"str"]`},
		{"$.x[?(@.c =~ 's.*')]", `[{"c":"str"}]`},
		{"$.arr[?(@>1)]", `[2,3,2]`},
		{"$.arr[-2:]", `[3,2]`},
		{"$.arr[::2]", `[1,3]`},
		{"$['a']['b'][-1]", `[{"c":2}]`},
		{"$.a['b','zz']", `[[1,{"c":2}]]`},
		{"a..c", `[2]`},
	} {
		p, err := ParseJSONPath(c.path)
		if err != nil {
			t.Fatalf("%s: %v", c.path, err)
		}
		arr := &JNode{Kind: JArray, Arr: []*JNode{}}
		for _, m := range p.Eval(doc) {
			arr.Arr = append(arr.Arr, m.Node)
		}
		if p.Legacy {
			arr.Arr = arr.Arr[:1]
		}
		if got := string(AppendJSON(nil, arr)); got != c.want {
			t.Errorf("%s = %s, want %s", c.path, got, c.want)
		}
	}
	if _, err := ParseJSONPath("$.a["); err == nil {
		t.Fatal("an unterminated bracket parsed")
	}
}

func TestJSONNumOpKeepsIntegers(t *testing.T) {
	num := func(s string) *JNode { n, _ := ParseJSON(s); return n }
	for _, c := range []struct {
		a, b     string
		op       JSONNumOpKind
		intArray bool
		want     string // "" for ErrJSONIntOverflow
	}{
		{"1", "1", JSONIncr, false, "2"},
		{"1", "1.5", JSONIncr, false, "2.5"},
		{"1.5", "1", JSONMult, false, "1.5"},
		// Redis 8.10 refuses what 8.2 wrapped around.
		{"9223372036854775807", "1", JSONIncr, false, ""},
		{"-9223372036854775808", "-1", JSONMult, false, ""},
		// In an integer array the result may grow into a u64.
		{"9223372036854775807", "1", JSONIncr, true, "9223372036854775808"},
		{"18446744073709551615", "-1", JSONIncr, true, "18446744073709551614"},
		{"18446744073709551615", "1", JSONIncr, true, ""},
		{"-5", "18446744073709551615", JSONIncr, true, "18446744073709551610"},
		// A u64 outside an integer array is a float to RedisJSON.
		{"18446744073709551615", "1", JSONIncr, false, "1.8446744073709552e19"},
		{"2", "10", JSONPowOp, false, "1024"},
		{"2", "-1", JSONPowOp, false, ""},
		{"2", "63", JSONPowOp, false, ""},
		{"2", "63", JSONPowOp, true, "9223372036854775808"},
		{"1", "4294967295", JSONPowOp, false, "1"},
		{"2", "4294967296", JSONPowOp, false, ""},
		{"4", "0.5", JSONPowOp, false, "2.0"},
	} {
		n, err := JSONNumOp(num(c.a), num(c.b), c.op, c.intArray)
		switch {
		case c.want == "":
			if !errors.Is(err, ErrJSONIntOverflow) {
				t.Errorf("%s op%d %s (int array %v) = %v %v, want overflow", c.a, c.op, c.b, c.intArray, n, err)
			}
		case err != nil || string(AppendJSON(nil, n)) != c.want:
			t.Errorf("%s op%d %s (int array %v) = %v %v, want %s", c.a, c.op, c.b, c.intArray, n, err, c.want)
		}
	}
}

func TestJSONIntArray(t *testing.T) {
	for doc, want := range map[string]bool{
		"[1,2,3]":                           true,
		"[-1,200,40000]":                    true,
		"[9223372036854775807,1]":           true,
		"[18446744073709551615,5]":          true,
		"[-1,18446744073709551615]":         false,
		"[127,18446744073709551615]":        false,
		"[255,18446744073709551615]":        true,
		"[63,255,9223372036854775808]":      false,
		"[18446744073709551615,-1]":         false,
		"[1,2.5]":                           false,
		"[1,\"x\"]":                         false,
		"[]":                                false,
		"[2.5]":                             false,
		"[4294967295,-2147483648]":          true,
		"[-9223372036854775808,4294967295]": true,
	} {
		n, err := ParseJSON(doc)
		if err != nil {
			t.Fatal(doc, err)
		}
		if got := JSONIntArray(n.Arr); got != want {
			t.Errorf("JSONIntArray(%s) = %v, want %v", doc, got, want)
		}
	}
}

// A stored document deeper than a command may set loads, but one that would
// exhaust the stack is an error.
func TestParseJSONValueNestsDeeper(t *testing.T) {
	deep := strings.Repeat("[", 300) + strings.Repeat("]", 300)
	if _, err := ParseJSON(deep); err == nil {
		t.Fatal("a command value nesting 300 levels parsed")
	}
	if _, err := ParseJSONValue([]byte(deep)); err != nil {
		t.Fatalf("a stored document nesting 300 levels: %v", err)
	}
	if _, err := ParseJSONValue([]byte(strings.Repeat("[", 10_000_000))); err == nil {
		t.Fatal("a stored document nesting 10 million levels parsed")
	}
}

func TestJObjectBuilder(t *testing.T) {
	const keys = 50
	b := NewJObjectBuilder(0)
	for round := range int64(2) {
		for i := range keys {
			b.Put("k"+strconv.Itoa(i), &JNode{Kind: JInt, Int: int64(i) + round*100})
		}
	}
	n := b.Node()
	if len(n.Keys) != keys || len(n.Vals) != keys {
		t.Fatalf("%d keys, %d values, want %d", len(n.Keys), len(n.Vals), keys)
	}
	for i, k := range n.Keys {
		if k != "k"+strconv.Itoa(i) || n.Vals[i].Int != int64(i)+100 {
			t.Errorf("member %d is %s: %d", i, k, n.Vals[i].Int)
		}
	}
}
