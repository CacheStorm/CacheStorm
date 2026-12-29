package server

import (
	"bytes"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"unsafe"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/resp"
)

// Every test of this package that sends a pipeline checks the contexts
// followCommand makes: field by field they have to be what a context made
// from the connection is, or something of an earlier command is left.
//
// They also have the arguments lent out of a read buffer overwritten once
// their pipeline has run, so whatever kept one is met later.
func init() {
	resp.SpoilReturnedArgs = true
	checkFollowed = func(c *Connection) {
		var fresh command.Context
		c.fillContext(&fresh, c.ctx.Store, c.ctx.StartTime)
		fresh.Tally = c.ctx.Tally
		if diff := contextDiff(&fresh, &c.ctx); diff != "" {
			panic(fmt.Sprintf("%s after another command: %s differs", c.run.cmd, diff))
		}
	}
}

func contextDiff(a, b *command.Context) string {
	t := reflect.TypeOf(*a)
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Name == "router" {
			// Admit and Execute set it before anything reads it.
			continue
		}
		at := func(ctx *command.Context) []byte {
			return unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(ctx), f.Offset)), f.Type.Size())
		}
		if !bytes.Equal(at(a), at(b)) {
			return f.Name
		}
	}
	return ""
}

func TestContextDiffSeesFieldsX(t *testing.T) {
	var a, b command.Context
	if got := contextDiff(&a, &b); got != "" {
		t.Fatalf("equal contexts differ in %s", got)
	}
	b.ClientName = "x"
	if got := contextDiff(&a, &b); got != "ClientName" {
		t.Fatalf("%q, want ClientName", got)
	}
	b = command.Context{}
	b.PropagateAs()
	if got := contextDiff(&a, &b); got != "perCall" {
		t.Fatalf("%q, want perCall", got)
	}
}

// A pipeline that changes the connection between key commands answers what
// the same commands answer one at a time.
func TestFollowedCommandsMatchSingleX(t *testing.T) {
	cmds := [][]string{
		{"SET", "k", "1"}, {"GET", "k"}, {"SET", "k", "2", "NX"}, {"GET", "k"},
		{"SELECT", "3"}, {"GET", "k"}, {"SET", "k", "db3"}, {"GET", "k"}, {"SELECT", "0"}, {"GET", "k"},
		{"MULTI"}, {"INCR", "k"}, {"GET", "k"}, {"EXEC"}, {"GET", "k"},
		{"WATCH", "k"}, {"SET", "k", "9"}, {"MULTI"}, {"GET", "k"}, {"EXEC"}, {"GET", "k"},
		{"HELLO", "3"}, {"HSET", "h", "f", "v"}, {"HGETALL", "h"}, {"HELLO", "2"}, {"HGETALL", "h"},
		{"SET", "ex", "v", "PX", "100000"}, {"SET", "k", "7", "TAGS", "t1"}, {"SET", "k", "8"}, {"TAGS", "k"},
		{"GET", "h"}, {"LPUSH", "k", "x"}, {"GET", "k"}, {"SPOP", "none"}, {"INCR", "k"},
		{"ACL", "SETUSER", "u", "on", "nopass", "+@all", "~k*"}, {"AUTH", "u", "x"}, {"GET", "k"}, {"GET", "ex"},
		{"SET", "k", "u"}, {"GET", "k"}, {"AUTH", "default", ""}, {"GET", "ex"},
		{"CLIENT", "SETNAME", "me"}, {"GET", "k"}, {"CLIENT", "GETNAME"},
		{"COPY", "k", "kk", "DB", "2"}, {"MOVE", "k", "4"}, {"GET", "k"}, {"SET", "k", "z"},
		{"SWAPDB", "0", "2"}, {"GET", "kk"}, {"GET", "k"}, {"SET", "kk", "after"}, {"GET", "kk"},
	}
	flat := func(c *replClient, one bool) []string {
		var out []string
		if one {
			for _, cmd := range cmds {
				out = append(out, replyTextX(pipelineX(t, c, cmd)[0]))
			}
			return out
		}
		for _, v := range pipelineX(t, c, cmds...) {
			out = append(out, replyTextX(v))
		}
		return out
	}
	single := flat(dialRepl(t, startReplServer(t, nil)), true)
	batch := flat(dialRepl(t, startReplServer(t, nil)), false)
	for i := range cmds {
		if single[i] != batch[i] {
			t.Errorf("%q: %s in a pipeline, %s alone", cmds[i], batch[i], single[i])
		}
	}
}

func replyTextX(v *resp.Value) string {
	if v == nil {
		return "nil"
	}
	out := fmt.Sprintf("%c%s%d%s%t%s", v.Type, v.Str, v.Int, v.Bulk, v.IsNull, v.Err)
	for _, e := range v.Array {
		out += "[" + replyTextX(e) + "]"
	}
	for _, k := range slices.Sorted(maps.Keys(v.Map)) {
		out += "{" + k + ":" + replyTextX(v.Map[k]) + "}"
	}
	return out
}
