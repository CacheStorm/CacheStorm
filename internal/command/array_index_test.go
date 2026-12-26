package command

import "testing"

func TestParseArrayIndex(t *testing.T) {
	const refused = 1<<64 - 1
	for in, want := range map[string]uint64{
		"0": 0, "007": 7, "+5": 5, " \t5": 5, "18446744073709551614": 1<<64 - 2,
		"-0": 0, "-09": 1<<64 - 9, " -9": 1<<64 - 9, "-9223372036854775809": 1<<63 - 1,
		"-9": refused, "-01": refused, "": refused, "5 ": refused, "+-5": refused,
		"1_0": refused, "18446744073709551615": refused, "18446744073709551616": refused,
	} {
		got, ok := parseArrayIndex(in, false)
		if ok != (want != refused) || ok && got != want {
			t.Errorf("%q: %d, %v; want %d", in, got, ok, want)
		}
	}
	if got, ok := parseArrayIndex("18446744073709551615", true); !ok || got != 1<<64-1 {
		t.Errorf("the highest index for ARSEEK: %d, %v", got, ok)
	}
}
