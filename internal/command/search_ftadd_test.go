package command

import (
	"strings"
	"testing"
)

// FT.ADD and its alias FT.SAFEADD as RediSearch 8.12 runs them: the score as Redis reads a double, options and their
// errors in its order, the key's type, NOCREATE, REPLACE [PARTIAL], an IF
// expression over the document's schema fields (NOADD when false or when
// a value is missing), and __score, __language and __payload written
// with the document, which the index's rule then takes. The replies are
// Redis 8.12's.
func TestFTAddAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	RegisterStringCommands(h.router)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"FT.CREATE", "i", "PREFIX", "1", "d:", "SCHEMA", "t", "TEXT", "n", "NUMERIC"}, "+OK\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "x", "FIELDS", "t", "a"}, "-SEARCH_ADD_ARGS Could not parse document score\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "2", "FIELDS", "t", "a"}, "-SEARCH_ADD_ARGS Score must be between 0 and 1\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "1e400", "FIELDS", "t", "a"}, "-SEARCH_ADD_ARGS Could not parse document score\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "nan", "FIELDS", "t", "a"}, "-SEARCH_ADD_ARGS Could not parse document score\r\n"},
		{[]string{"FT.ADD", "i", "d:a", " 0.5", "FIELDS", "t", "a"}, "-SEARCH_ADD_ARGS Could not parse document score\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "0.5"}, "-SEARCH_ADD_ARGS No field list found\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "0.5", "FIELDS", "t"}, "-SEARCH_ADD_ARGS Fields must be specified in FIELD VALUE pairs\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "0.5", "LANGUAGE"}, "-SEARCH_ADD_ARGS Parsing error for document option LANGUAGE: Expected an argument, but none provided\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "0.5", "LANGUAGE", "klingon", "FIELDS", "t", "a"}, "-SEARCH_ADD_ARGS Unsupported language\r\n"},
		{[]string{"FT.ADD", "i", "d:a", "0.5", "NOSAVE", "FIELDS", "t", "a"}, "-SEARCH_ADD_ARGS Unknown keyword `NOSAVE` provided\r\n"},
		{[]string{"FT.SAFEADD", "i", "d:a", "0.5", "BOGUS", "FIELDS", "t", "a"}, "-SEARCH_ADD_ARGS Unknown keyword `BOGUS` provided\r\n"},
		{[]string{"FT.ADD", "nosuch", "d:a", "1", "FIELDS", "t", "a"}, "-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n"},
		{[]string{"HSET", "d:1", "t", "hello", "n", "5", "x", "7"}, ":3\r\n"},
		{[]string{"FT.ADD", "i", "d:1", "1", "FIELDS", "n", "5"}, "-SEARCH_DOCUMENT_EXISTS Document already exists\r\n"},
		{[]string{"FT.ADD", "i", "d:1", "1", "REPLACE", "PARTIAL", "IF", "@n>10", "FIELDS", "n", "5"}, "+NOADD\r\n"},
		{[]string{"FT.ADD", "i", "d:1", "1", "REPLACE", "PARTIAL", "IF", "@x>1", "FIELDS", "n", "5"}, "-SEARCH_PROP_NOT_FOUND Property not loaded nor in pipeline: `x`\r\n"},
		{[]string{"FT.ADD", "i", "d:1", "1", "REPLACE", "PARTIAL", "IF", "@n>", "FIELDS", "n", "5"}, "-SEARCH_EXPR Syntax error at offset 2 near 'n'\r\n"},
		{[]string{"FT.ADD", "i", "d:1", "1", "REPLACE", "PARTIAL", "IF", "@t>1", "FIELDS", "n", "5"}, "-Error converting string\r\n"},
		{[]string{"FT.ADD", "i", "d:1", "1", "REPLACE", "PARTIAL", "IF", "@t=='hello'", "FIELDS", "n", "6"}, "+OK\r\n"},
		{[]string{"HGETALL", "d:1"}, "*8\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n$1\r\n6\r\n$1\r\nx\r\n$1\r\n7\r\n$7\r\n__score\r\n$1\r\n1\r\n"},
		{[]string{"SET", "d:s", "str"}, "+OK\r\n"},
		{[]string{"FT.ADD", "i", "d:s", "1", "REPLACE", "FIELDS", "n", "5"}, "-SEARCH_REDIS_KEY_TYPE_BAD Invalid Redis key\r\n"},
		{[]string{"FT.ADD", "i", "d:3", "1", "NOCREATE", "FIELDS", "n", "5"}, "-SEARCH_DOC_NOT_FOUND Document does not exist\r\n"},
		{[]string{"FT.INFO", "i"}, "DEF:*10\r\n+key_type\r\n+HASH\r\n+prefixes\r\n*1\r\n+d:\r\n+default_score\r\n$1\r\n1\r\n+score_field\r\n+__score\r\n+indexes_all\r\n+false\r\n"},
		{[]string{"FT.SAFEADD", "i", "d:5", "0.5", "LANGUAGE", "FRENCH", "PAYLOAD", "p", "FIELDS", "t", "manger"}, "+OK\r\n"},
		{[]string{"HGETALL", "d:5"}, "*8\r\n$1\r\nt\r\n$6\r\nmanger\r\n$7\r\n__score\r\n$3\r\n0.5\r\n$10\r\n__language\r\n$6\r\nFRENCH\r\n$9\r\n__payload\r\n$1\r\np\r\n"},
		{[]string{"FT.ADD", "i", "d:6", "1", "FIELDS", "t", "manger"}, "+OK\r\n"},
		{[]string{"FT.SEARCH", "i", "manger", "WITHSCORES", "NOCONTENT", "SCORER", "DOCSCORE"}, "*5\r\n:2\r\n$3\r\nd:6\r\n$1\r\n1\r\n$3\r\nd:5\r\n$3\r\n0.5\r\n"},
		{[]string{"FT.ADD", "i", "d:6", "1", "REPLACE", "FIELDS", "n", "1"}, "+OK\r\n"},
		{[]string{"HGETALL", "d:6"}, "*2\r\n$1\r\nn\r\n$1\r\n1\r\n"},
	} {
		got := h.do(c.args...)
		if def, ok := strings.CutPrefix(c.want, "DEF:"); ok {
			if !strings.Contains(got, "+index_definition\r\n"+def+"+attributes") {
				t.Errorf("%v: index_definition is not %q in %q", c.args, def, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%v:\n got %q\nwant %q", c.args, got, c.want)
		}
	}
}

// FT.GET finds no document at a key the index does not cover (Redis 8.12).
func TestFTGetIgnoresKeysOutsideTheIndex(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "PREFIX", "1", "d:", "SCHEMA", "t", "TEXT")
	h.expect(":1\r\n", "HSET", "e:1", "t", "z")
	h.expect(":1\r\n", "HSET", "d:1", "t", "a")
	h.expect("$-1\r\n", "FT.GET", "i", "e:1")
	h.expect("*2\r\n$1\r\nt\r\n$1\r\na\r\n", "FT.GET", "i", "d:1")
}

// A field the schema renames may be named either way in IF: an AOF holds the
// commands as they were sent.
func TestFTAddConditionTakesBothNamesOfAField(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "n", "AS", "m", "NUMERIC")
	h.expect(":1\r\n", "HSET", "d", "n", "5")
	h.expect("+OK\r\n", "FT.ADD", "i", "d", "1", "REPLACE", "IF", "@n==5", "FIELDS", "n", "6")
	h.expect("+NOADD\r\n", "FT.ADD", "i", "d", "1", "REPLACE", "IF", "@m==5", "FIELDS", "n", "7")
}

// An empty payload is none (Redis 8.12).
func TestFTSearchEmptyPayload(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "PAYLOAD_FIELD", "p", "SCHEMA", "t", "TEXT")
	h.expect(":2\r\n", "HSET", "d", "t", "x", "p", "")
	h.expect("*3\r\n:1\r\n$1\r\nd\r\n$-1\r\n", "FT.SEARCH", "i", "x", "WITHPAYLOADS", "NOCONTENT")
}
