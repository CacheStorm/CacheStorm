package resp

import "testing"

func TestLookaheadRejectsHugeBulkLengths(t *testing.T) {
	for _, size := range []string{"2147483648", "4294967295", "4294967296", "999999999999999999"} {
		if HasCompleteCommand([]byte("*2\r\n$" + size + "\r\n")) {
			t.Errorf("incomplete command with bulk length %s marked complete", size)
		}
	}
	if !HasCompleteCommand([]byte("*1\r\n$4\r\nPING\r\n")) {
		t.Fatal("complete command rejected")
	}
}

func TestInlineWhitespaceLookahead(t *testing.T) {
	for _, line := range []string{" \t\v\f", "\u00a0", "\u2003", " \u00a0\t", "PING"} {
		args, err := SplitArgs(line)
		if err != nil {
			t.Fatal(err)
		}
		buf := []byte(line + "\r\n")
		empty := len(args) == 0
		if OnlyEmptyCommands(buf) != empty || HasCompleteNonEmptyCommand(buf) == empty {
			t.Errorf("lookahead for %q disagrees with parsed arguments %q", line, args)
		}
	}
}

// Only complete empty commands count as nothing to come; a partial command,
// or any real one, is still to come.
func TestOnlyEmptyCommands(t *testing.T) {
	for _, c := range []struct {
		buf  string
		want bool
	}{
		{"", true},
		{"\r\n", true},
		{"*0\r\n", true},
		{"*-12\r\n", true},
		{"*-\r\n", false},
		{"*-oops\r\n", false},
		{"*-1\r\n\r\n  \r\n*0\r\n", true},
		{"*0\r\n*1\r\n$4\r\nPING\r\n", false},
		{"*1\r\n$4\r\nPI", false},
		{"*", false},
		{"PING\r\n", false},
		{"PIN", false},
		{"\r\n*2", false},
	} {
		if got := OnlyEmptyCommands([]byte(c.buf)); got != c.want {
			t.Errorf("OnlyEmptyCommands(%q) = %v", c.buf, got)
		}
	}
}
