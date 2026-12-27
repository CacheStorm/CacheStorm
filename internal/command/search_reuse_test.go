package command

import (
	"testing"
	"time"
)

// A name a step makes is not the hash field of that name, and a key past its
// time is not found though the index still has it.
func TestAggregateReadsNoMadeNames(t *testing.T) {
	h := newSearchHarness(t)
	h.do("FT.CREATE", "i", "SCHEMA", "n", "NUMERIC", "SORTABLE", "g", "TAG", "SORTABLE")
	h.do("HSET", "a", "n", "1", "g", "X", "z", "77", "c", "88")
	h.do("HSET", "b", "n", "2", "g", "x", "z", "78", "c", "89")
	h.expect("*2\r\n:2\r\n*6\r\n$1\r\nn\r\n$1\r\n2\r\n$1\r\nz\r\n$1\r\n3\r\n$1\r\nc\r\n$2\r\n89\r\n",
		"FT.AGGREGATE", "i", "*", "APPLY", "@n + 1", "AS", "z", "LOAD", "2", "@z", "@c", "SORTBY", "2", "@n", "DESC", "MAX", "1")
	h.expect("*2\r\n:1\r\n*4\r\n$1\r\ng\r\n$1\r\nx\r\n$1\r\nc\r\n$1\r\n2\r\n",
		"FT.AGGREGATE", "i", "*", "GROUPBY", "1", "@g", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@c", "ASC")
	h.do("PEXPIRE", "b", "20")
	time.Sleep(40 * time.Millisecond)
	h.expect("*2\r\n:1\r\n*2\r\n$1\r\ns\r\n$1\r\n1\r\n",
		"FT.AGGREGATE", "i", "*", "GROUPBY", "0", "REDUCE", "SUM", "1", "@n", "AS", "s")
}
