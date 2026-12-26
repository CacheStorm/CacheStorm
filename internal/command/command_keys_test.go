package command

import (
	"strings"
	"testing"
)

func TestCommandLineKeys(t *testing.T) {
	for line, want := range map[string]string{
		"set k v":                                "k:OW,update",
		"set k v EX 5 GET":                       "k:RW,access,update",
		"set k v IFEQ v":                         "k:RW,update",
		"delex k":                                "k:RM,delete",
		"delex k IFNE v":                         "k:RW,delete",
		"bitfield k GET u8 0 OVERFLOW FAIL":      "k:RO,access",
		"bitfield k GET u8 0 INCRBY u8 0 1":      "k:RW,access,update",
		"sort k BY store GET store ALPHA":        "k:RO,access",
		"sort k STORE a LIMIT 0 1 STORE b":       "k:RO,access b:OW,update",
		"georadiusbymember k store 1 km":         "k:RO,access",
		"georadius k 1 2 3 km STOREDIST d":       "k:RO,access d:OW,update",
		"migrate h 1 k 0 9 COPY":                 "k:RW,access,delete",
		"migrate h 1  0 9 AUTH keys KEYS a b":    "a:RW,access,delete b:RW,access,delete",
		"migrate h 1 k 0 9 KEYS a":               "",
		"xread COUNT 1 STREAMS a b 0 0":          "a:RO,access b:RO,access",
		"xread STREAMS a b 0":                    "",
		"xread a STREAMS b 0":                    "",
		"xreadgroup GROUP streams c STREAMS a 0": "a:RO,access",
		"sintercard 2 a b LIMIT 1":               "a:RO,access b:RO,access",
		"sintercard 3 a b":                       "",
		"sintercard x a b":                       "",
	} {
		argv := strings.Split(line, " ")
		meta := redisCommandMeta(argv[0])
		keys, ok := keysFromSpecs(meta, argv)
		if !ok {
			keys = keysFromArguments(argv)
		}
		got := make([]string, len(keys))
		for i, k := range keys {
			got[i] = k.name + ":" + strings.Join(k.flags, ",")
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q has the keys %q, want %q", line, got, want)
		}
	}
}
