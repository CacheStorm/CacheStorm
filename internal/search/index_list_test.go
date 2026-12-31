package search

import "testing"

// All follows every change of the set of indexes, and a list it gave stays as
// it was.
func TestAllFollowsChanges(t *testing.T) {
	m := NewIndexManager()
	names := func() (out string) {
		for _, idx := range m.All() {
			out += idx.Name
		}
		return out
	}
	if m.Any() || names() != "" {
		t.Fatal("a new manager has indexes")
	}
	for _, n := range []string{"b", "a", "c"} {
		if err := m.Create(&Index{Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	before := m.All()
	swapped := &Index{Name: "b"}
	m.Replace(swapped)
	if names() != "abc" || m.All()[1] != swapped || before[1] == swapped {
		t.Fatalf("after Replace %q", names())
	}
	if _, ok := m.Drop("a"); !ok || names() != "bc" || len(before) != 3 || before[0].Name != "a" {
		t.Fatalf("after Drop %q, the list before has %d", names(), len(before))
	}
	if m.Reset(); m.Any() || names() != "" {
		t.Fatalf("after Reset %q", names())
	}
}
