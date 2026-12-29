package command

import (
	"bytes"
	"fmt"
	"strconv"
	"sync"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// Clients that move members back and forth between two sorted sets, by rank,
// score and name, lose none and duplicate none.

func TestZMoveIsAtomic(t *testing.T) {
	s := store.NewStore()
	r := NewRouter()
	RegisterSortedSetCommands(r)
	do := func(cmd string, args ...string) string {
		var out bytes.Buffer
		w := resp.NewWriter(&out)
		if err := r.Execute(NewContext(cmd, cmdArgs(args...), s, w)); err != nil {
			t.Error(err)
		}
		w.Flush()
		return out.String()
	}
	const members = 40
	for i := range members {
		do("ZADD", "a", strconv.Itoa(i), fmt.Sprint("m", i))
	}
	moves := [][]string{
		{"ZMOVE", "a", "b", "MIN", "COUNT", "7"},
		{"ZMOVE", "b", "a", "MAX", "COUNT", "5"},
		{"ZMOVE", "b", "a", "BYSCORE", "3", "(30"},
		{"ZMOVEMEMBER", "a", "b", "MEMBERS", "3", "m1", "m20", "m39"},
		{"ZMOVEMEMBER", "b", "a", "NX", "MEMBERS", "2", "m1", "m2"},
	}
	var wg sync.WaitGroup
	for _, m := range moves {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 300 {
				do(m[0], m[1:]...)
			}
		}()
	}
	wg.Wait()
	seen := map[string]float64{}
	total := 0
	for _, key := range []string{"a", "b"} {
		if e, ok := s.Get(key); ok {
			for _, m := range e.Value().(*store.SortedSetValue).GetAllEntries() {
				seen[m.Member] = m.Score
				total++
			}
		}
	}
	for i := range members {
		if score, ok := seen[fmt.Sprint("m", i)]; !ok || score != float64(i) {
			t.Errorf("m%d: score %v, there %v", i, score, ok)
		}
	}
	if total != members {
		t.Errorf("%d members in both sets together, want %d", total, members)
	}
}
