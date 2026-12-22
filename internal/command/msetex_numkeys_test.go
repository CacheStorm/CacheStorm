package command

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Redis parses MSETEX's numkeys with string2ll syntax: no leading '+', no
// leading zero, and no "-0". Go's strconv.ParseInt accepts all three, so a
// malformed numkeys silently became a successful write through cmdMSETEX.
func TestMSETEXRejectsNonRedisNumkeys(t *testing.T) {
	s := store.NewStore()
	router := NewRouter()
	RegisterStringCommands(router)

	for _, numkeys := range []string{"+1", "01", "001", "-0"} {
		key := "invalid-" + numkeys
		got := runCmd(t, s, router, "MSETEX", numkeys, key, "v")
		if !strings.Contains(got, "ERR invalid numkeys value") {
			t.Errorf("MSETEX numkeys %q replied %q, want invalid numkeys value", numkeys, got)
		}
		if s.Exists(key) {
			t.Errorf("MSETEX numkeys %q stored key %q despite being rejected", numkeys, key)
		}
	}

	// Control: the ordinary decimal spelling still writes the pair.
	got := runCmd(t, s, router, "MSETEX", "1", "valid-key", "v")
	if got != ":1\r\n" {
		t.Fatalf("CONTROL broken: MSETEX 1 valid-key v replied %q, want :1", got)
	}
	if !s.Exists("valid-key") {
		t.Fatal("CONTROL broken: valid MSETEX did not store the key")
	}
}
