package search

import (
	"math"
	"testing"
)

func TestParseNumber(t *testing.T) {
	for _, c := range []struct {
		text string
		want float64
		ok   bool
	}{
		{"5", 5, true}, {"+5", 5, true}, {"05", 5, true}, {"-.5e1", -5, true}, {"0x5", 5, true}, {"0X1p3", 8, true},
		{"inf", math.Inf(1), true}, {"-Infinity", math.Inf(-1), true}, {"0e9", 0, true}, {"0x0p-9", 0, true}, {"1e-310", 1e-310, true},
		{"", 0, false}, {" 5", 0, false}, {"5 ", 0, false}, {"5x", 0, false}, {"5\x00", 0, false}, {"--5", 0, false}, {"1_0", 0, false},
		{"nan", 0, false}, {"-NaN", 0, false}, {"0x", 0, false}, {"1e400", 0, false}, {"1e-400", 0, false}, {"0x1p-1080", 0, false},
	} {
		if f, ok := ParseNumber(c.text); ok != c.ok || ok && f != c.want {
			t.Errorf("ParseNumber(%q) = %v %v, want %v %v", c.text, f, ok, c.want, c.ok)
		}
	}
}

func TestArgumentNumbers(t *testing.T) {
	for _, c := range []struct {
		text      string
		low, high int64
		want      int64
		wrong     ArgError
	}{
		{"5", 0, 9, 5, ""}, {"5.0", 0, 9, 5, ""}, {"0x5", 0, 9, 5, ""}, {"1e1", 0, 9, 0, ArgBounds},
		{"5.5", 0, 9, 0, ArgType}, {"x", 0, 9, 0, ArgType}, {"inf", 0, 9, 0, ArgType},
		// Only a plain decimal is known to be out of bounds below.
		{"-5", 0, 9, 0, ArgBounds}, {"-5.0", 0, 9, 0, ArgType}, {"0", 1, 9, 0, ArgBounds}, {"-0", 1, 9, 0, ArgType}, {"-5.0", -9, 9, -5, ""},
		{"9223372036854775807", 0, math.MaxInt64, math.MaxInt64, ""}, {"9223372036854775808", 0, math.MaxInt64, 0, ArgType},
		{"-9223372036854775808", math.MinInt64, 0, math.MinInt64, ""},
	} {
		a := NewArguments([]string{c.text})
		n, wrong := a.Integer(c.low, c.high)
		if n != c.want || wrong != c.wrong || (a.At() == 1) != (wrong == "") {
			t.Errorf("Integer(%q) = %v %q at %d, want %v %q", c.text, n, wrong, a.At(), c.want, c.wrong)
		}
	}
	for text, want := range map[string]int64{"5.9": 5, "-5.9": -5, "7": 7} {
		if n, wrong := NewArguments([]string{text}).Truncated(math.MinInt32, math.MaxInt32); n != want || wrong != "" {
			t.Errorf("Truncated(%q) = %v %q, want %v", text, n, wrong, want)
		}
	}
	for _, text := range []string{"inf", "1e30", "-1e30"} {
		if _, wrong := NewArguments([]string{text}).Truncated(math.MinInt32, math.MaxInt32); wrong != ArgBounds {
			t.Errorf("Truncated(%q) = %q, want %q", text, wrong, ArgBounds)
		}
	}
}

func TestArgumentsList(t *testing.T) {
	a := NewArguments([]string{"fields\x00x", "2", "a", "b", "3", "c"})
	if a.Accept("FIELD") || !a.Accept("FIELDS") {
		t.Fatal("Accept")
	}
	if list, wrong := a.List(); wrong != "" || len(list) != 2 || list[1] != "b" {
		t.Errorf("List = %q %q", list, wrong)
	}
	if _, wrong := a.List(); wrong != ArgMissing {
		t.Errorf("a List that is too short = %q", wrong)
	}
	a.Text()
	if _, wrong := a.Text(); wrong != ArgMissing || a.Peek() != "" || a.Accept("") {
		t.Error("reading past the end")
	}
}
