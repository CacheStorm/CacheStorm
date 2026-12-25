package fpconv

import (
	"math"
	"math/rand/v2"
	"strconv"
	"testing"
)

func TestDtoaMatchesRedisGrisu(t *testing.T) {
	// Replies of Redis 7.4's ZSCORE and 8.12's ZSCORE for these scores.
	for in, want := range map[string]string{
		"0.04780121730387921":      "0.047801217303879207",
		"0.1455056976925133":       "0.14550569769251331",
		"5e-324":                   "5e-324",
		"1.7976931348623157e308":   "1.7976931348623157e+308",
		"-1e-7":                    "-1e-7",
		"123456789012345678901234": "123456789012345690000000",
		"1e21":                     "1e+21",
		"-2.5e-10":                 "-2.5e-10",
		"0.1":                      "0.1",
		"-0.000001":                "-0.000001",
		"2.2250738585072014e-308":  "2.2250738585072014e-308",
		"-1.2345678901234567e-123": "-1.2345678901234567e-123",
		"1675.22645":               "1675.2264500000001",
		"2567.79665":               "2567.7966500000002",
		"6.0285e-49":               "6.0285000000000004e-49",
		"7.2125e+191":              "7.212500000000001e+191",
	} {
		f, _ := strconv.ParseFloat(in, 64)
		if got := Dtoa(f); got != want {
			t.Errorf("Dtoa(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestD2stringWritesWholeNumbersInFull(t *testing.T) {
	for in, want := range map[float64]string{
		1e17:                 "100000000000000000",
		1 << 62:              "4611686018427387904",
		-(1 << 62):           "-4611686018427387904",
		1 << 63:              "9223372036854776000",
		0.5:                  "0.5",
		math.Copysign(0, -1): "-0",
		math.Inf(-1):         "-inf",
	} {
		if got := D2string(in); got != want {
			t.Errorf("D2string(%v) = %s, want %s", in, got, want)
		}
	}
	if got := D2string(math.Copysign(math.NaN(), -1)); got != "nan" {
		t.Errorf("NaN is %s", got)
	}
}

func TestDtoaReadsBackAsTheSameDouble(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	check := func(f float64) {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return
		}
		if got, err := strconv.ParseFloat(Dtoa(f), 64); err != nil || got != f {
			t.Errorf("Dtoa(%v) = %s", f, Dtoa(f))
		}
	}
	for range 200000 {
		check(math.Float64frombits(r.Uint64()))
	}
	for e := range uint64(2047) {
		for _, m := range []uint64{0, 1, 1<<52 - 1} {
			check(math.Float64frombits(e<<52 | m))
		}
	}
}
