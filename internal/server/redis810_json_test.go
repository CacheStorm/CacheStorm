package server

import "testing"

// The replies in these tests are Redis 8.10.3's (RedisJSON 8.10), checked
// command by command; where Redis 8.2 differs the comment says so.

func jsonExpect(t *testing.T, c *replClient) func(want string, args ...string) {
	return func(want string, args ...string) {
		t.Helper()
		if got := c.str(args...); got != want {
			t.Fatalf("%q = %q, want %q", args, got, want)
		}
	}
}

// JSON.GET and JSON.ARRPOP's FORMAT: STRING (JSON text), STRINGS
// (ARRPOP's default), and on RESP3 EXPAND1 (a match per element, nested
// values as JSON text) and EXPAND (native RESP3 values). Redis 8.2 has
// these too.
func TestJSONReplyFormats(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := jsonExpect(t, c)
	expect("OK", "JSON.SET", "k", "$", `{"a":1,"b":"x","c":[1,2.5,{"d":null,"e":true}],"f":{"g":[],"h":{}},"i":-0.0,"k":18446744073709551615}`)
	expect("OK", "JSON.SET", "arr", "$", `[1,"two",[3,{"x":4}],{"y":[5]},null,true,2.5]`)
	expect("ERR:ERR FORMAT argument is not supported on RESP2", "JSON.GET", "k", "FORMAT", "EXPAND")
	expect("ERR:ERR FORMAT argument is not supported on RESP2", "JSON.ARRPOP", "arr", "FORMAT", "EXPAND1", "$")

	c.do("HELLO", "3")
	expect("[[{a:1 b:x c:[1 ,2.5 {d:<null> e:true}] f:{g:[] h:{}} i:,-0 k:,18446744073709552000}]]", "JSON.GET", "k", "FORMAT", "EXPAND")
	expect(`[[{"a":1,"b":"x","c":[1,2.5,{"d":null,"e":true}],"f":{"g":[],"h":{}},"i":-0.0,"k":18446744073709551615}]]`, "JSON.GET", "k", "FORMAT", "EXPAND1")
	expect("[[[1 ,2.5 {d:<null> e:true}]] [1]]", "JSON.GET", "k", "$.c", "$.a", "FORMAT", "EXPAND")
	expect(`{"a":1,"b":"x","c":[1,2.5,{"d":null,"e":true}],"f":{"g":[],"h":{}},"i":-0.0,"k":18446744073709551615}`, "JSON.GET", "k", "FORMAT", "STRING")
	expect("ERR:ERR wrong reply format", "JSON.GET", "k", "FORMAT", "STRINGS")
	// The FORMAT word is matched in any case, its value exactly.
	expect("ERR:ERR wrong reply format", "JSON.GET", "k", "format", "expand")
	expect("ERR:ERR wrong reply format", "JSON.GET", "k", "FORMAT", "bogus")
	expect("[[1]]", "JSON.GET", "k", ".a", "FORMAT", "EXPAND")
	expect("<null>", "JSON.GET", "nokey", "FORMAT", "EXPAND")
	expect("[[]]", "JSON.GET", "k", "$.zz", "FORMAT", "EXPAND1")

	expect("[[3 {x:4}]]", "JSON.ARRPOP", "arr", "FORMAT", "EXPAND", "$", "2")
	expect(`[{"y":[5]}]`, "JSON.ARRPOP", "arr", "FORMAT", "EXPAND1", "$", "2")
	expect("[1]", "JSON.ARRPOP", "arr", "FORMAT", "STRINGS", "$", "0")
	expect("ERR:ERR wrong reply format", "JSON.ARRPOP", "arr", "FORMAT", "STRING", "$")
	expect("ERR:Legacy paths are supported only with FORMAT STRINGS", "JSON.ARRPOP", "arr", "FORMAT", "EXPAND", ".", "0")
	// FORMAT with nothing after it is the path.
	expect("ERR:ERR Path does not exist or not an array", "JSON.ARRPOP", "arr", "FORMAT")
}

// JSON.SET and JSON.MERGE's FORMAT JSON|STRING|BSON (Redis 8.2 has it),
// RedisJSON's order of checks (options, the key's type, the value, then
// the path), and a new document from JSON.MERGE kept as given.
func TestJSONSetFormat(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := jsonExpect(t, c)
	expect("OK", "SET", "w", "v")
	expect("OK", "JSON.SET", "k", "$", `{"a":1}`, "FORMAT", "JSON")
	expect("OK", "JSON.SET", "k", "$", `"s"`, "format", "STRING")
	expect("ERR:ERR wrong format", "JSON.SET", "k", "$", "1", "FORMAT", "json")
	expect("ERR:ERR wrong number of arguments for 'json.set' command", "JSON.SET", "k", "$", "1", "FORMAT")
	expect("ERR:ERR syntax error", "JSON.SET", "k", "$", "1", "NX", "XX")
	expect("ERR:failed to fill whole buffer", "JSON.SET", "k", "$", "1", "FORMAT", "JSON", "FORMAT", "BSON")
	expect("ERR:Existing key has wrong Redis type", "JSON.SET", "w", "$", "bad")
	expect("ERR:ERR new objects must be created at the root", "JSON.SET", "nk", "$[bad", "1")
	expect("ERR:expected value at line 1 column 1", "JSON.SET", "nk", "$.a", "bad")
	expect("<null>", "JSON.SET", "nk", "$", "1", "XX", "FORMAT", "JSON")
	// BSON: the first element's value, as relaxed extended JSON.
	bson := "\x1c\x00\x00\x00\x07id\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x10n\x00\x05\x00\x00\x00\x00"
	expect("OK", "JSON.SET", "b", "$", bson, "FORMAT", "BSON")
	expect(`{"$oid":"0102030405060708090a0b0c"}`, "JSON.GET", "b")
	expect(`ERR:malformed value: "document length incorrect"`, "JSON.SET", "b", "$", `{"a":1}`, "FORMAT", "BSON")

	expect("ERR:ERR syntax error", "JSON.MERGE", "k", "$", `{"b":2}`, "FORMAT", "JSON", "extra")
	expect("ERR:ERR syntax error", "JSON.MERGE", "k", "$", `{"b":2}`, "NX")
	expect("ERR:Existing key has wrong Redis type", "JSON.MERGE", "w", "$", "bad")
	expect("OK", "JSON.MERGE", "m", "$", `{"b":1,"a":null,"c":{"d":null}}`)
	expect(`{"b":1,"a":null,"c":{"d":null}}`, "JSON.GET", "m")
}

// RedisJSON reads most arguments as UTF-8 text and refuses the others; a
// read command's path that is not text counts as no path (the root), and
// JSON.GET stops reading arguments at the first one.
func TestJSONTextArguments(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := jsonExpect(t, c)
	const notText = "ERR:Couldn't parse as UTF-8 string"
	expect("OK", "JSON.SET", "j", "$", `{"a":"v","b":true,"r":[1,2]}`)
	expect(notText, "JSON.SET", "j", "$.a", "\"\xff\"")
	expect(notText, "JSON.SET", "j", "$", "1", "N\xff")
	expect(`{"a":"v","b":true,"r":[1,2]}`, "JSON.GET", "j", "$.a\xff")
	expect(`["v"]`, "JSON.GET", "j", "$.a", "$.b\xff")
	expect(notText, "JSON.GET", "j", "INDENT", "x\xff")
	expect(`{"a":"v","b":true,"r":[1,2]}`, "JSON.GET", "j", "INDENT\xff", "x")
	expect("object", "JSON.TYPE", "j", "$.r\xff")
	expect("ERR:ERR Path does not exist or not an array", "JSON.ARRLEN", "j", "$.r\xff")
	expect(notText, "JSON.MGET", "j", "$.a\xff")
	expect(notText, "JSON.NUMINCRBY", "j", "$.r[0]", "1\xff")
	expect(notText, "JSON.DEL", "j", "$.zz\xff")
	expect(notText, "JSON.ARRAPPEND", "j", "$.r", "1\xff")
	expect(notText, "JSON.MSET", "j", "$.a\xff", "1")
	// FORMAT followed by something that is not text is ARRPOP's path.
	expect("ERR:ERR Path does not exist or not an array", "JSON.ARRPOP", "j", "FORMAT", "\xff", "0")
	expect(`{"a":"v","b":true,"r":[1,2]}`, "JSON.GET", "j")
	expect("OK", "JSON.SET", "k\xff", "$", "1")
}

// Behaviour Redis 8.10's RedisJSON changed from 8.2's, which CacheStorm
// follows: JSON.MSET replies nil unless every path was written, a filter
// tests only the children of an array or object, integer arithmetic does
// not wrap around, and ARRINSERT, ARRPOP and ARRTRIM edit overlapping
// matches deepest first so each path stays valid.
func TestJSON810Writes(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := jsonExpect(t, c)
	expect("OK", "SET", "w", "v")
	expect("OK", "JSON.SET", "one", "$", "1")
	expect("OK", "JSON.SET", "two", "$", "{}")
	expect("<null>", "JSON.MSET", "one", "$", "3.5", "two", "$.b.c", "{}")
	expect("3.5", "JSON.GET", "one")
	expect("OK", "JSON.MSET", "one", "$", "2", "two", "$.b", "{}")
	expect("ERR:Existing key has wrong Redis type", "JSON.MSET", "w", "$", "1")
	expect("ERR:ERR new objects must be created at the root", "JSON.MSET", "nk", "$.a", "1")

	// JSON.STRAPPEND reads its value only for a string it matched (8.2
	// too).
	expect("OK", "JSON.SET", "s", "$", `{"a":"x","n":1}`)
	expect("[]", "JSON.STRAPPEND", "s", "$.zz", "bad")
	expect("ERR:ERR expected value at line 1 column 1", "JSON.STRAPPEND", "s", "$.a", "bad")
	expect("ERR:WRONGTYPE wrong type of path value - expected string", "JSON.STRAPPEND", "s", "$.a", "1")
	expect("[2]", "JSON.STRAPPEND", "s", "$.a", `"y"`)

	// Redis 8.2: [5] and [5,5,5,5,5,5,5,5].
	expect("OK", "JSON.SET", "q", "$", `{"a":5,"c":[5,1],"d":{"e":5,"f":0}}`)
	expect("[]", "JSON.GET", "q", "$.a[?(@>1)]")
	expect("[5,5,5]", "JSON.GET", "q", "$..[?(@>1)]")

	// Redis 8.2 wrapped the first to -9223372036854775808; inside an array
	// of integers only the result may grow into a u64.
	expect("OK", "JSON.SET", "o", "$", `{"x":9223372036854775807,"r":[9223372036854775807],"u":[18446744073709551615],"m":[1,"x"]}`)
	expect("ERR:ERR numeric overflow", "JSON.NUMINCRBY", "o", "$.x", "1")
	expect("[9223372036854775808]", "JSON.NUMINCRBY", "o", "$.r[0]", "1")
	expect("ERR:ERR numeric overflow", "JSON.NUMINCRBY", "o", "$.u[0]", "1")
	expect("[18446744073709551614]", "JSON.NUMINCRBY", "o", "$.u[0]", "-1")
	expect("[9223372036854775807]", "JSON.NUMMULTBY", "o", "$.m[0]", "9223372036854775807")
	expect("ERR:ERR numeric overflow", "JSON.NUMPOWBY", "o", "$.m[0]", "-1")
	expect(`{"x":9223372036854775807,"r":[9223372036854775808],"u":[18446744073709551614],"m":[9223372036854775807,"x"]}`, "JSON.GET", "o")

	// Redis 8.2 failed these ("ERR Path does not exist" or WRONGTYPE).
	const nested = "[[[1,2,3],[4]],[5,6]]"
	expect("OK", "JSON.SET", "t", "$", nested)
	expect("[1 1 2 0 <null> <null> <null> <null> <null> <null>]", "JSON.ARRTRIM", "t", "$..*", "1", "-1")
	expect("[[[]],[6]]", "JSON.GET", "t")
	expect("OK", "JSON.SET", "t", "$", nested)
	expect("[[2,3] 5 1 4 <null> <null> <null> <null> <null> <null>]", "JSON.ARRPOP", "t", "$..*", "0")
	expect("[[[]],[6]]", "JSON.GET", "t")
	expect("OK", "JSON.SET", "t", "$", nested)
	expect("[3 3 4 2 <null> <null> <null> <null> <null> <null>]", "JSON.ARRINSERT", "t", "$..*", "0", "9")
	expect("[[9,[9,1,2,3],[9,4]],[9,5,6]]", "JSON.GET", "t")
}

// RedisJSON reads numbers with serde_json's fast float parser, which can
// land a unit off the nearest double, and keeps -0 as a float (8.2 too).
func TestJSONNumberParsing(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := jsonExpect(t, c)
	expect("OK", "JSON.SET", "n", "$", "[-0,120.00000000465661,9007199254740993.0,1e-400]")
	expect("[-0.0,120.0000000046566,9007199254740994.0,0.0]", "JSON.GET", "n")
	expect("ERR:number out of range at line 1 column 12", "JSON.SET", "n", "$", "1e99999999999")
}

// RedisJSON 8.10's JSONPath (Redis 8.2 refused or misread most of these):
// the unquoted key charset, spacing between tokens, negation, word
// operators, literals, functions, methods, ~ and computed expressions
// that only JSON.GET, JSON.MGET and JSON.RESP answer, and pest's error
// texts, positions counted in the path as rewritten from legacy syntax.
func TestJSONPath810(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	expect := jsonExpect(t, c)
	const projection = "ERR:ERR computed/projection expressions are only supported by JSON.GET/JSON.MGET/JSON.RESP"
	expect("OK", "JSON.SET", "d", "$", `{"a":[1,2,3],"b":{"y":1,"x":"s"},"c":"str","aé":1,"in":5,"f":[1.5,2.25],"n":null}`)

	expect("ERR:Error occurred at position 3, Error at position 3: expected one of the following: EOI, add, sub, mul, div, rem, postfix_method, get_keys_op, '..'", "JSON.GET", "d", "$.aé")
	expect("ERR:Error occurred at position 2, Error at position 2: expected one of the following: '<string>[,<string>,...]', '<number>', ['start:end:steps'], '*'", "JSON.GET", "d", "$[bad")
	expect("ERR:ERR Path does not exist", "JSON.GET", "d", "$a")
	expect("ERR:Error occurred at position 2, Error at position 2: expected one of the following: <string>, function_name, '*'", "JSON.GET", "d", "")
	expect("ERR:Error occurred at position 6, Error at position 6: expected one of the following: pos_number", "JSON.GET", "d", "$.a[::-1]")
	expect("ERR:Error occurred at position 12, Error at position 12: expected one of the following: EOI, add, sub, mul, div, rem, postfix_method", "JSON.GET", "d", "$.a.first() == 1")
	expect("ERR:Error occurred at position 4, Error at position 4: expected one of the following: EOI, add, sub, mul, div, rem", "JSON.GET", "d", "$.a~b")
	expect("ERR:Error occurred at position 9, Error at position 9: expected one of the following: arith_factor", "JSON.GET", "d", "$[?@.a > ]")

	expect("[[1,2,3]]", "JSON.GET", "d", "$. a")
	expect("[1,3]", "JSON.GET", "d", "$.a[ 0 , 2 ]")
	expect("[1,3]", "JSON.GET", "d", "$.a[?@ in [1,3]]")
	expect("[1]", "JSON.GET", "d", "$.a[?(!(@ > 1))]")
	expect(`[[1,2,3],"str"]`, "JSON.GET", "d", "$[?@ size 3]")
	expect(`[{"y":1,"x":"s"}]`, "JSON.GET", "d", `$[?@ == {"y":1,"x":"s"}]`)
	expect("[[1,2,3]]", "JSON.GET", "d", "$[?@ anyof [2,9]]")
	expect(`[2,"s",1.5,2.25]`, "JSON.GET", "d", `$.*[?@ =~ "^s" || @ > 1 && @ < 3]`)

	expect(`["y","x"]`, "JSON.GET", "d", "$.b~")
	expect(`["a","b","c","aé","in","f","n"]`, "JSON.GET", "d", "$~")
	expect("[3]", "JSON.GET", "d", "$.a.length()")
	expect("[4]", "JSON.GET", "d", "length($.a) + 1")
	expect("[3.75]", "JSON.GET", "d", "$.f.sum()")
	expect("[2.0]", "JSON.GET", "d", "$.a.avg()")
	expect("[9]", "JSON.GET", "d", "($.a[0] + $.a[1]) * 3")
	expect("[]", "JSON.GET", "d", "$.a[0] / 0")
	expect("[6]", "JSON.GET", "d", "in + 1") // legacy: $.in + 1
	expect(`[1,2,3,"z"]`, "JSON.GET", "d", `$.a.append("z")`)
	expect(`["str!"]`, "JSON.GET", "d", `concat($.c, "!")`)
	// Several paths leave out one that does not parse.
	expect(`{"$.a":[[1,2,3]]}`, "JSON.GET", "d", "$.a", "$[bad")
	expect("[[3] <null>]", "JSON.MGET", "d", "nokey", "$.a.length()")
	expect("[<null>]", "JSON.MGET", "d", "$[bad")
	expect("[y x]", "JSON.RESP", "d", "$.b.keys()")
	expect("[2.25]", "JSON.RESP", "d", "$.f.max()")

	// Other commands refuse a computed expression; most look at the key
	// before they parse the path.
	expect(projection, "JSON.TYPE", "d", "$.b.keys()")
	expect(projection, "JSON.TYPE", "nokey", "b.keys()")
	expect("<null>", "JSON.TYPE", "nokey", "$.b.keys()")
	expect("<null>", "JSON.TYPE", "d", "[bad")
	expect("<null>", "JSON.OBJLEN", "d", "[bad")
	expect(projection, "JSON.SET", "d", "$.a.length()", "1")
	expect("ERR:ERR could not perform this operation on a key that doesn't exist", "JSON.STRLEN", "nokey", "$[bad")
	expect("0", "JSON.DEL", "d", "($)")
	expect("ERR:Err path must end with object key to set", "JSON.SET", "d", "($)", "1", "NX")

	c.do("HELLO", "3")
	expect("[[,2.25]]", "JSON.GET", "d", "$.f.max()", "FORMAT", "EXPAND")
	expect(`[["y" "x"]]`, "JSON.GET", "d", "$.b~", "FORMAT", "EXPAND1")
}
