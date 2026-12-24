package search

import (
	"math"
	"testing"
)

func TestReadFloat(t *testing.T) {
	const invalid = "invalid float literal"
	for _, c := range []struct {
		text  string
		bits  uint64
		wrong string
	}{
		{"1.5", math.Float64bits(1.5), ""},
		{"+.5e1", math.Float64bits(5), ""},
		{"-0", 1 << 63, ""},
		{"1e999", math.Float64bits(math.Inf(1)), ""},
		{"-Infinity", math.Float64bits(math.Inf(-1)), ""},
		{"nan", positiveNaN, ""},
		{"+NaN", positiveNaN, ""},
		{"-nan", positiveNaN | 1<<63, ""},
		{"", 0, "cannot parse float from empty string"},
		{"0x10", 0, invalid},
		{"1_0", 0, invalid},
		{"-", 0, invalid},
		{"1 ", 0, invalid},
	} {
		f, wrong := readFloat(c.text)
		if wrong != c.wrong || wrong == "" && math.Float64bits(f) != c.bits {
			t.Errorf("readFloat(%q) = %x %q, want %x %q", c.text, math.Float64bits(f), wrong, c.bits, c.wrong)
		}
	}
}

func TestReadPoint(t *testing.T) {
	for _, c := range []struct {
		text     string
		lon, lat float64
		wrong    string
	}{
		{"1.5,-2", 1.5, -2, ""},
		{"1 2", 1, 2, ""},
		{"1, 2", 1, 2, ""},
		{"1", 0, 0, "Invalid geo string: missing separator"},
		{"1,", 0, 0, `Invalid geo string "": cannot parse float from empty string`},
		{"a\"\n,2", 0, 0, `Invalid geo string "a\"": invalid float literal`},
		{"a\"\nb,2", 0, 0, `Invalid geo string "a\"\nb": invalid float literal`},
		{"\x01x,2", 0, 0, `Invalid geo string "\u{1}x": invalid float literal`},
		{"1,inf", 0, 0, "Geo coordinates must be finite"},
		{"\xff,1", 0, 0, "Invalid geo string: not valid UTF-8"},
	} {
		lon, lat, err := readPoint(c.text)
		wrong := ""
		if err != nil {
			wrong = ReplyText(err)
		}
		if c.wrong != "" {
			c.wrong = "SEARCH_PARSE_ARGS " + c.wrong
		}
		if lon != c.lon || lat != c.lat || wrong != c.wrong {
			t.Errorf("readPoint(%q) = %v %v %q, want %v %v %q", c.text, lon, lat, wrong, c.lon, c.lat, c.wrong)
		}
	}
}
