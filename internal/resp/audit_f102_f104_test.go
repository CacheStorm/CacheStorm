package resp

import (
	"bytes"
	"strings"
	"testing"
)

func TestReadMapAndBulkDoNotOverallocate(t *testing.T) {
	r := NewReader(strings.NewReader("%1048576\r\n"))
	if _, err := r.ReadValue(); err == nil {
		t.Fatal("expected EOF for truncated large map")
	}

	r = NewReader(strings.NewReader("$536870912\r\n"))
	if _, err := r.ReadValue(); err == nil {
		t.Fatal("expected EOF for truncated large bulk string")
	}
}

func TestReadLineEnforcesMaxInlineSize(t *testing.T) {
	payload := "+" + strings.Repeat("a", MaxInlineSize+10) + "\r\n"
	r := NewReader(bytes.NewBufferString(payload))
	if _, err := r.ReadValue(); err != ErrLineTooLong {
		t.Fatalf("got %v, want ErrLineTooLong", err)
	}
}
