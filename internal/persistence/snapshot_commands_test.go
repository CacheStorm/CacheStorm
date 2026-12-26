package persistence

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// A command the rewriter writes but a replica does not accept keeps the
// replica from ever synchronizing.
func TestSnapshotCommandsNameAllTheRewriterWrites(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := regexp.MustCompile(`\.write(?:Command|KeyValue|Batched)\(w, "([A-Z.]+)"`)
	found := 0
	for _, file := range files {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range calls.FindAllSubmatch(src, -1) {
			found++
			if name := string(m[1]); !slices.Contains(SnapshotCommands(), name) {
				t.Errorf("%s writes %s, which SnapshotCommands does not name", file, name)
			}
		}
	}
	if found < 20 {
		t.Fatalf("only %d calls found", found)
	}
}
