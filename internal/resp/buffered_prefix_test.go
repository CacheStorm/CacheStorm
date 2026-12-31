package resp

import (
	"bufio"
	"strings"
	"testing"
)

func TestBufferedPrefixIsTheStartOfABufferedCommand(t *testing.T) {
	prefix := func(s string) bool {
		br := bufio.NewReaderSize(strings.NewReader(s), 64)
		_, _ = br.Peek(len(s))
		return NewReader(br).BufferedPrefix()
	}
	for _, cmd := range []string{
		"*1\r\n$4\r\nPING\r\n", "*2\r\n$3\r\nGET\r\n$1\r\nk\r\n",
		"*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$12\r\n0123456789\r\n\r\n", "*2\r\n$3\r\nGET\r\n$0\r\n\r\n",
	} {
		for i := 1; i < len(cmd); i++ {
			if !prefix(cmd[:i]) {
				t.Errorf("%q is the start of a command", cmd[:i])
			}
		}
		if prefix(cmd) {
			t.Errorf("%q is a whole command", cmd)
		}
	}
	for _, s := range []string{
		"", "PING", "\r\n", "*x", "*\r", "*-1\r\n", "*0\r\n", "*33\r\n", "*1234567890", "*1\n", "*1\rx",
		"*1\r\n+", "*1\r\n$x", "*1\r\n$-1", "*1\r\n$1\r\nab", "*1\r\n$1\r\na\rb", "*1\r\n$100\r\nx",
	} {
		if prefix(s) {
			t.Errorf("%q is no start of a command the buffer can hold", s)
		}
	}
}
