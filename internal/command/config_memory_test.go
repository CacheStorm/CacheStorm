package command

import (
	"math"
	"testing"
)

func TestParseMemory(t *testing.T) {
	for s, want := range map[string]uint64{
		"0": 0, "007": 7, "5b": 5, "2k": 2000, "2Kb": 2048, "3m": 3e6, "3MB": 3 << 20, "1g": 1e9, "1gb": 1 << 30,
		"18446744073709551615": math.MaxUint64, "18446744073709551616": math.MaxUint64, "9223372036854775808gb": math.MaxUint64,
	} {
		if n, ok := parseMemory(s); !ok || n != want {
			t.Errorf("parseMemory(%q) = %d, %v, want %d", s, n, ok, want)
		}
	}
	for _, s := range []string{"", "k", "-1", "+1", " 1", "1 ", "1.5", "1_0", "0x10", "1t", "1bb", "1kk", "1bk", "1 kb"} {
		if n, ok := parseMemory(s); ok {
			t.Errorf("parseMemory(%q) = %d", s, n)
		}
	}
}

func TestSlotStatsSettingNames(t *testing.T) {
	for in, want := range map[string]string{
		"no": "no", "YES": "yes", "mem cpu": "cpu mem", "net no net": "net", "cpu net mem": "yes", "no no": "no", "cpu yes": "yes",
	} {
		if got, err := checkSlotStatsEnabled("cluster-slot-stats-enabled", in); err != nil || got != want {
			t.Errorf("%q is shown as %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "cpu  net", "cpu ", "all"} {
		if got, err := checkSlotStatsEnabled("cluster-slot-stats-enabled", in); err == nil {
			t.Errorf("%q is taken as %q", in, got)
		}
	}
}
