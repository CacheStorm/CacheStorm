package command

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func introspectionRun(t *testing.T, resp3 bool, args ...string) string {
	t.Helper()
	router := NewRouter()
	RegisterServerCommands(router)
	RegisterClientCommands(router)
	RegisterConfigCommands(router)
	RegisterListCommands(router)
	RegisterStringCommands(router)
	RegisterHashCommands(router)
	router.Register(&CommandDef{Name: "CS.EXT", Handler: cmdPING, Arity: -2, Flags: []string{"write", "fast"}})
	parsed := make([][]byte, len(args)-1)
	for i, a := range args[1:] {
		parsed[i] = []byte(a)
	}
	ctx := newTestContext(strings.ToUpper(args[0]), parsed, store.NewStore())
	buf := &bytes.Buffer{}
	ctx.Writer = resp.NewWriter(buf)
	ctx.Writer.SetRESP3(resp3)
	_ = router.Execute(ctx)
	return buf.String()
}

func TestCommandIntrospectionReplies(t *testing.T) {
	for _, tc := range []struct {
		resp3 bool
		args  []string
		want  string
	}{
		{false, []string{"COMMAND", "GETKEYSANDFLAGS", "LMOVE", "a", "b", "LEFT", "RIGHT"},
			"*2\r\n*2\r\n$1\r\na\r\n*3\r\n+RW\r\n+access\r\n+delete\r\n*2\r\n$1\r\nb\r\n*2\r\n+RW\r\n+insert\r\n"},
		{true, []string{"COMMAND", "GETKEYSANDFLAGS", "LMOVE", "a", "b", "LEFT", "RIGHT"},
			"*2\r\n*2\r\n$1\r\na\r\n~3\r\n+RW\r\n+access\r\n+delete\r\n*2\r\n$1\r\nb\r\n~2\r\n+RW\r\n+insert\r\n"},
		{false, []string{"COMMAND", "GETKEYS", "LMPOP", "2", "x", "y", "LEFT"}, "*2\r\n$1\r\nx\r\n$1\r\ny\r\n"},
		{false, []string{"COMMAND", "GETKEYS", "PING"}, "-ERR The command has no key arguments\r\n"},
		{false, []string{"COMMAND", "GETKEYS", "NOSUCH"}, "-ERR Invalid command specified\r\n"},
		{false, []string{"COMMAND", "GETKEYS", "GET"}, "-ERR Invalid number of arguments specified for command\r\n"},
		{false, []string{"COMMAND", "GETKEYSANDFLAGS", "SET", "k", "v", "GET"}, "*1\r\n*2\r\n$1\r\nk\r\n*3\r\n+RW\r\n+access\r\n+update\r\n"},
		{false, []string{"COMMAND", "GETKEYS", "CS.EXT", "k"}, "*1\r\n$1\r\nk\r\n"},
		{false, []string{"COMMAND", "INFO", "client|kill", "nosuch"},
			"*2\r\n*10\r\n$11\r\nclient|kill\r\n:-3\r\n*4\r\n+admin\r\n+noscript\r\n+loading\r\n+stale\r\n:0\r\n:0\r\n:0\r\n*4\r\n+@admin\r\n+@slow\r\n+@dangerous\r\n+@connection\r\n*0\r\n*0\r\n*0\r\n$-1\r\n"},
		{false, []string{"COMMAND", "INFO", "cs.ext"},
			"*1\r\n*10\r\n$6\r\ncs.ext\r\n:-2\r\n*2\r\n+write\r\n+fast\r\n:1\r\n:1\r\n:1\r\n*2\r\n+@write\r\n+@fast\r\n*0\r\n*0\r\n*0\r\n"},
		{true, []string{"COMMAND", "DOCS", "cs.ext", "nosuch"},
			"%1\r\n$6\r\ncs.ext\r\n%4\r\n$7\r\nsummary\r\n$29\r\nCacheStorm extension command.\r\n$5\r\nsince\r\n$5\r\n0.1.0\r\n$5\r\ngroup\r\n$6\r\nmodule\r\n$6\r\nmodule\r\n$10\r\ncachestorm\r\n"},
		{false, []string{"COMMAND", "BOGUS"}, "-ERR unknown subcommand 'BOGUS'. Try COMMAND HELP.\r\n"},
		{false, []string{"CLIENT", "NO-EVICT", "on"}, "+OK\r\n"},
		{false, []string{"CLIENT", "NO-EVICT", "maybe"}, "-ERR syntax error\r\n"},
		{false, []string{"CONFIG", "SET", "nosuchparam", "1"}, "-ERR Unknown option or number of arguments for CONFIG SET - 'nosuchparam'\r\n"},
		{false, []string{"CONFIG", "SET", "maxmemory-samples", "x"},
			"-ERR CONFIG SET failed (possibly related to argument 'maxmemory-samples') - argument couldn't be parsed into an integer\r\n"},
	} {
		if got := introspectionRun(t, tc.resp3, tc.args...); got != tc.want {
			t.Errorf("%v (resp3=%v):\n got %q\nwant %q", tc.args, tc.resp3, got, tc.want)
		}
	}
	if got := introspectionRun(t, false, "COMMAND", "DOCS", "get"); !strings.HasPrefix(got, "*2\r\n$3\r\nget\r\n*10\r\n$7\r\nsummary\r\n$15\r\nReads a string.\r\n") {
		t.Errorf("COMMAND DOCS get: %q", got)
	}
}

func TestCommandMetaCoversRedisTable(t *testing.T) {
	for name := range redisNativeCommandSpecs {
		m := redisCommandMeta(name)
		if m == nil || m.docs() == nil {
			t.Fatalf("%s has no generated COMMAND INFO/DOCS entry", name)
		}
		if m.arity != redisNativeCommandSpecs[name].Arity {
			t.Fatalf("%s arity %d, spec %d", name, m.arity, redisNativeCommandSpecs[name].Arity)
		}
	}
	for sub := range redisSubcommandCategories {
		if redisCommandMeta(sub) == nil {
			t.Fatalf("subcommand %s missing", sub)
		}
	}
}

func TestCommandDocsAreOurOwnWords(t *testing.T) {
	var check func(name string, docs *resp.Value)
	check = func(name string, docs *resp.Value) {
		if commandSummary(name) != docsText(docs, "summary") {
			t.Errorf("%s: summary %q", name, docsText(docs, "summary"))
		}
		if pairsField(docs, "history") != nil {
			t.Errorf("%s has a history", name)
		}
		if formula := docsText(docs, "complexity"); formula != "" && (!strings.HasPrefix(formula, "O(") || !strings.HasSuffix(formula, ")")) {
			t.Errorf("%s: complexity %q is more than a formula", name, formula)
		}
		if pairsField(docs, "deprecated_since") != nil && docsText(docs, "replaced_by") == "" && moduleCommand(name) == nil {
			t.Errorf("%s is deprecated and names no replacement", name)
		}
		if subs := pairsField(docs, "subcommands"); subs != nil {
			for i := 0; i+1 < len(subs.Array); i += 2 {
				check(string(subs.Array[i].Bulk), subs.Array[i+1])
			}
		}
	}
	for name := range redisCommandDocsRESP3 {
		if commandSummary(name) == "" {
			t.Errorf("%s has no summary", name)
		}
		check(name, redisCommandMeta(name).docs())
	}
	for name, raw := range redisModuleCommands {
		if docs := moduleCommand(name).docs(); docs != nil {
			check(name, docs)
		}
		if strings.Contains(raw.docs, "$7\r\nsummary\r\n") {
			t.Errorf("%s: the table holds a summary", name)
		}
	}
	for name, raw := range redisCommandDocsRESP3 {
		if strings.Contains(raw, "$7\r\nsummary\r\n") || strings.Contains(raw, "$7\r\nhistory\r\n") {
			t.Errorf("%s: the table holds a summary or a history", name)
		}
	}
}

func docsText(docs *resp.Value, key string) string {
	if v := pairsField(docs, key); v != nil {
		return string(v.Bulk)
	}
	return ""
}

func TestHelpDescribesEverySubcommand(t *testing.T) {
	for container, lines := range subcommandSyntax {
		listed := map[string]bool{"help": true}
		for _, syntax := range lines {
			sub, _, _ := strings.Cut(strings.ToLower(syntax), " ")
			listed[sub] = true
			if commandSummary(container+"|"+sub) == "" {
				t.Errorf("%s %s has no summary", container, sub)
			}
		}
		if subs := pairsField(redisCommandMeta(container).docs(), "subcommands"); subs != nil {
			for i := 0; i < len(subs.Array); i += 2 {
				_, sub, _ := strings.Cut(string(subs.Array[i].Bulk), "|")
				if !listed[sub] && sub != "slaves" && sub != "syncslots" {
					t.Errorf("%s HELP leaves out %s", container, sub)
				}
			}
		}
		if got := helpReply(container); len(got) != 2*len(lines)+3 || got[len(got)-2].Str != "HELP" {
			t.Errorf("%s HELP has %d lines", container, len(got))
		}
	}
	for _, container := range []string{"CLIENT", "COMMAND", "CONFIG"} {
		if got := introspectionRun(t, false, container, "HELP"); !strings.Contains(got, "\r\n+"+container+" subcommands:\r\n") {
			t.Errorf("%s HELP = %q", container, got)
		}
	}
}
