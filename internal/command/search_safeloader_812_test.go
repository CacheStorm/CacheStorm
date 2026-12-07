package command

import "testing"

// With search-workers on, a LOAD that reads documents is RediSearch 8.12's
// safe loader: it reads as many rows as the result limit leaves (every row
// before a sorter or a reply without a cursor, a cursor read's count, a
// page's offset and limit) before one goes on. A step before it runs on
// all of those rows first, so its missing value or failure comes before
// one in a step after it; a LOAD of a SORTABLE number reads the sorting
// vector and buffers nothing. The replies are Redis 8.12's.
func TestSearchSafeLoaderOrderAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "lo", "PREFIX", "1", "lo:", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "SORTABLE", "s", "TAG", "SORTABLE")
	h.expect(":3\r\n", "HSET", "lo:1", "t", "alpha", "n", "1", "s", "a")
	h.expect(":2\r\n", "HSET", "lo:2", "t", "beta", "n", "2")
	h.expect(":3\r\n", "HSET", "lo:3", "t", "gamma", "n", "3", "s", "c")
	h.expect(":2\r\n", "HSET", "lo:4", "t", "delta", "n", "4")
	h.expect(":3\r\n", "HSET", "lo:5", "t", "eps", "n", "5", "s", "e")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "1", "@t", "APPLY", "@t * 2", "AS", "z")
	h.expect("-SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "*", "APPLY", "@t * 2", "AS", "z", "WITHCURSOR", "COUNT", "1")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "*", "APPLY", "@t * 2", "AS", "z", "WITHCURSOR", "COUNT", "2")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "*", "APPLY", "@t * 2", "AS", "z", "WITHCURSOR", "COUNT", "3")
	h.expect("-SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value\r\n", "FT.AGGREGATE", "lo", "*", "FILTER", "@n > 1", "LOAD", "*", "APPLY", "@t * 2", "AS", "z", "WITHCURSOR", "COUNT", "2")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "1", "@t", "LIMIT", "1", "1", "APPLY", "@t * 2", "AS", "z")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "1", "@t", "LIMIT", "0", "1", "APPLY", "@t * 2", "AS", "z")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "1", "@t", "SORTBY", "1", "@n", "APPLY", "@t * 2", "AS", "z")
	h.expect("-SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@n / 0", "AS", "y", "LOAD", "1", "@t", "APPLY", "@t * 2", "AS", "z")
	h.expect("-SEARCH_PROP_NOT_FOUND Property not loaded nor in pipeline: `t`\r\n", "FT.AGGREGATE", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "1", "@n", "APPLY", "@t", "AS", "z")
	h.expect("-SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value\r\n", "FT.AGGREGATE", "lo", "*", "LOAD", "1", "@t", "APPLY", "@s", "AS", "y", "LOAD", "1", "@n", "APPLY", "@t * 2", "AS", "z")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.SEARCH", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "1", "@t", "APPLY", "@t * 2", "AS", "z")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.SEARCH", "lo", "*", "APPLY", "@s", "AS", "y", "LOAD", "1", "@t", "APPLY", "@t * 2", "AS", "z", "LIMIT", "0", "1")
	h.expect("-SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for s\r\n", "FT.SEARCH", "lo", "*", "SORTBY", "n", "APPLY", "@s", "AS", "y", "LOAD", "1", "@t", "APPLY", "@t * 2", "AS", "z")
	h.expect("-SEARCH_NUMERIC_VALUE_INVALID Invalid numeric value\r\n", "FT.SEARCH", "lo", "*", "LOAD", "1", "@t", "APPLY", "@t * 2", "AS", "z", "APPLY", "@s", "AS", "y")
}
