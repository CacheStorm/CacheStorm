package command

import (
	"strconv"
	"strings"
	"testing"
)

func requestHarness(t *testing.T) *cursorHarness {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "SORTABLE", "g", "GEO")
	for i := 0; i < 12; i++ {
		h.expect(":3\r\n", "HSET", "d"+strconv.Itoa(i), "t", "running", "n", strconv.Itoa(i), "g", "1,"+strconv.Itoa(i%4))
	}
	return h
}

// A geo filter beside words takes no part in SLOP and INORDER; Redis 8.12
// finds nothing with them.
func TestSearchGeoFilterWithSlop(t *testing.T) {
	h := requestHarness(t)
	for _, option := range []string{"SLOP 1", "INORDER"} {
		args := strings.Fields("FT.SEARCH i running GEOFILTER g 1 2 3 km NOCONTENT " + option)
		h.expect("*4\r\n:3\r\n$2\r\nd2\r\n$2\r\nd6\r\n$3\r\nd10\r\n", args...)
	}
}

// Redis 8.12 sorts the first rows of the number's index and then drops
// those the FILTER refuses, so it replies none here.
func TestAggregateFilterBeforeSortWithoutCount(t *testing.T) {
	h := requestHarness(t)
	h.expect("*3\r\n:6\r\n*2\r\n$1\r\nn\r\n$1\r\n6\r\n*2\r\n$1\r\nn\r\n$1\r\n7\r\n",
		strings.Fields("FT.AGGREGATE i * WITHOUTCOUNT FILTER @n>5 SORTBY 1 @n MAX 2")...)
}

func TestSearchExpanderNames(t *testing.T) {
	h := requestHarness(t)
	h.expect("+OK\r\n", "FT.SYNUPDATE", "i", "g1", "runs", "jogs")
	for name, found := range map[string]int{"SBSTEM": 12, "DEFAULT": 12, "SYNONYM": 0, "PHONETIC": 0, "sbstem": 0, "none": 0} {
		h.expect("*1\r\n:"+strconv.Itoa(found)+"\r\n", "FT.SEARCH", "i", "runs", "EXPANDER", name, "LIMIT", "0", "0")
	}
	h.expect("*1\r\n:0\r\n", "FT.SEARCH", "i", "runs", "VERBATIM", "EXPANDER", "SBSTEM", "LIMIT", "0", "0")
}
