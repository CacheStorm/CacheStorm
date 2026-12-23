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

// The values are Redis 8.10.3's and 8.12.0's replies to JSON.GET k <path>:
// key characters, spacing, word operators, literals, negation, functions,
// methods, ~ and computed expressions. They refuse the same paths; the error
// texts are ours.
func TestJSONPathMatchesRedis(t *testing.T) {
	root, err := ParseJSON(`{"a":[1,2,3],"b":{"y":1,"x":"s"},"c":"str","aé":1,"in":5,"f":[1.5,2.25],"n":null,"k\"q":1,"k'q":2," a":3}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, want string }{
		{"$.aé", "-Error occurred at position 3: expected the end of the path, an arithmetic operator, a method, a path segment or '~'"},
		{"$[bad", "-Error occurred at position 2: expected a key, an index, a slice, '*' or a filter"},
		{"$a", "-ERR Path does not exist"},
		{"a", "[1,2,3]"},
		{".a", "[1,2,3]"},
		{"", "-Error occurred at position 2: expected a method, a key or '*'"},
		{".", "{\"a\":[1,2,3],\"b\":{\"y\":1,\"x\":\"s\"},\"c\":\"str\",\"aé\":1,\"in\":5,\"f\":[1.5,2.25],\"n\":null,\"k\\\"q\":1,\"k'q\":2,\" a\":3}"},
		{"$", "[{\"a\":[1,2,3],\"b\":{\"y\":1,\"x\":\"s\"},\"c\":\"str\",\"aé\":1,\"in\":5,\"f\":[1.5,2.25],\"n\":null,\"k\\\"q\":1,\"k'q\":2,\" a\":3}]"},
		{" $.a", "-ERR Path does not exist"},
		{"$.a", "[[1,2,3]]"},
		{"$. a", "[[1,2,3]]"},
		{"$ .a", "-ERR Path does not exist"},
		{"$.a[::-1]", "-Error occurred at position 6: expected a positive step"},
		{"$.a[::0]", "-Error occurred at position 6: expected a positive step"},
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
		{"$..", "-Error occurred at position 3: expected a key or '*'"},
		{"$...a", "-Error occurred at position 3: expected a key or '*'"},
		{"$.", "-Error occurred at position 2: expected a method, a key or '*'"},
		{"$[", "-Error occurred at position 2: expected a key, an index, a slice, '*' or a filter"},
		{"$[0", "-Error occurred at position 2: expected a key, an index, a slice, '*' or a filter"},
		{"$['a'", "-Error occurred at position 2: expected a key, an index, a slice, '*' or a filter"},
		{"$['a',]", "-Error occurred at position 2: expected a key, an index, a slice, '*' or a filter"},
		// Redis drops the space and answers with the key "a".
		{"$[' a']", "[3]"},
		{"$['a ']", "[]"},
		{"$[\"k'q\"]", "[2]"},
		{"$['k\\'q']", "[2]"},
		{"$[\"k\\\"q\"]", "[1]"},
		{"$[?", "-Error occurred at position 3: expected a filter or an operand"},
		{"$[?(@.a>", "-Error occurred at position 8: expected an operand"},
		{"$.in", "[5]"},
		{"$in", "-ERR Path does not exist"},
		{"in", "5"},
		{"$~", "[\"a\",\"b\",\"c\",\"aé\",\"in\",\"f\",\"n\",\"k\\\"q\",\"k'q\",\" a\"]"},
		{"$.b~", "[\"y\",\"x\"]"},
		{"$.b.keys()", "[\"y\",\"x\"]"},
		{"$.b ~", "[\"y\",\"x\"]"},
		{"$.b~~", "-Error occurred at position 4: expected the end of the path or an arithmetic operator"},
		{"$.b~.length()", "-Error occurred at position 4: expected the end of the path or an arithmetic operator"},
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
		{"$[?@ + 1 > 5]", "-Error occurred at position 7: expected an arithmetic operator, a comparison, '&&' or '||', a method, a path segment or '~'"},
		{"$[?-@ < -4]", "[5]"},
		{"$[?@ % 2 == 1]", "-Error occurred at position 7: expected an arithmetic operator, a comparison, '&&' or '||', a method, a path segment or '~'"},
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
		{"$.a.first() == 1", "-Error occurred at position 12: expected the end of the path, an arithmetic operator or a method"},
		{"$.a~b", "-Error occurred at position 4: expected the end of the path or an arithmetic operator"},
		{"$[?@.a > ]", "-Error occurred at position 9: expected an operand"},
		{"$[?(@ == [1,)]", "-Error occurred at position 12: expected a literal"},
		{"$[?(@ == tru)]", "-Error occurred at position 9: expected an operand"},
		{"$[?(@ =)]", "-Error occurred at position 6: expected an arithmetic operator, a comparison, '&&' or '||', a method, a path segment or '~'"},
		{"$[?()]", "-Error occurred at position 4: expected an operand"},
		{"$[?(length(@ > 1)]", "-Error occurred at position 13: expected a path segment"},
		{"$.a.length(", "-Error occurred at position 11: expected an operand"},
		{"length(", "-Error occurred at position 7: expected a literal, a path or a function"},
		{"foo($.a)", "[]"},
		{"($.a", "-Error occurred at position 4: expected an arithmetic operator, a method, a path segment or '~'"},
		{"($.a))", "-Error occurred at position 5: expected the end of the path or an arithmetic operator"},
		{"$.a +", "-Error occurred at position 5: expected an operand"},
		{"-", "-ERR Path does not exist"},
		{"$[1:2:3:4]", "-Error occurred at position 2: expected a key, an index, a slice, '*' or a filter"},
		{"$[-0]", "[]"},
		{"$[01]", "-Error occurred at position 2: expected a key, an index, a slice, '*' or a filter"},
		{"$[1.5]", "-Error occurred at position 2: expected a key, an index, a slice, '*' or a filter"},
		{"$[?@ == 01]", "-Error occurred at position 9: expected an arithmetic operator, '&&' or '||', a method or '~'"},
		{"$[?@ == 1.]", "-Error occurred at position 10: expected a method"},
		{"$[?@ == 1e5]", "-Error occurred at position 9: expected an arithmetic operator, '&&' or '||', a method or '~'"},
	} {
		if got := jsonPathGet(t, root, c.path); got != c.want {
			t.Errorf("%q = %q, want %q", c.path, got, c.want)
		}
	}
}

// In =~, match() and search(), \d, \w and \s are Unicode classes (Redis
// 8.10.3's replies).
func TestJSONPathRegexMatchesRedis(t *testing.T) {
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
