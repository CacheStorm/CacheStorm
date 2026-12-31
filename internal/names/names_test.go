package names

import (
	"fmt"
	"strings"
	"testing"
)

func TestTablesFindEveryName(t *testing.T) {
	values := map[string]int{"": 1}
	for i := range 2000 {
		values[fmt.Sprintf("NAME.%d", i)] = i
		values[strings.Repeat("x", i%40)+"-same-ending"] = -i
		values[fmt.Sprint(i)] = i * 3
	}
	table, spelled := New(values), NewSpelled(values)
	for name, want := range values {
		if got, ok := table.Get(name); name != "" && (!ok || got != want) {
			t.Fatalf("%q: %d %v, want %d", name, got, ok, want)
		}
		if got := spelled.Get([]byte(name)); got == nil || *got != want {
			t.Fatalf("spelled %q: %v, want %d", name, got, want)
		}
		if name == "" {
			continue
		}
		if _, ok := table.Get(strings.Clone(name)); ok {
			t.Fatalf("a copy of %q was found by its address", name)
		}
		if _, ok := table.Get(name[:len(name)-1]); ok {
			t.Fatalf("the beginning of %q was found as the name", name)
		}
		for _, other := range []string{name + "?", "?" + name} {
			if spelled.Get([]byte(other)) != nil {
				t.Fatalf("%q was found", other)
			}
		}
	}
	if _, ok := (*Table[int])(nil).Get("a"); ok {
		t.Fatal("found in no table")
	}
	if _, ok := New(map[string]int{}).Get("a"); ok || NewSpelled(map[string]int{}).Get([]byte("a")) != nil {
		t.Fatal("found in an empty table")
	}
}
