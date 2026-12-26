package server

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func TestHTTPRefusesAdministrativeCommands(t *testing.T) {
	for _, name := range []string{"SWAPDB", "MIGRATE", "RESTORE-ASKING", "FAILOVER", "SENTINEL"} {
		if !httpDangerousCommands[name] {
			t.Errorf("%s is allowed", name)
		}
	}
}

func TestScriptOverHTTPObeysTheRefusals(t *testing.T) {
	run := func(script string) string {
		var out strings.Builder
		ctx := command.NewContext("EVAL", [][]byte{[]byte(script), []byte("0")}, store.NewStore(), resp.NewWriter(&out))
		ctx.Refuses = func(cmd string) bool { return httpDangerousCommands[cmd] }
		r := command.NewRouter()
		command.RegisterStringCommands(r)
		command.RegisterServerCommands(r)
		command.RegisterScriptCommands(r)
		if err := r.Execute(ctx); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run("return redis.call('SET', 'k', 'v')"); got != "+OK\r\n" {
		t.Fatalf("SET from a script: %q", got)
	}
	if got := run("return redis.call('flushall')"); !strings.Contains(got, "not allowed from script") {
		t.Fatalf("FLUSHALL from a script: %q", got)
	}
}
