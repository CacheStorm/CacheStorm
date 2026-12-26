package command

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func TestFunctionCreateBlocksOSExecute(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "pwned")
	reg := NewFunctionRegistry(store.NewStore())
	code := "os.execute('touch " + marker + "')\nredis.register_function('f', function() return 1 end)"
	if err := reg.CreateLibrary("evil", code, true); err == nil {
		t.Fatal("CreateLibrary allowed os.execute")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("CreateLibrary executed shell command and created file")
	}
}

func TestJSONSetAndMergeAcceptBinaryBSON(t *testing.T) {
	s := store.NewStore()
	r := NewRouter()
	RegisterJSONCommands(r)
	exec := func(name string, args ...[]byte) *resp.Value {
		var buf bytes.Buffer
		_ = r.Execute(NewContext(name, args, s, resp.NewWriter(&buf)))
		v, _ := resp.NewReader(&buf).ReadValue()
		return v
	}
	bsonNeg := []byte("\x0c\x00\x00\x00\x10a\x00\xff\xff\xff\xff\x00")
	if got := exec("JSON.SET", []byte("k"), []byte("$"), bsonNeg, []byte("FORMAT"), []byte("BSON")); got == nil || got.Str != "OK" {
		t.Fatalf("JSON.SET binary BSON = %+v", got)
	}
	if got := exec("JSON.MERGE", []byte("k"), []byte("$"), bsonNeg, []byte("FORMAT"), []byte("BSON")); got == nil || got.Str != "OK" {
		t.Fatalf("JSON.MERGE binary BSON = %+v", got)
	}
}

func TestLRemMinInt64DoesNotOverflow(t *testing.T) {
	s := store.NewStore()
	r := NewRouter()
	RegisterListCommands(r)
	exec := func(name string, args ...string) *resp.Value {
		var buf bytes.Buffer
		bargs := make([][]byte, len(args))
		for i, a := range args {
			bargs[i] = []byte(a)
		}
		_ = r.Execute(NewContext(name, bargs, s, resp.NewWriter(&buf)))
		v, _ := resp.NewReader(&buf).ReadValue()
		return v
	}
	exec("RPUSH", "l", "x", "x", "x")
	if got := exec("LREM", "l", "-9223372036854775808", "x").Int; got != 3 {
		t.Fatalf("LREM MinInt64 removed %d, want 3", got)
	}
}

func TestFunctionCreateRunsWithTheScriptLibraries(t *testing.T) {
	reg := NewFunctionRegistry(store.NewStore())
	code := "local name = string.lower('F')\nredis[name] = function() return 1 end"
	if err := reg.CreateLibrary("lib", code, true); err != nil {
		t.Fatal(err)
	}
	lib, ok := reg.GetLibrary("lib")
	if !ok || len(lib.Functions) != 1 || lib.Functions["f"] == nil {
		t.Fatalf("library %+v", lib)
	}
	for _, reach := range []string{"io.open('/etc/hostname')", "os.getenv('PATH')", "dofile('/etc/hostname')", "loadfile('/etc/hostname')()", "require('x')", "package.loadlib('x', 'y')", "while true do end"} {
		if err := reg.CreateLibrary("reach", reach+"\nredis.g = function() end", true); err == nil {
			t.Fatalf("%s ran", reach)
		}
	}
}
