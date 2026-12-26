package command

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
	lua "github.com/cachestorm/cachestorm/third_party/gopherlua"
)

func TestCMsgpackDepthAndNegativeOffset(t *testing.T) {
	L := lua.NewState()
	defer L.Close()
	openCMsgpack(L)

	if err := L.DoString(`return cmsgpack.unpack_one("x", -1)`); err == nil {
		t.Fatal("expected error for negative offset in unpack_one")
	}
	if err := L.DoString(`return cmsgpack.unpack(string.rep("\x91", 5000) .. "\x00")`); err == nil {
		t.Fatal("expected nesting depth error for deeply nested msgpack array")
	}
}

func TestClientPauseAndWaitAOFRejectOverflow(t *testing.T) {
	s := store.NewStore()
	var buf bytes.Buffer
	ctx := NewContext("CLIENT", [][]byte{[]byte("PAUSE"), []byte("9223372036854775807")}, s, resp.NewWriter(&buf))
	if err := cmdClientPause(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "out of range") {
		t.Fatalf("CLIENT PAUSE overflow got %q", buf.String())
	}

	buf.Reset()
	ctx = NewContext("WAITAOF", [][]byte{[]byte("0"), []byte("0"), []byte("9223372036854775807")}, s, resp.NewWriter(&buf))
	if err := cmdWAITAOF(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "out of range") {
		t.Fatalf("WAITAOF overflow got %q", buf.String())
	}
}

func TestDebugPopulateRejectsExcessiveSize(t *testing.T) {
	s := store.NewStore()
	var buf bytes.Buffer
	ctx := NewContext("DEBUG", [][]byte{[]byte("POPULATE"), []byte("1"), []byte("p"), []byte("9223372036854775807")}, s, resp.NewWriter(&buf))
	if err := cmdDebugPopulate(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "out of range") {
		t.Fatalf("DEBUG POPULATE got %q", buf.String())
	}
}
