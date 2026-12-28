package resp

import (
	"bufio"
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// ReadBufferedCommand must read exactly what ReadClientCommand reads, and
// take nothing from the buffer when it does not read a command.
func checkBufferedCommand(t *testing.T, in []byte) (whole bool) {
	t.Helper()
	fast := bufio.NewReaderSize(bytes.NewReader(in), 64<<10)
	fast.Peek(1)
	before := fast.Buffered()
	name, args, whole := NewReader(fast).ReadBufferedCommand()
	if !whole {
		if fast.Buffered() != before {
			t.Fatalf("%q: not read, but %d bytes taken", in, before-fast.Buffered())
		}
		return false
	}
	slow := bufio.NewReaderSize(bytes.NewReader(in), 64<<10)
	wantName, wantArgs, err := NewReader(slow).ReadClientCommand()
	if err != nil {
		t.Fatalf("%q: read as %q %q, ReadClientCommand says %v", in, name, args, err)
	}
	if name != wantName || len(args) != len(wantArgs) || args == nil {
		t.Fatalf("%q: read as %q %q, want %q %q", in, name, args, wantName, wantArgs)
	}
	for i := range args {
		if !bytes.Equal(args[i], wantArgs[i]) || args[i] == nil {
			t.Fatalf("%q: argument %d is %q, want %q", in, i, args[i], wantArgs[i])
		}
	}
	if fast.Buffered() != slow.Buffered() {
		t.Fatalf("%q: %d bytes left, want %d", in, fast.Buffered(), slow.Buffered())
	}
	return true
}

func encodeCommand(args ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	return b.String()
}

func TestReadBufferedCommandAgreesWithReadClientCommand(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	whole, refused := 0, 0
	for range 40000 {
		args := make([]string, 1+rng.Intn(6))
		if rng.Intn(20) == 0 {
			args = make([]string, 30+rng.Intn(5))
		}
		for i := range args {
			b := make([]byte, rng.Intn([]int{1, 8, 50, 120}[rng.Intn(4)]))
			for j := range b {
				b[j] = "\r\n$*0ab"[rng.Intn(7)]
			}
			args[i] = string(b)
		}
		in := []byte(encodeCommand(args...))
		switch rng.Intn(4) {
		case 0:
			in = in[:rng.Intn(len(in)+1)]
		case 1:
			in[rng.Intn(len(in))] = "\r\n$*0-+ 9a"[rng.Intn(10)]
		case 2:
			in = append(in, encodeCommand("PING")...)
		}
		if checkBufferedCommand(t, in) {
			whole++
		} else {
			refused++
		}
	}
	if whole < 10000 || refused < 5000 {
		t.Fatalf("%d commands read, %d not: the test does not cover both", whole, refused)
	}
	for _, in := range []string{"", "*", "*0\r\n", "*-1\r\n", "PING\r\n", "*1\r\n$4\r\nPING\r", "*01\r\n$04\r\nPING\r\n", "*1\r\n$99999999999999999999\r\n", "*2\r\n$3\r\nGET\r\n$-1\r\n"} {
		checkBufferedCommand(t, []byte(in))
	}
}

func FuzzReadBufferedCommand(f *testing.F) {
	f.Add([]byte(encodeCommand("SET", "k", "v")))
	f.Add([]byte("*1\r\n$4\r\nPING\r"))
	f.Fuzz(func(t *testing.T, in []byte) { checkBufferedCommand(t, in) })
}

// The arguments of a command do not run into each other: appending to one
// leaves the next as it was.
func TestReadBufferedCommandArgumentsAreApart(t *testing.T) {
	for n := 1; n <= 5; n++ {
		words := []string{"SET", "key", "value", "x", "y", "z"}[:n+1]
		rd := bufio.NewReader(strings.NewReader(encodeCommand(words...)))
		rd.Peek(1)
		_, args, whole := NewReader(rd).ReadBufferedCommand()
		if !whole {
			t.Fatalf("%q not read", words)
		}
		for i := range args {
			_ = append(args[i], "overwritten"...)
		}
		for i, a := range args {
			if string(a) != words[i+1] {
				t.Fatalf("argument %d of %q is %q", i, words, a)
			}
		}
	}
}

// A command over the limits is left to ReadClientCommand, which refuses it.
func TestReadBufferedCommandLeavesWhatIsRefused(t *testing.T) {
	defer SetProtoMaxBulkLen(protoMaxBulkLen.Load())
	defer SetQueryBufferLimit(queryBufferLimit.Load())
	read := func(unauthenticated bool) bool {
		rd := bufio.NewReader(strings.NewReader(encodeCommand("SET", "k", strings.Repeat("v", 100))))
		rd.Peek(1)
		r := NewReader(rd)
		r.SetUnauthenticated(unauthenticated)
		_, _, whole := r.ReadBufferedCommand()
		return whole
	}
	if !read(false) || read(true) {
		t.Fatal("only an authenticated client's command is read from the buffer")
	}
	SetProtoMaxBulkLen(99)
	if read(false) {
		t.Fatal("an argument over proto-max-bulk-len was read")
	}
	SetProtoMaxBulkLen(100)
	SetQueryBufferLimit(50)
	if read(false) {
		t.Fatal("a command over client-query-buffer-limit was read")
	}
}
