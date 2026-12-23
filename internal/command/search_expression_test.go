package command

import (
	"strings"
	"testing"
)

// The replies are those of Redis 8.12.
func TestExpressionsAsRedisHasThem(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "s", "TEXT")
	h.expect(":1\r\n", "HSET", "d", "s", "Hello, World")
	const row = "*2\r\n:1\r\n*4\r\n$1\r\ns\r\n$12\r\nHello, World\r\n$1\r\nr\r\n"
	for _, c := range []struct{ expr, want string }{
		{"1 + 2*3^2", "$2\r\n19\r\n"},
		{"2^3^2", "$3\r\n512\r\n"},
		{"2^3*2", "$2\r\n16\r\n"},
		{"7 % 4 * 2", "$1\r\n6\r\n"},
		{"5 - 3 - 1", "$1\r\n1\r\n"},
		{"!1 == 1", "$1\r\n0\r\n"},
		{"1 + !0 == 1", "$1\r\n2\r\n"},
		{"1 || 0 && 0", "$1\r\n1\r\n"},
		{"1 == 1 == 1", "-SEARCH_EXPR Syntax error at offset 7 near '1'\r\n"},
		{"1 == !1 == 1", "$1\r\n0\r\n"},
		{"(1 < 2) < 3", "$1\r\n1\r\n"},
		{"1+1", "-SEARCH_EXPR Syntax error at offset 1 near '+1'\r\n"},
		{"1 $ 2", "-SEARCH_EXPR Syntax error at offset 4 near '2'\r\n"},
		{".5", "$1\r\n5\r\n"},
		{"\"a\\\"b\"", "$3\r\na\"b\r\n"},
		{"'a\\'", "$2\r\na\\\r\n"},
		{"!!'a'", "$1\r\na\r\n"},
		{"@s == 'Hello, World'", "$1\r\n1\r\n"},
		{"@S", "-SEARCH_PROP_NOT_FOUND Property not loaded nor in pipeline: `S`\r\n"},
		{"1 + foo", "-SEARCH_EXPR Missing (or badly formatted) value for expr->op.right\r\n"},
		{"1 + !foo", "-SEARCH_EXPR Missing (or badly formatted) value for expr->op.right\r\n"},
		{"foo + 1", "-SEARCH_EXPR Unknown symbol 'foo'\r\n"},
		{"foo )", "-SEARCH_EXPR Syntax error at offset 4 near 'foo': Unknown symbol 'foo'\r\n"},
		{"1 == foo 2", "-SEARCH_EXPR Syntax error at offset 9 near '2': Unknown symbol 'foo'\r\n"},
		{"lower(foo", "-SEARCH_EXPR Syntax error at offset 6 near 'foo': Unknown symbol 'foo'\r\n"},
		{"lower(,'A')", "$1\r\na\r\n"},
		{"lower('a','b')", "-SEARCH_EXPR Function 'lower' expects 1 arguments, but got 2\r\n"},
		{"split()", "-SEARCH_EXPR Function 'split' expects between 1 and 3 arguments, but got 0\r\n"},
		{"1 + @zz", "-SEARCH_PROP_NOT_FOUND Property not loaded nor in pipeline: `zz`\r\n"},
		{"", "-SEARCH_EXPR Syntax error at offset 0 near ''\r\n"},
		{"-5 % 3", "$2\r\n-2\r\n"},
		{"1/0", "$3\r\ninf\r\n"},
		{"0/0", "$4\r\n-nan\r\n"},
		{"(0/0)^1", "$3\r\nnan\r\n"},
		{"1 % 0", "$4\r\n-nan\r\n"},
		{"'a' - 1", "-SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value\r\n"},
		{"'2' * '3'", "$1\r\n6\r\n"},
		{"'a' < 'b'", "$1\r\n1\r\n"},
		{"1 < 'b'", "-Error converting string\r\n"},
		{"1 == 'b'", "$1\r\n0\r\n"},
		{"split('a') < 1", "-Error converting string\r\n"},
		{"split('1') < split('2')", "$1\r\n1\r\n"},
		{"split('z') == ''", "$1\r\n1\r\n"},
		{"NULL < 0", "$1\r\n1\r\n"},
		{"NULL == NULL", "$1\r\n1\r\n"},
		{"0/0 == 5", "$1\r\n1\r\n"},
		{"lower('ÇA')", "$3\r\nÇa\r\n"},
		{"lower(1)", "$-1\r\n"},
		{"substr('hello',-2,-1)", "$1\r\nl\r\n"},
		{"substr('hello',-9,3)", "$0\r\n\r\n"},
		{"substr('hello',1,1e10)", "$0\r\n\r\n"},
		{"substr('hello',2,2)", "$2\r\nll\r\n"},
		{"substr(1,1,1)", "-SEARCH_PARSE_ARGS Invalid type for substr. Expected string\r\n"},
		{"substr('a',@s,1)", "-SEARCH_PARSE_ARGS Invalid type (4) for argument 1 in function 'substr'. VALIDATE_ARG__TYPE(v, RSValueType_Number) was false.\r\n"},
		{"substr('a','1',1)", "-SEARCH_PARSE_ARGS Invalid type (2) for argument 1 in function 'substr'. VALIDATE_ARG__TYPE(v, RSValueType_Number) was false.\r\n"},
		{"to_number(' 1')", "-SEARCH_PARSE_ARGS to_number: cannot convert string ' 1'\r\n"},
		{"to_number('1e400')", "$3\r\ninf\r\n"},
		{"to_str(1e20)", "$5\r\n1e+20\r\n"},
		{"to_str(NULL)", "$0\r\n\r\n"},
		{"format('%s-%s%%',1,'x')", "$4\r\n1-x%\r\n"},
		{"format('%s')", "-SEARCH_PARSE_ARGS Not enough arguments for format\r\n"},
		{"format('%d',1)", "-SEARCH_PARSE_ARGS Unknown format specifier passed\r\n"},
		{"format('%d')", "-SEARCH_PARSE_ARGS Not enough arguments for format\r\n"},
		{"format('a%')", "-SEARCH_PARSE_ARGS Bad format string!\r\n"},
		{"format('%s',NULL)", "$6\r\n(null)\r\n"},
		{"split('a, b,,c')", "*3\r\n$1\r\na\r\n$1\r\nb\r\n$1\r\nc\r\n"},
		{"split('xa;bx','; ','x')", "*2\r\n$1\r\na\r\n$1\r\nb\r\n"},
		{"split(1)", "-SEARCH_PARSE_ARGS Invalid type (1) for argument 0 in function 'split'. VALIDATE_ARG__STRING(v, 0) was false.\r\n"},
		{"contains('aaaa','aa')", "$1\r\n3\r\n"},
		{"contains('ab','')", "$1\r\n3\r\n"},
		{"startswith('abc','ab')", "$1\r\n1\r\n"},
		{"strlen('ç')", "$1\r\n2\r\n"},
		{"strlen(split('a'))", "-SEARCH_PARSE_ARGS Invalid type (5) for argument 0 in function 'strlen'. VALIDATE_ARG__STRING(v, 0) was false.\r\n"},
		{"log(-1)", "$4\r\n-nan\r\n"},
		{"log2(8)", "$1\r\n3\r\n"},
		{"sqrt('x')", "$3\r\nnan\r\n"},
		{"abs(-2)", "$1\r\n2\r\n"},
		{"geodistance('29,41','30,41')", "$7\r\n83943.1\r\n"},
		{"geodistance(29,41,30,41)", "$7\r\n83943.1\r\n"},
		{"geodistance('29,41',30,41)", "$7\r\n83943.1\r\n"},
		{"geodistance(29,41,'30,41')", "$7\r\n83943.1\r\n"},
		{"geodistance(5,7)", "$4\r\n0.05\r\n"},
		{"geodistance('x','y')", "-SEARCH_PARSE_ARGS Invalid geo string: missing separator\r\n"},
		{"geodistance(NULL,'1,1')", "$3\r\nnan\r\n"},
		{"exists(@s)", "$1\r\n1\r\n"},
		{"exists(geodistance('x','1,1'))", "-SEARCH_PARSE_ARGS Invalid geo string: missing separator\r\n"},
		{"case(0,strlen(1),'e')", "$1\r\ne\r\n"},
		{"case(NULL,1,2)", "$1\r\n2\r\n"},
		{"0 && strlen(1)", "$1\r\n0\r\n"},
		{"hour(1700000000)", "$10\r\n1699999200\r\n"},
		{"day(1700000000.9)", "$10\r\n1699920000\r\n"},
		{"month(1700000000)", "$10\r\n1698796800\r\n"},
		{"year(1700000000)", "$4\r\n2023\r\n"},
		{"month(4110000000)", "$10\r\n4107542400\r\n"},
		{"dayofweek(1700000000)", "$1\r\n2\r\n"},
		{"dayofmonth(1700000000)", "$2\r\n14\r\n"},
		{"dayofyear(1700000000)", "$3\r\n317\r\n"},
		{"monthofyear(1700000000)", "$2\r\n10\r\n"},
		{"minute(1700000000)", "$10\r\n1699999980\r\n"},
		{"minute(1e20)", "$5\r\n1e+20\r\n"},
		{"hour(-1)", "$-1\r\n"},
		{"hour('x')", "$-1\r\n"},
		{"year(67768036191676800)", "$-1\r\n"},
		{"timefmt(1700000000)", "$20\r\n2023-11-14T22:13:20Z\r\n"},
		{"timefmt(-1)", "$20\r\n1969-12-31T23:59:59Z\r\n"},
		{"timefmt(1700000000,'%a %^b %e %-m %_5H %05M %j %U %V %G %y %C %I%p %#p %z %3z %Z %s %%')", "$85\r\nTue NOV 14 11    22 00013 318 46 46 2023 23 20 10PM pm +0000   +0000 GMT 1700000000 %\r\n"},
		{"timefmt(0,'%c|%x|%X|%r|%Ec|%Od|%Ed|%f|%4v')", "$94\r\nThu Jan  1 00:00:00 1970|01/01/70|00:00:00|12:00:00 AM|Thu Jan  1 00:00:00 1970|01|%Ed|%f| %4v\r\n"},
		{"timefmt(1,2)", "-SEARCH_PARSE_ARGS Invalid type (1) for argument 1 in function 'time'. VALIDATE_ARG__STRING(v, 0) was false.\r\n"},
		{"timefmt(1e20)", "$-1\r\n"},
		{"timefmt(0,'')", "$-1\r\n"},
		{"parsetime('2023-11-14T22:13:20Z','%Y-%m-%dT%H:%M:%SZ')", "$10\r\n1700000000\r\n"},
		{"parsetime('60 2020','%j %Y')", "$10\r\n1582934400\r\n"},
		{"parsetime('2020 5 3','%Y %U %w')", "$10\r\n1580860800\r\n"},
		{"parsetime('Mon Jan  2 03:04:05 2020','%c')", "$10\r\n1577934245\r\n"},
		{"parsetime('1/2/69','%d/%m/%y')", "$9\r\n-28857600\r\n"},
		{"parsetime('12 AM','%I %p')", "$11\r\n-2209075200\r\n"},
		{"parsetime('36','%d')", "$-1\r\n"},
		{"parsetime('2020 +0300','%Y %z')", "$10\r\n1577750400\r\n"},
		{"parsetime('may 5 20','%b %d %C')", "$9\r\n957484800\r\n"},
		{"parsetime('x','%Y')", "$-1\r\n"},
		{"parsetime('','')", "$11\r\n-2209075200\r\n"},
	} {
		got := h.do("FT.AGGREGATE", "i", "*", "LOAD", "1", "@s", "APPLY", c.expr, "AS", "r")
		if got = strings.TrimPrefix(got, row); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.expr, got, c.want)
		}
	}
}

func TestExpressionErrorsThatExistsForgives(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "m", "TEXT")
	h.expect(":1\r\n", "HSET", "d", "n", "1")
	missing := "-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for m\r\n"
	one := "*2\r\n:1\r\n*2\r\n$1\r\nr\r\n$1\r\n1\r\n"
	for _, c := range []struct{ expr, want string }{
		{"@m || 1", missing},
		{"(@m || 1) && !exists(@m)", one},
		{"(lower(@m) || 1) && !exists(@m)", missing},
		{"(geodistance('x','y') || 1) && !exists(@m)", one},
		{"(case(1,@m,2) || 1) && !exists(@m)", one},
		{"exists(lower(@m))", missing},
	} {
		if got := h.do("FT.AGGREGATE", "i", "*", "LOAD", "1", "@m", "APPLY", c.expr, "AS", "r"); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.expr, got, c.want)
		}
	}
}

// From dialect 3 on a JSON object is a pair like any other value.
func TestExpressionsOfJSONObjects(t *testing.T) {
	h := newSearchHarness(t)
	RegisterJSONCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "i", "ON", "JSON", "SCHEMA", "$.o", "AS", "o", "TEXT")
	h.expect("+OK\r\n", "JSON.SET", "d", "$", `{"p":{"a":1},"z":null}`)
	for _, c := range []struct{ expr, want string }{
		{"!@p", "$1\r\n1\r\n"},
		{"@p", "$9\r\n[{\"a\":1}]\r\n"},
		{"lower(@p)", "$7\r\n{\"a\":1}\r\n"},
		{"strlen(@p)", "-SEARCH_PARSE_ARGS Invalid type (7) for argument 0 in function 'strlen'. VALIDATE_ARG__STRING(v, 0) was false.\r\n"},
		{"@z < 2", "-Error converting string\r\n"},
	} {
		got := h.do("FT.AGGREGATE", "i", "*", "LOAD", "6", "$.p", "AS", "p", "$.z", "AS", "z", "APPLY", c.expr, "AS", "r", "DIALECT", "3")
		if !strings.HasSuffix(got, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", c.expr, got, c.want)
		}
	}
}
