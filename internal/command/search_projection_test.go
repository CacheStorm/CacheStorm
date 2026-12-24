package command

import "testing"

// An aggregation reads from a hash only the fields its steps name, under
// whatever name they are asked for.
func TestAggregateReadsTheFieldsItsStepsName(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "pj", "SCHEMA", "price", "AS", "p", "NUMERIC", "name", "AS", "nm", "TEXT", "SORTABLE", "body", "TEXT")
	h.do("HSET", "d1", "price", "1.50", "name", "Ann", "body", "Some Text", "extra", "x1", "p", "shadow")
	h.do("HSET", "d2", "price", "2", "extra", "x2")
	agg := func(want string, args ...string) {
		t.Helper()
		h.expect(want, append([]string{"FT.AGGREGATE", "pj", "@p:[1 1.9]"}, args...)...)
	}
	row := func(v string) string { return "*2\r\n:1\r\n*" + v }
	agg(row("2\r\n$1\r\np\r\n$3\r\n1.5\r\n"), "LOAD", "1", "@p")
	agg(row("2\r\n$5\r\nprice\r\n$4\r\n1.50\r\n"), "LOAD", "1", "@price")
	agg(row("4\r\n$5\r\nextra\r\n$2\r\nx1\r\n$1\r\nb\r\n$9\r\nSome Text\r\n"), "LOAD", "4", "extra", "@body", "AS", "b")
	agg(row("4\r\n$5\r\n__key\r\n$2\r\nd1\r\n$4\r\nname\r\n$3\r\nAnn\r\n"), "LOAD", "2", "@__key", "@name")
	agg(row("4\r\n$5\r\nextra\r\n$2\r\nx1\r\n$1\r\nu\r\n$2\r\nX1\r\n"), "LOAD", "1", "@extra", "APPLY", "upper(@extra)", "AS", "u")
	agg(row("4\r\n$4\r\nbody\r\n$9\r\nSome Text\r\n$1\r\nm\r\n$3\r\n1.5\r\n"), "GROUPBY", "1", "@body", "REDUCE", "MAX", "1", "@p", "AS", "m")
	agg(row("2\r\n$1\r\nl\r\n*1\r\n$3\r\nann\r\n"), "GROUPBY", "0", "REDUCE", "TOLIST", "1", "@nm", "AS", "l")
	h.expect("*3\r\n:2\r\n*2\r\n$2\r\nnm\r\n$3\r\nann\r\n*0\r\n", "FT.AGGREGATE", "pj", "*", "SORTBY", "2", "@nm", "ASC")
	h.expect("*3\r\n:1\r\n$2\r\nd1\r\n*4\r\n$5\r\nprice\r\n$4\r\n1.50\r\n$1\r\np\r\n$3\r\n1.5\r\n", "FT.SEARCH", "pj", "@p:[1 1.9]", "RETURN", "2", "price", "p")
}
