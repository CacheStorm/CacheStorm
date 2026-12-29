package command

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// A write that tells how much it added leaves the size a full count gives.
func TestJSONSizeIsKeptThroughWrites(t *testing.T) {
	h := newLuaHarness(t)
	RegisterJSONCommands(h.router)
	rng := rand.New(rand.NewSource(2))
	value := func() string {
		return []string{"1", `"text"`, `[1,2,{"a":3}]`, `{"a":1,"n":2,"l":[1]}`, "true", "1.5", `"` + strings.Repeat("y", rng.Intn(80)) + `"`}[rng.Intn(7)]
	}
	path := func() string {
		return []string{"$.a", "$.n", "$.l", "$..a", "$..l", "$.o[1]", "$.o[*].n", "$.o[2].new" + fmt.Sprint(rng.Intn(5)), "$.t", "$..*", "$"}[rng.Intn(11)]
	}
	kept := 0
	for step := range 6000 {
		if step%40 == 0 {
			h.do("JSON.SET", "d", "$", `{"a":1,"n":2,"t":true,"l":[1,2],"o":[{"n":1,"a":2},{"n":3,"a":4},{"n":5,"a":6}]}`)
		}
		switch rng.Intn(9) {
		case 0, 1, 2:
			h.do("JSON.SET", "d", path(), value())
		case 3:
			h.do("JSON.NUMINCRBY", "d", path(), "2")
		case 4:
			h.do("JSON.TOGGLE", "d", path())
		case 5, 6:
			h.do("JSON.ARRAPPEND", "d", path(), value(), value())
		case 7:
			h.do("JSON.DEL", "d", path())
		case 8:
			h.do("JSON.MERGE", "d", path(), value())
		}
		entry, ok := h.s.Get("d")
		if !ok {
			continue
		}
		doc := entry.Value().(*store.JSONValue)
		if got, want := doc.SizeOf(), doc.Root.HeapSize(); got != want {
			t.Fatalf("step %d: size %d, counted %d", step, got, want)
		}
		kept++
	}
	if kept < 3000 {
		t.Fatalf("only %d documents checked", kept)
	}
}
