package server

import "testing"

// RedisJSON's keyspace events: "json." and the command's name in the
// module class (d), for a write that changed the document (or, for some
// commands, found what it works on), none for a command that ends with an
// error even after a partial write. The events are Redis 8.12.0's.
func TestJSONKeyspaceEvents(t *testing.T) {
	s := startReplServer(t, nil)
	c := dialRepl(t, s)
	c.do("CONFIG", "SET", "notify-keyspace-events", "Edng")
	sub := dialRepl(t, s)
	events := keyEvents(t, sub)
	c.do("JSON.SET", "j", "$", `{"a":1,"b":[1,2],"s":"x","o":{"k":1},"t":true,"e":[]}`)
	sameEvents(t, events(2), "new j", "json.set j")
	for _, step := range []struct {
		cmd  []string
		want string
	}{
		{[]string{"JSON.SET", "j", "$.a", "2"}, "json.set j"},
		{[]string{"JSON.NUMINCRBY", "j", "$.a", "1"}, "json.numincrby j"},
		{[]string{"JSON.NUMMULTBY", "j", "$.a", "1"}, "json.nummultby j"},
		{[]string{"JSON.STRAPPEND", "j", "$.s", `"y"`}, "json.strappend j"},
		{[]string{"JSON.ARRAPPEND", "j", "$.b", "3"}, "json.arrappend j"},
		{[]string{"JSON.ARRINSERT", "j", "$.b", "0", "0"}, "json.arrinsert j"},
		{[]string{"JSON.ARRPOP", "j", "$.b"}, "json.arrpop j"},
		{[]string{"JSON.ARRPOP", "j", ".e"}, "json.arrpop j"}, // a legacy path, an empty array
		{[]string{"JSON.ARRTRIM", "j", "$.b", "0", "-1"}, "json.arrtrim j"},
		{[]string{"JSON.TOGGLE", "j", "$.t"}, "json.toggle j"},
		{[]string{"JSON.MERGE", "j", "$", `{"m":1}`}, "json.merge j"},
		{[]string{"JSON.MSET", "j", "$.n", "1"}, "json.mset j"},
		{[]string{"JSON.FORGET", "j", "$.m"}, "json.del j"},
		{[]string{"JSON.CLEAR", "j", "$.o"}, "json.clear j"},
	} {
		c.do(step.cmd...)
		sameEvents(t, events(1), step.want)
	}
	// None for a write that does nothing or fails.
	c.do("JSON.ARRPOP", "j", "$.e")
	c.do("JSON.SET", "j", "$.a", "5", "NX")
	c.do("JSON.CLEAR", "j", "$.o")
	c.do("JSON.NUMINCRBY", "j", "$.s", "x")
	c.do("JSON.SET", "c", "$", `[{"c":[true,1e300]}]`)
	if got := c.str("JSON.CLEAR", "c", "$..*"); got != "ERR:ERR Path does not exist" {
		t.Fatalf("JSON.CLEAR $..* = %s", got)
	}
	c.do("JSON.DEL", "j")
	sameEvents(t, events(3), "new c", "json.set c", "json.del j")
}
