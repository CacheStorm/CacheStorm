package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/command"
)

// Commands whose arguments lie in the read buffer store copies: what they
// wrote reads back after the buffer was overwritten, in every form a value
// takes.
func TestLentArgsAreCopiedX(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	for _, name := range []string{"GET", "set", "HSET", "SADD", "ZADD"} {
		if !command.LendsArgs(name) {
			t.Fatalf("%s does not lend its arguments", name)
		}
	}
	long := strings.Repeat("L", 300)
	for _, size := range []int{3, 200} {
		var write, read [][]string
		var want []string
		for i := range size {
			k, f, v := fmt.Sprintf("k%d:%d", size, i), fmt.Sprintf("field%d", i), fmt.Sprintf("value%d", i)
			write = append(write, []string{"SET", k, v}, []string{"SET", k + long, v + long},
				[]string{"HSET", fmt.Sprintf("h%d", size), f, v}, []string{"SADD", fmt.Sprintf("s%d", size), f},
				[]string{"ZADD", fmt.Sprintf("z%d", size), fmt.Sprint(i), f}, []string{"HINCRBY", fmt.Sprintf("n%d", size), f, "7"},
				[]string{"RPUSH", fmt.Sprintf("l%d", size), f}, []string{"LPUSH", fmt.Sprintf("l%d", size), "front", f + long})
			read = append(read, []string{"GET", k}, []string{"GET", k + long},
				[]string{"HGET", fmt.Sprintf("h%d", size), f}, []string{"SISMEMBER", fmt.Sprintf("s%d", size), f},
				[]string{"ZSCORE", fmt.Sprintf("z%d", size), f}, []string{"HGET", fmt.Sprintf("n%d", size), f},
				[]string{"LINDEX", fmt.Sprintf("l%d", size), fmt.Sprint(2*size + i)}, []string{"LINDEX", fmt.Sprintf("l%d", size), fmt.Sprint(2 * (size - 1 - i))})
			want = append(want, v, v+long, v, "1", fmt.Sprint(i), "7", f, f+long)
		}
		pipelineX(t, c, write...)
		pipelineX(t, c, []string{"PING"}, []string{"SET", "other", long})
		for i, v := range pipelineX(t, c, read...) {
			got := string(v.Bulk)
			if v.Type == ':' {
				got = fmt.Sprint(v.Int)
			}
			if got != want[i] {
				t.Fatalf("%q: %q, want %q", read[i], got, want[i])
			}
		}
	}
	if got := c.str("HGET", "h200", "field7"); got != "value7" {
		t.Fatalf("%q", got)
	}
}

// A watched key and a blocked client's key are kept in tables that outlive
// the write that touches them.
func TestLentKeyOfWatchAndWaiterX(t *testing.T) {
	srv := startReplServer(t, nil)
	c, w := dialRepl(t, srv), dialRepl(t, srv)
	w.do("WATCH", "watched")
	pipelineX(t, c, []string{"SET", "watched", "1"}, []string{"INCR", "watched"})
	pipelineX(t, c, []string{"SET", "xxxxxxx", "1"}, []string{"GET", "xxxxxxx"})
	w.do("MULTI")
	w.do("GET", "watched")
	if v := w.do("EXEC"); !v.IsNull {
		t.Fatalf("EXEC ran after the watched key changed: %+v", v)
	}
	w.do("WATCH", "watched")
	w.do("MULTI")
	w.do("GET", "watched")
	if v := w.do("EXEC"); v.IsNull || string(v.Array[0].Bulk) != "2" {
		t.Fatalf("EXEC: %+v", v)
	}
}

// A blocking command reads the socket while it waits, into the buffer the
// commands before it had their arguments in.
func TestLentArgsBeforeBlockingX(t *testing.T) {
	for name := range blockingCommands {
		if command.LendsArgs(name) {
			t.Fatalf("%s blocks and lends its arguments", name)
		}
	}
	srv := startReplServer(t, nil)
	c, other := dialRepl(t, srv), dialRepl(t, srv)
	send := func(cmds ...[]string) {
		var out []byte
		for _, cmd := range cmds {
			out = append(out, encodeArgs(cmd...)...)
		}
		_ = c.conn.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := c.conn.Write(out); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5 {
		k, q := fmt.Sprintf("before%d", i), fmt.Sprintf("queue%d", i)
		send([]string{"SET", k, "one"}, []string{"BLPOP", q, "0"})
		time.Sleep(20 * time.Millisecond)
		send([]string{"SET", "after", "two"}, []string{"GET", k}, []string{"GET", "after"})
		time.Sleep(20 * time.Millisecond)
		other.do("RPUSH", q, "item")
		for _, want := range []string{"OK", "[" + q + " item]", "OK", "one", "two"} {
			v, err := c.rd.ReadValue()
			if err != nil {
				t.Fatal(err)
			}
			if got := str(v); got != want {
				t.Fatalf("%q, want %q", got, want)
			}
		}
	}
}
