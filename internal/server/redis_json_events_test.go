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

// RedisTimeSeries' keyspace events: ts.add for every sample TS.ADD and
// TS.MADD were given (taken or not), ts.add:dest for a compaction bucket a
// sample closed (before the source's event), ts.incrby/ts.decrby in the
// generic class, and ts.create, ts.alter, ts.del, ts.createrule:src/dest
// and ts.deleterule:src/dest on success. The events are Redis 8.12.0's.
func TestTimeSeriesKeyspaceEvents(t *testing.T) {
	s := startReplServer(t, nil)
	c := dialRepl(t, s)
	c.do("CONFIG", "SET", "notify-keyspace-events", "Edg")
	sub := dialRepl(t, s)
	events := keyEvents(t, sub)
	for _, step := range []struct {
		cmd  []string
		want []string
	}{
		{[]string{"TS.CREATE", "src"}, []string{"ts.create src"}},
		{[]string{"TS.CREATE", "dst"}, []string{"ts.create dst"}},
		{[]string{"TS.CREATERULE", "src", "dst", "AGGREGATION", "sum", "10"}, []string{"ts.createrule:src src", "ts.createrule:dest dst"}},
		{[]string{"TS.ADD", "src", "5", "1"}, []string{"ts.add src"}},
		{[]string{"TS.ADD", "src", "x", "1"}, []string{"ts.add src"}},
		{[]string{"TS.ADD", "src", "15", "1"}, []string{"ts.add:dest dst", "ts.add src"}},
		{[]string{"TS.MADD", "src", "25", "1", "nokey", "1", "1"}, []string{"ts.add:dest dst", "ts.add src", "ts.add nokey"}},
		{[]string{"TS.INCRBY", "src", "1", "TIMESTAMP", "40"}, []string{"ts.add:dest dst", "ts.incrby src"}},
		{[]string{"TS.DECRBY", "src", "1", "TIMESTAMP", "41"}, []string{"ts.decrby src"}},
		{[]string{"TS.ALTER", "src", "LABELS", "a", "b"}, []string{"ts.alter src"}},
		{[]string{"TS.DEL", "src", "0", "1"}, []string{"ts.del src"}},
		{[]string{"TS.DELETERULE", "src", "dst"}, []string{"ts.deleterule:src src", "ts.deleterule:dest dst"}},
	} {
		c.do(step.cmd...)
		sameEvents(t, events(len(step.want)), step.want...)
	}
	// None for a failed TS.INCRBY or TS.CREATE.
	c.do("TS.INCRBY", "src", "1", "TIMESTAMP", "1")
	c.do("TS.CREATE", "src")
	c.do("DEL", "dst")
	sameEvents(t, events(1), "del dst")
}
