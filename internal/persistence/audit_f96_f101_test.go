package persistence

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

func TestRDBReaderRejectsUnboundedTagAndStringLengths(t *testing.T) {
	s := store.NewStore()
	r := NewRDBReader(s)

	tagPayload := append([]byte("REDIS0011"), 0xF8, 0xBF, 0xFF, 0xFF, 0xFF)
	if err := r.readRDB(bytes.NewReader(tagPayload)); err == nil {
		t.Fatal("expected error for unbounded 0xF8 tag count")
	}

	strPayload := append([]byte("REDIS0011"), 0xFA, 0xBF, 0xFF, 0xFF, 0xFF)
	if err := r.readRDB(bytes.NewReader(strPayload)); err == nil {
		t.Fatal("expected error for unbounded 0xFA string length")
	}
}

func TestDumpDecoderKeyMetaLoopDoesNotStackOverflow(t *testing.T) {
	data := make([]byte, 0, 20001)
	for i := 0; i < 10000; i++ {
		data = append(data, rdbOpcodeKeyMeta, 0x00)
	}
	data = append(data, 0x00, 0x01, 'a')
	d := &dumpDecoder{data: data}
	v := d.valueOf(d.byte())
	if d.err != nil {
		t.Fatalf("unexpected decode error: %v", d.err)
	}
	if v == nil || v.String() != "a" {
		t.Fatalf("got %#v, want \"a\"", v)
	}
}

func TestAOFReaderLoadValidFromLongCommentLine(t *testing.T) {
	comment := "#" + strings.Repeat("x", 5000) + "\n"
	cmd := "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n"
	path := filepath.Join(t.TempDir(), "test.aof")
	if err := os.WriteFile(path, []byte(comment+cmd), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &AOFReader{}
	cmds, valid, err := r.LoadValidFrom(path, 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cmds) != 1 || cmds[0].Name != "SET" {
		t.Fatalf("got %+v, want 1 SET command", cmds)
	}
	if valid != int64(len(comment)+len(cmd)) {
		t.Fatalf("valid=%d, want %d", valid, len(comment)+len(cmd))
	}
}
