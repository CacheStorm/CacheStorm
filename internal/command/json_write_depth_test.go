package command

import (
	"strings"
	"testing"
)

// RedisJSON 8.12 refuses a write that would nest a document 128 levels
// deep: JSON.SET and JSON.MSET leave such a target alone (nil when nothing
// was written), JSON.MERGE does not merge it (and fails on such a new key),
// JSON.ARRAPPEND and JSON.ARRINSERT fail before they add anything, and
// JSON.ARRINSERT checks every target's index first. Redis 8.12.0's replies.
func TestJSONWriteDepthLimit(t *testing.T) {
	h := newLuaHarness(t)
	RegisterJSONCommands(h.router)
	nest := func(n int, inner string) string { return strings.Repeat("[", n) + inner + strings.Repeat("]", n) }
	obj := func(n int) string { return strings.Repeat(`{"a":`, n) + `"s"` + strings.Repeat("}", n) }
	arr := "$" + strings.Repeat("[0]", 119)
	keys := "$" + strings.Repeat(".a", 119)
	for _, c := range []struct {
		doc  string
		cmd  []string
		want string
	}{
		{nest(120, `"s"`), []string{"JSON.SET", "d", arr, nest(8, `"s"`)}, "+OK\r\n"},
		{nest(120, `"s"`), []string{"JSON.SET", "d", arr, nest(9, `"s"`)}, "$-1\r\n"},
		{nest(120, `"s"`), []string{"JSON.SET", "d", "." + strings.Repeat("[0]", 119), nest(9, `"s"`)}, "$-1\r\n"},
		{obj(120), []string{"JSON.SET", "d", keys + ".b", nest(7, `"s"`)}, "+OK\r\n"},
		{obj(120), []string{"JSON.SET", "d", keys + ".b", nest(8, `"s"`)}, "$-1\r\n"},
		{nest(120, `"s"`), []string{"JSON.MSET", "d", arr, nest(9, `"s"`)}, "$-1\r\n"},
		{nest(120, ""), []string{"JSON.ARRAPPEND", "d", arr, nest(7, `"s"`)}, "*1\r\n:1\r\n"},
		{nest(120, ""), []string{"JSON.ARRAPPEND", "d", arr, `"x"`, nest(8, `"s"`)}, "-ERR recursion limit exceeded\r\n"},
		{nest(120, ""), []string{"JSON.ARRINSERT", "d", arr, "0", nest(8, `"s"`)}, "-ERR recursion limit exceeded\r\n"},
		{`{"a":[1],"b":[1,2,3]}`, []string{"JSON.ARRINSERT", "d", "$.*", "2", `"q"`}, "-ERR index out of bounds\r\n"},
		{obj(120), []string{"JSON.MERGE", "d", keys, `{"b":` + nest(8, `"s"`) + "}"}, "$-1\r\n"},
		{obj(120), []string{"JSON.MERGE", "d", keys, `{"b":` + nest(7, `"s"`) + "}"}, "+OK\r\n"},
		{obj(120), []string{"JSON.MERGE", "d", keys + ".c", nest(8, `"s"`)}, "-ERR recursion limit exceeded\r\n"},
	} {
		h.do("DEL", "d")
		h.do("JSON.SET", "d", "$", c.doc)
		before := h.do("JSON.GET", "d")
		got := h.do(c.cmd...)
		if got != c.want {
			t.Errorf("%v: %q, want %q", c.cmd[:2], got, c.want)
		}
		if strings.HasPrefix(c.want, "$-1") || strings.HasPrefix(c.want, "-") {
			if after := h.do("JSON.GET", "d"); after != before {
				t.Errorf("%v changed the document", c.cmd[:2])
			}
		}
	}
}
