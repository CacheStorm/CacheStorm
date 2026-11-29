package store

import "testing"

// jsonPathGet answers like JSON.GET with one path: a computed expression or
// a JSONPath with the array of its values, a legacy path with its first
// match.
func jsonPathGet(t *testing.T, root *JNode, text string) string {
	t.Helper()
	p, err := ParseJSONPath(text)
	if err != nil {
		return "-" + err.Error()
	}
	arr := &JNode{Kind: JArray, Arr: []*JNode{}}
	if p.Projection {
		arr.Arr = append(arr.Arr, p.Compute(root)...)
		return string(AppendJSON(nil, arr))
	}
	matches := p.Eval(root)
	if p.Legacy {
		if len(matches) == 0 {
			return "-ERR Path does not exist"
		}
		return string(AppendJSON(nil, matches[0].Node))
	}
	for _, m := range matches {
		arr.Arr = append(arr.Arr, m.Node)
	}
	return string(AppendJSON(nil, arr))
}

// The replies are Redis 8.10.3's (RedisJSON 8.10), or 8.12.0's where its
// grammar changed an error, to JSON.GET k <path>: its
// pest grammar (charset, spacing, word operators, literals, negation,
// functions, methods, ~ and computed expressions) and its error texts.
func TestJSONPathMatchesRedisJSON810(t *testing.T) {
	root, err := ParseJSON(`{"a":[1,2,3],"b":{"y":1,"x":"s"},"c":"str","aé":1,"in":5,"f":[1.5,2.25],"n":null,"k\"q":1,"k'q":2," a":3}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, want string }{
		{"$.aé", "-Error occurred at position 3, Error at position 3: expected one of the following: EOI, add, sub, mul, div, rem, postfix_method, get_keys_op, '..'"},
		{"$[bad", "-Error occurred at position 2, Error at position 2: expected one of the following: '<string>[,<string>,...]', '<number>', ['start:end:steps'], '*'"},
		{"$a", "-ERR Path does not exist"},
		{"a", "[1,2,3]"},
		{".a", "[1,2,3]"},
		{"", "-Error occurred at position 2, Error at position 2: expected one of the following: <string>, function_name, '*'"},
		{".", "{\"a\":[1,2,3],\"b\":{\"y\":1,\"x\":\"s\"},\"c\":\"str\",\"aé\":1,\"in\":5,\"f\":[1.5,2.25],\"n\":null,\"k\\\"q\":1,\"k'q\":2,\" a\":3}"},
		{"$", "[{\"a\":[1,2,3],\"b\":{\"y\":1,\"x\":\"s\"},\"c\":\"str\",\"aé\":1,\"in\":5,\"f\":[1.5,2.25],\"n\":null,\"k\\\"q\":1,\"k'q\":2,\" a\":3}]"},
		{" $.a", "-ERR Path does not exist"},
		{"$.a", "[[1,2,3]]"},
		{"$. a", "[[1,2,3]]"},
		{"$ .a", "-ERR Path does not exist"},
		{"$.a[::-1]", "-Error occurred at position 6, Error at position 6: expected one of the following: pos_number"},
		{"$.a[::0]", "-Error occurred at position 6, Error at position 6: expected one of the following: pos_number"},
		{"$.a[1:]", "[2,3]"},
		{"$.a[:2]", "[1,2]"},
		{"$.a[::2]", "[1,3]"},
		{"$.a[-2:]", "[2,3]"},
		{"$.a[0:3:2]", "[1,3]"},
		{"$.a[-1]", "[3]"},
		{"$.a[-9]", "[1]"},
		{"$.a[9]", "[]"},
		{"$.a[0,0,-1]", "[1,1,3]"},
		{"$.a[99999999999999999999]", "[]"},
		{"$.a[-99999999999999999999]", "[1]"},
		{"$..", "-Error occurred at position 3, Error at position 3: expected one of the following: <string>, '*'"},
		{"$...a", "-Error occurred at position 3, Error at position 3: expected one of the following: <string>, '*'"},
		{"$.", "-Error occurred at position 2, Error at position 2: expected one of the following: <string>, function_name, '*'"},
		{"$[", "-Error occurred at position 2, Error at position 2: expected one of the following: '<string>[,<string>,...]', '<number>', ['start:end:steps'], '*'"},
		{"$[0", "-Error occurred at position 2, Error at position 2: expected one of the following: ['start:end:steps']"},
		{"$['a'", "-Error occurred at position 2, Error at position 2: expected one of the following: '<number>', ['start:end:steps']"},
		{"$['a',]", "-Error occurred at position 2, Error at position 2: expected one of the following: '<number>', ['start:end:steps']"},
		{"$[' a']", "[[1,2,3]]"},
		{"$['a ']", "[]"},
		{"$[\"k'q\"]", "[2]"},
		{"$['k\\'q']", "[2]"},
		{"$[\"k\\\"q\"]", "[1]"},
		{"$[?", "-Error occurred at position 3, Error at position 3: expected one of the following: '[?(filter_expression)]'"},
		// RedisJSON 8.12's grammar (8.10 said position 8, "arith_factor").
		{"$[?(@.a>", "-Error occurred at position 7, Error at position 7: expected one of the following: add, sub, mul, div, rem, postfix_method, get_keys_op, '..'"},
		{"$.in", "[5]"},
		{"$in", "-ERR Path does not exist"},
		{"in", "5"},
		{"$~", "[\"a\",\"b\",\"c\",\"aé\",\"in\",\"f\",\"n\",\"k\\\"q\",\"k'q\",\" a\"]"},
		{"$.b~", "[\"y\",\"x\"]"},
		{"$.b.keys()", "[\"y\",\"x\"]"},
		{"$.b ~", "[\"y\",\"x\"]"},
		{"$.b~~", "-Error occurred at position 4, Error at position 4: expected one of the following: EOI, add, sub, mul, div, rem"},
		{"$.b~.length()", "-Error occurred at position 4, Error at position 4: expected one of the following: EOI, add, sub, mul, div, rem"},
		{"$..*", "[[1,2,3],{\"y\":1,\"x\":\"s\"},\"str\",1,5,[1.5,2.25],null,1,2,3,1,2,3,1,\"s\",1.5,2.25]"},
		{"$..b", "[{\"y\":1,\"x\":\"s\"}]"},
		{"$..[0]", "[1,1.5]"},
		{"$.a[?@ > 1]", "[2,3]"},
		{"$.a[?(@ > 1) ]", "[2,3]"},
		{"$[?(@ in [1,5])]", "[1,5,1]"},
		{"$[?(@ nin [1,5])]", "[[1,2,3],{\"y\":1,\"x\":\"s\"},\"str\",[1.5,2.25],null,2,3]"},
		{"$[?@ == \"str\"]", "[\"str\"]"},
		{"$..[?(@ > 1)]", "[5,2,3,2,3,1.5,2.25]"},
		{"$[?@ size 3]", "[[1,2,3],\"str\"]"},
		{"$[?@ sizeof 2]", "[{\"y\":1,\"x\":\"s\"},[1.5,2.25]]"},
		{"$[?@ empty false]", "[[1,2,3],{\"y\":1,\"x\":\"s\"},\"str\",[1.5,2.25]]"},
		{"$[?@ empty true]", "[]"},
		{"$[?!(@ > 1)]", "[[1,2,3],{\"y\":1,\"x\":\"s\"},\"str\",1,[1.5,2.25],null,1]"},
		{"$[?(!@.x)]", "[[1,2,3],\"str\",1,5,[1.5,2.25],null,1,2,3]"},
		{"$.a[?@ > 1 && @ < 3 || @ == 1]", "[1,2]"},
		{"$.a[?@ > 1 || @ < 3 && @ == 1]", "[1,2,3]"},
		{"$[?@ subsetof [1,2,3,4]]", "[[1,2,3]]"},
		{"$[?@ anyof [3,9]]", "[[1,2,3]]"},
		{"$[?@ noneof [3,9]]", "[{\"y\":1,\"x\":\"s\"},\"str\",1,5,[1.5,2.25],null,1,2,3]"},
		{"$[?@ == [1,2,3]]", "[[1,2,3]]"},
		{"$[?@ == [1,2,3.0]]", "[]"},
		{"$[?@ == {\"y\":1,\"x\":\"s\"}]", "[{\"y\":1,\"x\":\"s\"}]"},
		{"$[?@.x =~ \"^s\"]", "[{\"y\":1,\"x\":\"s\"}]"},
		{"$[?match(@.x, \"s\")]", "[{\"y\":1,\"x\":\"s\"}]"},
		{"$[?search(@, \"t\")]", "[\"str\"]"},
		{"$[?length(@) == 3]", "[[1,2,3],\"str\"]"},
		{"$[?@.length() == 2]", "[{\"y\":1,\"x\":\"s\"},[1.5,2.25]]"},
		{"$[?count(@.*) > 1]", "[[1,2,3],{\"y\":1,\"x\":\"s\"},[1.5,2.25]]"},
		{"$[?@ + 1 > 5]", "-Error occurred at position 7, Error at position 7: expected one of the following: ge, gt, le, lt, eq, ne, re, in_op, nin_op, subsetof_op, anyof_op, noneof_op, size_op, empty_op, add, sub, mul, div, rem, postfix_method, get_keys_op, and, or, '..'"},
		{"$[?-@ < -4]", "[5]"},
		{"$[?@ % 2 == 1]", "-Error occurred at position 7, Error at position 7: expected one of the following: ge, gt, le, lt, eq, ne, re, in_op, nin_op, subsetof_op, anyof_op, noneof_op, size_op, empty_op, add, sub, mul, div, rem, postfix_method, get_keys_op, and, or, '..'"},
		{"$.a.length()", "[3]"},
		{"length($.a)", "[3]"},
		{"length($.c)", "[3]"},
		{"length(\"héllo\")", "[5]"},
		{"count($..*)", "[17]"},
		{"$.a.count()", "[1]"},
		{"value($.b)", "[{\"y\":1,\"x\":\"s\"}]"},
		{"$.a.first()", "[1]"},
		{"$.a.last()", "[3]"},
		{"$.a.index(-2)", "[2]"},
		{"$.a.index(1.9)", "[2]"},
		{"$.f.sum()", "[3.75]"},
		{"$.f.min()", "[1.5]"},
		{"$.f.max()", "[2.25]"},
		{"$.a.avg()", "[2.0]"},
		{"$.a.stddev()", "[0.816496580927726]"},
		{"$.c.concat(\"!\", $.b.x)", "[\"str!s\"]"},
		{"concat($.c, 1)", "[]"},
		{"ceiling($.f[0])", "[2]"},
		{"floor(-2.5)", "[-3]"},
		{"abs(-3)", "[3]"},
		{"(abs(-3))", "[3]"},
		{"$.a.append(9)", "[1,2,3,9]"},
		{"$.a.append($.a)", "[1,2,3,[1,2,3]]"},
		{"$.b.keys().append(1)", "[\"y\",\"x\",1]"},
		{"$.a[0] + 1", "[2]"},
		{"$.a[0] - 9223372036854775807 - 9", "[-9.223372036854776e18]"},
		{"(9223372036854775807 + 1)", "[9.223372036854776e18]"},
		{"(1 / 3)", "[0.3333333333333333]"},
		{"(2 / 2)", "[1.0]"},
		{"(10 % 3)", "[1]"},
		{"(-10 % 3)", "[-1]"},
		{"(10.5 % 3)", "[1.5]"},
		{"$.a[0] / 0", "[]"},
		{"(0.1 + 0.2)", "[0.30000000000000004]"},
		{"-$.a[0]", "[-1]"},
		{"- $.a[0]", "[-1]"},
		{"+$.a", "[]"},
		{"-$x", "-ERR Path does not exist"},
		{"($.a)", "[[1,2,3]]"},
		{"($..a)", "[[1,2,3]]"},
		{"(1 + 2)", "[3]"},
		{"1 + 2", "[]"},
		{"in + 1", "[6]"},
		{"[1,2].first()", "[]"},
		{"$.a.first() == 1", "-Error occurred at position 12, Error at position 12: expected one of the following: EOI, add, sub, mul, div, rem, postfix_method"},
		{"$.a~b", "-Error occurred at position 4, Error at position 4: expected one of the following: EOI, add, sub, mul, div, rem"},
		{"$[?@.a > ]", "-Error occurred at position 9, Error at position 9: expected one of the following: arith_factor"},
		{"$[?(@ == [1,)]", "-Error occurred at position 12, Error at position 12: expected one of the following: decimal, boolean_true, boolean_false, null, array_literal, object_literal"},
		{"$[?(@ == tru)]", "-Error occurred at position 9, Error at position 9: expected one of the following: arith_factor"},
		{"$[?(@ =)]", "-Error occurred at position 6, Error at position 6: expected one of the following: ge, gt, le, lt, eq, ne, re, in_op, nin_op, subsetof_op, anyof_op, noneof_op, size_op, empty_op, add, sub, mul, div, rem, postfix_method, get_keys_op, and, or, root"},
		{"$[?()]", "-Error occurred at position 4, Error at position 4: expected one of the following: arith_factor, '[?(filter_expression)]'"},
		{"$[?(length(@ > 1)]", "-Error occurred at position 13, Error at position 13: expected one of the following: root"},
		{"$.a.length(", "-Error occurred at position 11, Error at position 11: expected one of the following: arith_factor"},
		{"length(", "-Error occurred at position 7, Error at position 7: expected one of the following: decimal, from_current, from_root, boolean_true, boolean_false, null, array_literal, object_literal, function_name"},
		{"foo($.a)", "[]"},
		{"($.a", "-Error occurred at position 4, Error at position 4: expected one of the following: add, sub, mul, div, rem, postfix_method, get_keys_op, '..'"},
		{"($.a))", "-Error occurred at position 5, Error at position 5: expected one of the following: EOI, add, sub, mul, div, rem"},
		{"$.a +", "-Error occurred at position 5, Error at position 5: expected one of the following: arith_factor"},
		{"-", "-ERR Path does not exist"},
		{"$[1:2:3:4]", "-Error occurred at position 1, Error at position 1: expected one of the following: EOI, add, sub, mul, div, rem, postfix_method, get_keys_op, root"},
		{"$[-0]", "[]"},
		{"$[01]", "-Error occurred at position 2, Error at position 2: expected one of the following: ['start:end:steps']"},
		{"$[1.5]", "-Error occurred at position 2, Error at position 2: expected one of the following: ['start:end:steps']"},
		{"$[?@ == 01]", "-Error occurred at position 9, Error at position 9: expected one of the following: add, sub, mul, div, rem, postfix_method, get_keys_op, and, or"},
		{"$[?@ == 1.]", "-Error occurred at position 10, Error at position 10: expected one of the following: function_name"},
		{"$[?@ == 1e5]", "-Error occurred at position 9, Error at position 9: expected one of the following: add, sub, mul, div, rem, postfix_method, get_keys_op, and, or"},
	} {
		if got := jsonPathGet(t, root, c.path); got != c.want {
			t.Errorf("%q = %q, want %q", c.path, got, c.want)
		}
	}
}

// RedisJSON matches =~, match() and search() with Rust's regex crate, whose
// \d, \w and \s are Unicode classes (Redis 8.10.3's replies).
func TestJSONPathRegexMatchesRedisJSON810(t *testing.T) {
	root, err := ParseJSON(`{"s":["abc","ABC","a1","٣","x.y","a b","a b","a b","_","é","x-y","É","a\u000bb"]}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, want string }{
		{"$.s[?@ =~ \"\\\\d\"]", "[\"a1\",\"\u0663\"]"},
		{"$.s[?@ =~ \"\\\\D\"]", "[\"abc\",\"ABC\",\"a1\",\"x.y\",\"a b\",\"a\u00a0b\",\"a\u2003b\",\"_\",\"\u00e9\",\"x-y\",\"\u00c9\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"^\\\\w+$\"]", "[\"abc\",\"ABC\",\"a1\",\"\u0663\",\"_\",\"\u00e9\",\"\u00c9\"]"},
		{"$.s[?@ =~ \"^\\\\W\"]", "[]"},
		{"$.s[?@ =~ \"\\\\s\"]", "[\"a b\",\"a\u00a0b\",\"a\u2003b\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"\\\\S\\\\s\\\\S\"]", "[\"a b\",\"a\u00a0b\",\"a\u2003b\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"^[\\\\w]+$\"]", "[\"abc\",\"ABC\",\"a1\",\"\u0663\",\"_\",\"\u00e9\",\"\u00c9\"]"},
		{"$.s[?@ =~ \"^[\\\\d]$\"]", "[\"\u0663\"]"},
		{"$.s[?@ =~ \"^[^\\\\d]+$\"]", "[\"abc\",\"ABC\",\"x.y\",\"a b\",\"a\u00a0b\",\"a\u2003b\",\"_\",\"\u00e9\",\"x-y\",\"\u00c9\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"[\\\\s]\"]", "[\"a b\",\"a\u00a0b\",\"a\u2003b\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"[]a]\"]", "[\"abc\",\"a1\",\"a b\",\"a\u00a0b\",\"a\u2003b\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"[^]a]\"]", "[\"abc\",\"ABC\",\"a1\",\"\u0663\",\"x.y\",\"a b\",\"a\u00a0b\",\"a\u2003b\",\"_\",\"\u00e9\",\"x-y\",\"\u00c9\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"\\\\\\\\d\"]", "[]"},
		{"$.s[?match(@, \"\\\\w\\\\w\")]", "[\"a1\"]"},
		{"$.s[?@ =~ \"[\\\\w-]+\"]", "[\"abc\",\"ABC\",\"a1\",\"\u0663\",\"x.y\",\"a b\",\"a\u00a0b\",\"a\u2003b\",\"_\",\"\u00e9\",\"x-y\",\"\u00c9\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"^[\\\\D]+$\"]", "[\"abc\",\"ABC\",\"x.y\",\"a b\",\"a\u00a0b\",\"a\u2003b\",\"_\",\"\u00e9\",\"x-y\",\"\u00c9\",\"a\\u000bb\"]"},
		{"$.s[?@ =~ \"a{,3}\"]", "[]"},
		{"$.s[?@ =~ \"^.$\"]", "[\"\u0663\",\"_\",\"\u00e9\",\"\u00c9\"]"},
		{"$.s[?@ =~ \"(?i)\u00e9\"]", "[\"\u00e9\",\"\u00c9\"]"},
		{"$.s[?@ =~ \"\\\\bx\"]", "[\"x.y\",\"x-y\"]"},
	} {
		if got := jsonPathGet(t, root, c.path); got != c.want {
			t.Errorf("%q = %q, want %q", c.path, got, c.want)
		}
	}
}
