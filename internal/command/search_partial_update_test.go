package command

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"
)

// maxDocID reads FT.INFO's max_doc_id of index name.
func maxDocID(t *testing.T, h *cursorHarness, name string) int {
	t.Helper()
	m := regexp.MustCompile(`max_doc_id\r\n:(\d+)\r\n`).FindStringSubmatch(h.do("FT.INFO", name))
	if m == nil {
		t.Fatalf("FT.INFO %s lacks max_doc_id", name)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// RediSearch 8.12 reindexes a hash (under a new document id) for a write
// only when the fields the write changed include one the index reads: a
// write of other fields, or of none (HDEL of a missing field, HSETNX of a
// present one), leaves an indexed document as it is, while a key it does
// not hold yet is indexed whatever the write. HEXPIRE and HPERSIST keep
// the document, unless one of the index's fields gains its first expiry.
// The ids are Redis 8.12's.
func TestFTHashWritesReindexAsRediSearch812(t *testing.T) {
	steps := []struct {
		args []string
		id   int
	}{
		{[]string{"HSET", "d:1", "w", "a", "z", "1"}, 1},
		{[]string{"HSET", "d:1", "z", "2"}, 1},
		{[]string{"HSET", "d:1", "z", "2"}, 1},
		{[]string{"HSET", "d:1", "w", "a"}, 2},
		{[]string{"HSET", "d:1", "w", "b"}, 3},
		{[]string{"HSETNX", "d:1", "y", "1"}, 3},
		{[]string{"HINCRBY", "d:1", "q", "1"}, 3},
		{[]string{"HDEL", "d:1", "q"}, 3},
		{[]string{"HDEL", "d:1", "nope"}, 3},
		{[]string{"HSET", "d:1", "z", "2", "w", "b"}, 4},
		{[]string{"HSET", "d:2", "z", "1"}, 5},
		{[]string{"HSET", "d:2", "z", "3"}, 5},
		{[]string{"HSET", "d:2", "w", "x"}, 6},
		{[]string{"HDEL", "d:2", "w"}, 7},
		{[]string{"HDEL", "d:2", "z"}, 7},
		{[]string{"HSET", "d:3", "z", "1", "w", "q"}, 8},
		{[]string{"HEXPIRE", "d:3", "100", "FIELDS", "1", "z"}, 8},
		{[]string{"HPERSIST", "d:3", "FIELDS", "1", "z"}, 8},
		{[]string{"HGETDEL", "d:3", "FIELDS", "1", "z"}, 8},
		{[]string{"HINCRBYFLOAT", "d:3", "f", "0"}, 8},
		{[]string{"HEXPIRE", "d:3", "100", "FIELDS", "1", "w"}, 9},
		{[]string{"HEXPIRE", "d:3", "200", "FIELDS", "1", "w"}, 9},
		{[]string{"HPERSIST", "d:3", "FIELDS", "1", "w"}, 9},
		{[]string{"HEXPIRE", "d:3", "100", "FIELDS", "1", "w"}, 10},
		{[]string{"HSET", "d:3", "w", "c"}, 11},
		{[]string{"COPY", "d:3", "d:4"}, 12},
		{[]string{"RENAME", "d:4", "d:5"}, 12},
		{[]string{"EXPIRE", "d:5", "100"}, 12},
		{[]string{"HSET", "d:6", "w", "a", "zz", "1"}, 13},
		{[]string{"HEXPIRE", "d:6", "100", "FIELDS", "1", "zz"}, 13},
		{[]string{"HEXPIRE", "d:6", "200", "XX", "FIELDS", "2", "w", "zz"}, 13},
		{[]string{"HEXPIRE", "d:6", "100", "NX", "FIELDS", "1", "w"}, 14},
		{[]string{"HEXPIRE", "d:6", "100", "NX", "FIELDS", "1", "w"}, 14},
	}
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "w", "TEXT")
	for _, s := range steps {
		h.do(s.args...)
		if got := maxDocID(t, h, "i"); got != s.id {
			t.Fatalf("after %v: max_doc_id %d, want %d", s.args, got, s.id)
		}
	}
}

// A write of only the SCORE_FIELD, PAYLOAD_FIELD or VECTOR fields updates
// an indexed document in place, keeping its id, when the key has no
// expiry and a vector has the field's size (a vector it cannot read fails
// the document, which takes no id); LANGUAGE_FIELD, INDEXMISSING vectors,
// a FILTER and a field read twice (as a vector and as text) reindex, and
// HEXPIRE and HPERSIST do in an index with INDEXMISSING fields. The ids
// are Redis 8.12's.
func TestFTHashInPlaceUpdatesAsRediSearch812(t *testing.T) {
	v1, v2 := string([]byte{0, 0, 0x80, 0x3f, 0, 0, 0, 0x40}), string([]byte{0, 0, 0x40, 0x40, 0, 0, 0x80, 0x40})
	indexes := []struct {
		name string
		args []string
	}{
		{"i1", []string{"SCORE_FIELD", "sc", "PAYLOAD_FIELD", "pl", "LANGUAGE_FIELD", "lg", "SCHEMA", "w", "TEXT", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2"}},
		{"i2", []string{"FILTER", `@z=="1"`, "SCHEMA", "w", "TEXT"}},
		{"i3", []string{"SCHEMA", "w", "TEXT", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "INDEXMISSING"}},
		{"i4", []string{"SCHEMA", "w", "TEXT", "w", "AS", "w2", "TAG", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2", "v", "AS", "vt", "TEXT"}},
	}
	steps := []struct {
		args []string
		ids  [4]int
	}{
		{[]string{"HSET", "d:1", "w", "a", "v", v1, "sc", "0.5", "pl", "x", "z", "1"}, [4]int{1, 1, 1, 1}},
		{[]string{"HSET", "d:1", "sc", "0.7"}, [4]int{1, 2, 1, 1}},
		{[]string{"HSET", "d:1", "pl", "y"}, [4]int{1, 3, 1, 1}},
		{[]string{"HSET", "d:1", "v", v2}, [4]int{1, 4, 2, 2}},
		{[]string{"HSET", "d:1", "v", "abc"}, [4]int{1, 5, 2, 2}},
		{[]string{"HSET", "d:1", "v", v1}, [4]int{2, 6, 3, 3}},
		{[]string{"HSET", "d:1", "lg", "english"}, [4]int{3, 7, 3, 3}},
		{[]string{"EXPIRE", "d:1", "1000"}, [4]int{3, 7, 3, 3}},
		{[]string{"HSET", "d:1", "sc", "0.2"}, [4]int{4, 8, 3, 3}},
		{[]string{"PERSIST", "d:1"}, [4]int{4, 8, 3, 3}},
		{[]string{"HSET", "d:1", "sc", "0.3"}, [4]int{4, 9, 3, 3}},
		{[]string{"HSET", "d:1", "zz", "1"}, [4]int{4, 10, 3, 3}},
		{[]string{"HEXPIRE", "d:1", "1000", "FIELDS", "1", "zz"}, [4]int{4, 10, 4, 3}},
		{[]string{"HSET", "d:1", "sc", "0.4"}, [4]int{5, 11, 4, 3}},
		{[]string{"HPERSIST", "d:1", "FIELDS", "1", "zz"}, [4]int{5, 11, 5, 3}},
		{[]string{"HSET", "d:2", "w", "b", "z", "1"}, [4]int{6, 12, 6, 4}},
		{[]string{"HSET", "d:2", "pl", "q"}, [4]int{6, 13, 6, 4}},
		{[]string{"HDEL", "d:2", "pl"}, [4]int{6, 14, 6, 4}},
	}
	h := newSearchHarness(t)
	for _, idx := range indexes {
		h.expect("+OK\r\n", append([]string{"FT.CREATE", idx.name, "ON", "HASH", "PREFIX", "1", "d:"}, idx.args...)...)
	}
	for _, s := range steps {
		h.do(s.args...)
		for i, idx := range indexes {
			if got := maxDocID(t, h, idx.name); got != s.ids[i] {
				t.Fatalf("after %q: %s max_doc_id %d, want %d", s.args, idx.name, got, s.ids[i])
			}
		}
	}
}

// RediSearch 8.12 keeps a term's documents in blocks of 100 and a tag
// value's in blocks of 1000, and its garbage collector rewrites a block
// that lost documents from the ones left, in place: blocks a write took
// documents from stay part full until the last one fills again. The
// figures are Redis 8.12's, its collector run after each write.
func TestFTInvertedIndexBlocksAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	RegisterStringCommands(h.router)
	h.expect("+OK\r\n", "FT.CREATE", "i", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "w", "TEXT", "tg", "TAG")
	write := func(args ...string) {
		h.do(args...)
		h.do("FT.SEARCH", "i", "*", "LIMIT", "0", "0")
	}
	for k := range 250 {
		write("HSET", fmt.Sprintf("d:%d", k), "w", "hello", "tg", "a")
	}
	for k := 0; k < 200; k += 2 {
		write("DEL", fmt.Sprintf("d:%d", k))
	}
	for k := 201; k < 241; k++ {
		write("HINCRBY", fmt.Sprintf("d:%d", k), "cnt", "1")
	}
	for k := 300; k < 361; k++ {
		write("HSET", fmt.Sprintf("d:%d", k), "w", "hello", "tg", "a")
	}
	info := h.do("FT.INFO", "i")
	for _, want := range []string{"num_records\r\n:422\r\n", "total_inverted_index_blocks\r\n:5\r\n", "max_doc_id\r\n:311\r\n"} {
		if !regexp.MustCompile(regexp.QuoteMeta(want)).MatchString(info) {
			t.Errorf("FT.INFO lacks %q", want)
		}
	}
}
