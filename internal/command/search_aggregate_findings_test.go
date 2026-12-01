package command

import "testing"

// Found by scripts/diff-fuzz-aggregate.py; the replies are Redis 8.2's.

// RediSearch reads all of FT.AGGREGATE's arguments before it parses the
// query, and builds every step before a row runs: an argument error (a
// second SORTBY, a GROUPBY property without @) wins over a query syntax
// error, and both over a build error (a name a GROUPBY makes twice, its
// own or a reducer's), which wins over what a row does. An APPLY without
// AS names its value after the expression. A GROUPBY that gets no row
// makes no group.
func TestAggregateArgumentAndBuildErrors(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "ag", "ON", "HASH", "PREFIX", "1", "a:", "SCHEMA", "n", "NUMERIC", "SORTABLE", "s", "TAG", "SORTABLE", "title", "TEXT", "SORTABLE")
	h.expect(":3\r\n", "HSET", "a:1", "n", "1", "s", "x", "title", "hello")
	h.expect(":2\r\n", "HSET", "a:2", "n", "2", "s", "y")
	h.expect("-SEARCH_FIELD_DUP Property `__generated_aliascount` specified more than once\r\n", "FT.AGGREGATE", "ag", "*", "GROUPBY", "1", "@s", "REDUCE", "COUNT", "0", "REDUCE", "COUNT", "0")
	h.expect("-SEARCH_FIELD_DUP Property `s` specified more than once\r\n", "FT.AGGREGATE", "ag", "*", "GROUPBY", "1", "@s", "REDUCE", "COUNT", "0", "AS", "s")
	h.expect("-SEARCH_FIELD_DUP Property `x` specified more than once\r\n", "FT.AGGREGATE", "ag", "*", "GROUPBY", "0", "REDUCE", "COUNT", "0", "AS", "x", "REDUCE", "TOLIST", "1", "@s", "AS", "x")
	h.expect("-SEARCH_PARSE_ARGS Multiple SORTBY steps are not allowed. Sort multiple fields in a single step\r\n", "FT.AGGREGATE", "ag", "foo(", "SORTBY", "1", "@n", "SORTBY", "1", "@n")
	h.expect("-SEARCH_PARSE_ARGS Multiple SORTBY steps are not allowed. Sort multiple fields in a single step\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "1+", "AS", "x", "SORTBY", "1", "@n", "SORTBY", "1", "@n")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for GROUPBY: Unknown property `n`. Did you mean `@n`?\r\n", "FT.AGGREGATE", "ag", "*", "GROUPBY", "1", "n", "REDUCE", "COUNT", "0", "SORTBY", "1", "@n", "SORTBY", "1", "@n")
	h.expect("-SEARCH_FIELD_DUP Property `t` specified more than once\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "@title", "AS", "t", "GROUPBY", "2", "@t", "@t", "REDUCE", "COUNT", "0")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for title\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "@title", "AS", "t", "GROUPBY", "1", "@t", "REDUCE", "COUNT", "0")
	h.expect("*2\r\n:1\r\n*2\r\n$5\r\n1 + 1\r\n$1\r\n2\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "1 + 1", "LIMIT", "0", "1")
	h.expect("-SEARCH_PARSE_ARGS AS needs argument\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "1 + 1", "AS")
	h.expect("-SEARCH_PARSE_ARGS Bad arguments for APPLY/FILTER: Expected an argument, but none provided\r\n", "FT.AGGREGATE", "ag", "*", "FILTER")
	h.expect("*1\r\n:0\r\n", "FT.AGGREGATE", "ag", "nosuchword", "GROUPBY", "0", "REDUCE", "COUNT", "0", "AS", "c")
	h.expect("*1\r\n:0\r\n", "FT.AGGREGATE", "ag", "*", "LIMIT", "0", "0", "GROUPBY", "0", "REDUCE", "COUNT", "0", "AS", "c")
}

// Rows stream through the APPLY, FILTER and LOAD steps and a LIMIT that
// only pages them one row at a time, as through RediSearch's result
// processors: the evaluator's error status carries from row to row in
// that order, a full page pulls no more rows (whose errors then never
// come), and rows the page skips do not reach the steps after it.
func TestAggregateRowsStreamThroughThePage(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "ag", "ON", "HASH", "PREFIX", "1", "a:", "SCHEMA", "title", "TEXT", "SORTABLE", "n", "NUMERIC", "SORTABLE", "m", "NUMERIC")
	h.expect(":3\r\n", "HSET", "a:10", "title", "Zebra fox -7", "n", "3", "m", "1")
	h.expect(":2\r\n", "HSET", "a:17", "title", "lazy run fox", "n", "3")
	h.expect(":2\r\n", "HSET", "a:1", "title", "3.5 world dog", "m", "10")
	h.expect(":2\r\n", "HSET", "a:2", "title", "fox", "n", "1")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for n\r\n", "FT.AGGREGATE", "ag", "fox|dog", "APPLY", "@n", "AS", "v1", "LIMIT", "1", "3", "APPLY", "@title", "AS", "v2")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for n\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "@n", "AS", "v", "LIMIT", "1", "3")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for n\r\n", "FT.AGGREGATE", "ag", "*", "LIMIT", "1", "3", "APPLY", "@n", "AS", "v")
	h.expect("*2\r\n:2\r\n*4\r\n$1\r\nn\r\n$1\r\n3\r\n$2\r\nv1\r\n$1\r\n3\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "@n", "AS", "v1", "LIMIT", "0", "1", "LIMIT", "1", "1", "APPLY", "@v1", "AS", "n")
	h.expect("-SEARCH_PROP_NOT_FOUND Property not loaded nor in pipeline: `m`\r\n", "FT.AGGREGATE", "ag", "*", "LIMIT", "0", "1", "APPLY", "1", "AS", "x", "FILTER", "exists(@m)")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for m\r\n", "FT.AGGREGATE", "ag", "*", "LOAD", "1", "@m", "LIMIT", "1", "2", "FILTER", "1 < format(\"%s\", @m)", "SORTBY", "2", "@title", "DESC", "APPLY", "1", "AS", "x")
	h.expect("*1\r\n:0\r\n", "FT.AGGREGATE", "ag", "*", "LOAD", "1", "@m", "FILTER", "exists(@m) && @m > 1", "LIMIT", "1", "5", "GROUPBY", "0", "REDUCE", "COUNT", "0", "AS", "c")
}

// LOAD * leaves the keys a step of the query writes, an APPLY's even when
// it comes later (so SORTBY @n reads the sorting vector's number, not the
// loaded string), sends the fields it adds after the steps' own in the
// order it first met them, and a field it loaded is the document's value,
// not the sorting vector's lowercased one.
func TestAggregateLoadAll(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "ex", "ON", "HASH", "PREFIX", "1", "e:", "SCHEMA", "n", "NUMERIC", "SORTABLE", "m", "NUMERIC", "s", "TAG", "SORTABLE", "title", "TEXT", "SORTABLE")
	h.expect(":4\r\n", "HSET", "e:1", "n", "-0.5", "m", "1e3", "s", "B", "title", "Zebra")
	h.expect(":4\r\n", "HSET", "e:2", "title", "apple", "s", "a", "n", "-5", "m", "2")
	h.expect(":2\r\n", "HSET", "e:3", "s", "b", "n", "10")
	h.expect("*4\r\n:3\r\n*8\r\n$1\r\nn\r\n$4\r\n-0.5\r\n$1\r\nm\r\n$3\r\n1e3\r\n$1\r\ns\r\n$1\r\nB\r\n$5\r\ntitle\r\n$5\r\nZebra\r\n*8\r\n$1\r\nn\r\n$2\r\n-5\r\n$1\r\nm\r\n$1\r\n2\r\n$1\r\ns\r\n$1\r\na\r\n$5\r\ntitle\r\n$5\r\napple\r\n*4\r\n$1\r\nn\r\n$2\r\n10\r\n$1\r\ns\r\n$1\r\nb\r\n", "FT.AGGREGATE", "ex", "*", "LOAD", "*", "SORTBY", "2", "@n", "ASC")
	h.expect("*4\r\n:3\r\n*8\r\n$1\r\nn\r\n$2\r\n-5\r\n$1\r\nm\r\n$1\r\n2\r\n$1\r\ns\r\n$1\r\na\r\n$5\r\ntitle\r\n$5\r\napple\r\n*8\r\n$1\r\nn\r\n$4\r\n-0.5\r\n$1\r\nm\r\n$3\r\n1e3\r\n$1\r\ns\r\n$1\r\nB\r\n$5\r\ntitle\r\n$5\r\nZebra\r\n*4\r\n$1\r\nn\r\n$2\r\n10\r\n$1\r\ns\r\n$1\r\nb\r\n", "FT.AGGREGATE", "ex", "*", "LOAD", "*", "SORTBY", "2", "@n", "ASC", "APPLY", "@n", "AS", "n")
	h.expect("*4\r\n:3\r\n*8\r\n$1\r\ns\r\n$1\r\na\r\n$1\r\nn\r\n$2\r\n-5\r\n$1\r\nm\r\n$1\r\n2\r\n$5\r\ntitle\r\n$5\r\napple\r\n*8\r\n$1\r\ns\r\n$1\r\nb\r\n$1\r\nn\r\n$4\r\n-0.5\r\n$1\r\nm\r\n$3\r\n1e3\r\n$5\r\ntitle\r\n$5\r\nZebra\r\n*4\r\n$1\r\ns\r\n$1\r\nb\r\n$1\r\nn\r\n$2\r\n10\r\n", "FT.AGGREGATE", "ex", "*", "LOAD", "*", "SORTBY", "1", "@s", "APPLY", "@s", "AS", "s")
	h.expect("-Error converting string\r\n", "FT.AGGREGATE", "ex", "*", "LOAD", "*", "FILTER", "-3 < @title")
	h.expect("*4\r\n:3\r\n*8\r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\nm\r\n$3\r\n1e3\r\n$1\r\ns\r\n$1\r\nB\r\n$5\r\ntitle\r\n$5\r\nZebra\r\n*8\r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\nm\r\n$1\r\n2\r\n$1\r\ns\r\n$1\r\na\r\n$5\r\ntitle\r\n$5\r\napple\r\n*4\r\n$1\r\nn\r\n$1\r\n1\r\n$1\r\ns\r\n$1\r\nb\r\n", "FT.AGGREGATE", "ex", "*", "APPLY", "1", "AS", "n", "LOAD", "*")
}

// A null or a list an APPLY copies from a property is a reference in
// RediSearch: COUNT_DISTINCT counts the null, STDDEV and QUANTILE take the
// list for one value that is not a number. Numbers compare by < and >, so
// a NaN equals any number (in ==, TOLIST, and QUANTILE's sort, glibc's
// merge sort); MIN and MAX are C's macros. exp and pow are glibc's, NaN
// signs included. FIRST_VALUE compares lists by their first items.
func TestAggregateReducerValues(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "ex", "ON", "HASH", "PREFIX", "1", "e:", "SCHEMA", "m", "NUMERIC", "SORTABLE", "title", "TEXT", "SORTABLE", "n", "NUMERIC", "SORTABLE", "v", "TEXT", "NOINDEX", "SORTABLE", "UNF")
	h.expect(":3\r\n", "HSET", "e:1", "m", "1", "n", "3", "v", "1")
	h.expect(":3\r\n", "HSET", "e:2", "m", "1", "n", "10", "v", "nan")
	h.expect(":4\r\n", "HSET", "e:3", "m", "2", "n", "4", "title", "x", "v", "2")
	h.expect("*2\r\n:1\r\n*6\r\n$1\r\nd\r\n$1\r\n2\r\n$1\r\nr\r\n$1\r\n2\r\n$2\r\nd2\r\n$1\r\n1\r\n", "FT.AGGREGATE", "ex", "*", "GROUPBY", "2", "@m", "@title", "APPLY", "@title", "AS", "c", "GROUPBY", "0", "REDUCE", "COUNT_DISTINCT", "1", "@c", "AS", "d", "REDUCE", "COUNT_DISTINCTISH", "1", "@c", "AS", "r", "REDUCE", "COUNT_DISTINCT", "1", "@title", "AS", "d2")
	h.expect("*2\r\n:1\r\n*8\r\n$1\r\na\r\n$1\r\n0\r\n$1\r\nb\r\n$12\r\n3.7859388972\r\n$1\r\nq\r\n$3\r\nnan\r\n$2\r\nq2\r\n$1\r\n4\r\n", "FT.AGGREGATE", "ex", "*", "GROUPBY", "1", "@m", "REDUCE", "TOLIST", "1", "@n", "AS", "l", "APPLY", "@l", "AS", "s", "GROUPBY", "0", "REDUCE", "STDDEV", "1", "@s", "AS", "a", "REDUCE", "STDDEV", "1", "@l", "AS", "b", "REDUCE", "QUANTILE", "2", "@s", "0.5", "AS", "q", "REDUCE", "QUANTILE", "2", "@l", "0.5", "AS", "q2")
	h.expect("*2\r\n:1\r\n*8\r\n$1\r\nq\r\n$1\r\n1\r\n$2\r\nq1\r\n$1\r\n2\r\n$2\r\nmn\r\n$1\r\n2\r\n$2\r\nmx\r\n$1\r\n2\r\n", "FT.AGGREGATE", "ex", "*", "GROUPBY", "0", "REDUCE", "QUANTILE", "2", "@v", "0", "AS", "q", "REDUCE", "QUANTILE", "2", "@v", "1", "AS", "q1", "REDUCE", "MIN", "1", "@v", "AS", "mn", "REDUCE", "MAX", "1", "@v", "AS", "mx")
	h.expect("*2\r\n:1\r\n*2\r\n$1\r\nl\r\n*1\r\n$4\r\n-nan\r\n", "FT.AGGREGATE", "ex", "*", "APPLY", "sqrt(-1)", "AS", "q", "GROUPBY", "0", "REDUCE", "TOLIST", "1", "@q", "AS", "l")
	h.expect("*2\r\n:1\r\n*12\r\n$1\r\ne\r\n$19\r\n1739274941520500992\r\n$1\r\np\r\n$3\r\nnan\r\n$2\r\np2\r\n$4\r\n-nan\r\n$1\r\nn\r\n$1\r\n3\r\n$1\r\ny\r\n$1\r\n1\r\n$1\r\nz\r\n$1\r\n1\r\n", "FT.AGGREGATE", "ex", "*", "APPLY", "exp(42)", "AS", "e", "APPLY", "((-3 ^ 0.5) ^ 1)", "AS", "p", "APPLY", "(-3 ^ 0.5)", "AS", "p2", "APPLY", "@n == to_str(sqrt(-1))", "AS", "y", "APPLY", "ceil(sqrt(-1)) == \"3.5\"", "AS", "z", "LIMIT", "0", "1")
	h.expect("*2\r\n:1\r\n*2\r\n$1\r\nf\r\n*1\r\n$1\r\n4\r\n", "FT.AGGREGATE", "ex", "*", "GROUPBY", "1", "@m", "REDUCE", "TOLIST", "1", "@n", "AS", "l", "GROUPBY", "0", "REDUCE", "FIRST_VALUE", "4", "@l", "BY", "@l", "ASC", "AS", "f")
}

// A row a FILTER failed on before a LIMIT's offset ends the query with
// its error, though the page skips the row.
func TestAggregateErrorBeforeThePage(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "ag", "ON", "HASH", "PREFIX", "1", "a:", "SCHEMA", "title", "TEXT", "SORTABLE", "tag", "TAG", "SORTABLE", "n", "NUMERIC", "SORTABLE", "s", "TAG", "SORTABLE", "u", "TEXT", "NOINDEX", "SORTABLE", "UNF")
	h.expect(":4\r\n", "HSET", "a:25", "tag", "x-y", "n", "3", "s", "a", "u", "Zebra")
	h.expect(":2\r\n", "HSET", "a:4", "title", "runs", "tag", "blue,42")
	h.expect("-Error converting string\r\n", "FT.AGGREGATE", "ag", "*", "FILTER", "(exists(@s)) && (month(86399) < @s)", "LIMIT", "2", "100", "GROUPBY", "2", "@u", "@s", "REDUCE", "COUNT_DISTINCTISH", "1", "@s", "AS", "r1", "DIALECT", "2")
}

// A LOAD of a name already loaded, or written by a step, leaves it (the
// first value stays). Group rows set no document id: the first keeps the
// one RediSearch's result held, the last row its grouper read, which a
// SORTBY's ties then compare (the second GROUPBY here reads a sorter's
// rows, and the result it lends holds 0). NaN group keys hash by their
// sign as C makes them: log of a non-number is NAN, of a negative -nan.
func TestAggregateLoadTwiceAndGroupTies(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "ag", "ON", "HASH", "PREFIX", "1", "a:", "SCHEMA", "title", "TEXT", "SORTABLE", "tag", "TAG", "SORTABLE", "n", "NUMERIC", "SORTABLE", "m", "NUMERIC", "s", "TAG", "SORTABLE")
	h.expect(":4\r\n", "HSET", "a:9", "title", "brown", "tag", "red,a", "n", "1", "s", "c")
	h.expect(":5\r\n", "HSET", "a:20", "title", "Apple", "tag", "new york,a", "n", "10", "m", "1e3", "s", "c")
	h.expect(":4\r\n", "HSET", "a:3", "title", "x", "tag", "b", "n", "-3", "m", "4")
	h.expect("*4\r\n:3\r\n*2\r\n$2\r\nla\r\n$5\r\nbrown\r\n*2\r\n$2\r\nla\r\n$5\r\nApple\r\n*2\r\n$2\r\nla\r\n$1\r\nx\r\n", "FT.AGGREGATE", "ag", "*", "LOAD", "6", "@title", "AS", "la", "@m", "AS", "la")
	h.expect("*4\r\n:3\r\n*2\r\n$2\r\nla\r\n$1\r\n1\r\n*2\r\n$2\r\nla\r\n$1\r\n1\r\n*2\r\n$2\r\nla\r\n$1\r\n1\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "1", "AS", "la", "LOAD", "3", "@title", "AS", "la")
	h.expect("*3\r\n:2\r\n*4\r\n$3\r\ntag\r\n$5\r\nred,a\r\n$2\r\nr1\r\n$3\r\nnan\r\n*4\r\n$3\r\ntag\r\n$10\r\nnew york,a\r\n$2\r\nr1\r\n$3\r\nnan\r\n", "FT.AGGREGATE", "ag", "@tag:{a}", "LOAD", "2", "@s", "@tag", "GROUPBY", "2", "@title", "@tag", "REDUCE", "AVG", "1", "@s", "AS", "r2", "SORTBY", "1", "@title", "GROUPBY", "1", "@tag", "REDUCE", "AVG", "1", "@r2", "AS", "r1", "SORTBY", "1", "@r1")
	h.expect("*3\r\n:2\r\n*4\r\n$3\r\ntag\r\n$10\r\nnew york,a\r\n$2\r\nr1\r\n$3\r\nnan\r\n*4\r\n$3\r\ntag\r\n$5\r\nred,a\r\n$2\r\nr1\r\n$3\r\nnan\r\n", "FT.AGGREGATE", "ag", "@tag:{a}", "LOAD", "2", "@s", "@tag", "GROUPBY", "2", "@title", "@tag", "REDUCE", "AVG", "1", "@s", "AS", "r2", "SORTBY", "1", "@title", "GROUPBY", "1", "@tag", "REDUCE", "AVG", "1", "@r2", "AS", "r1", "SORTBY", "2", "@r1", "DESC")
	h.expect("*4\r\n:3\r\n*4\r\n$1\r\nx\r\n$4\r\n-nan\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nx\r\n$13\r\n2.30258509299\r\n$1\r\nc\r\n$1\r\n1\r\n*4\r\n$1\r\nx\r\n$1\r\n0\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "log(@n)", "AS", "x", "GROUPBY", "1", "@x", "REDUCE", "COUNT", "0", "AS", "c")
	h.expect("*4\r\n:3\r\n*6\r\n$1\r\nx\r\n$4\r\n-nan\r\n$1\r\ny\r\n$4\r\n-nan\r\n$1\r\nc\r\n$1\r\n1\r\n*6\r\n$1\r\nx\r\n$4\r\n-nan\r\n$1\r\ny\r\n$1\r\n1\r\n$1\r\nc\r\n$1\r\n1\r\n*6\r\n$1\r\nx\r\n$13\r\n2.58496250072\r\n$1\r\ny\r\n$13\r\n3.16227766017\r\n$1\r\nc\r\n$1\r\n1\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "log2(@n - 4)", "AS", "x", "APPLY", "sqrt(@n)", "AS", "y", "GROUPBY", "2", "@x", "@y", "REDUCE", "COUNT", "0", "AS", "c")
	h.expect("*2\r\n:1\r\n*6\r\n$1\r\nx\r\n$3\r\nnan\r\n$1\r\ny\r\n$4\r\n-nan\r\n$1\r\nc\r\n$1\r\n3\r\n", "FT.AGGREGATE", "ag", "*", "APPLY", "log(\"x\")", "AS", "x", "APPLY", "log(-1)", "AS", "y", "GROUPBY", "2", "@x", "@y", "REDUCE", "COUNT", "0", "AS", "c")
}
