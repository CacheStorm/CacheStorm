package store

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"unsafe"
)

func randomJSON(rng *rand.Rand, depth int) string {
	switch k := rng.Intn(9); {
	case k == 0:
		return []string{"null", "true", "false"}[rng.Intn(3)]
	case k == 1:
		return fmt.Sprint(rng.Int63() >> rng.Intn(63))
	case k == 2:
		return fmt.Sprint(-rng.Float64() * 1000)
	case k < 5 || depth == 0:
		text, _ := json.Marshal(strings.Repeat("aé\"\\\n\u0001 z", rng.Intn(4)) + strings.Repeat("x", rng.Intn(50)))
		return string(text)
	case k < 7:
		parts := make([]string, rng.Intn(6))
		for i := range parts {
			parts[i] = randomJSON(rng, depth-1)
		}
		return "[" + strings.Join(parts, " , ") + "]"
	}
	parts := make([]string, []int{0, 1, 3, 5, 5, 40}[rng.Intn(6)])
	for i := range parts {
		key := i
		if rng.Intn(9) == 0 {
			key = rng.Intn(40)
		}
		parts[i] = fmt.Sprintf(`"key%d": %s`, key, randomJSON(rng, depth-1))
	}
	return "{ " + strings.Join(parts, ",") + "}"
}

func asAny(t *testing.T, text string) (v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("%v in %.200s", err, text)
	}
	return v
}

func TestParseJSONReadsWhatEncodingJSONDoes(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for range 3000 {
		text := randomJSON(rng, 5)
		n, err := ParseJSON(text)
		if err != nil {
			t.Fatalf("%v in %.200s", err, text)
		}
		want := asAny(t, text)
		for what, got := range map[string]*JNode{"text": n, "clone": n.Clone()} {
			if out := string(AppendJSON(nil, got)); !reflect.DeepEqual(asAny(t, out), want) {
				t.Fatalf("%s of %.300s\nis %.300s", what, text, out)
			}
		}
		if !n.Equal(n.Clone()) {
			t.Fatalf("not equal to its clone: %.300s", text)
		}
	}
}

// Objects read one after the other share their list of keys, and a clone has
// its original's: a change of one must not show in another.
func TestJSONObjectsWithSharedKeysStayApart(t *testing.T) {
	const doc = `[{"a":1,"b":2,"c":3},{"a":4,"b":5,"c":6},{"a":7,"b":8},{"a":9,"b":1,"c":2}]`
	n, _ := ParseJSON(doc)
	objs := n.Arr()
	if unsafe.StringData(objs[0].Keys()[0]) != unsafe.StringData(objs[1].Keys()[0]) || &objs[0].Keys()[0] != &objs[1].Keys()[0] {
		t.Fatal("objects with the same keys have lists of their own")
	}
	copied := objs[0].Clone()
	objs[0].Remove("a")
	objs[1].Put("d", NewJInt(0))
	objs[2].Put("x", NewJInt(0))
	objs[3].ClearMembers()
	objs[3].Put("n", NewJInt(0))
	copied.Put("e", NewJInt(0))
	for i, want := range []string{`{"c":3,"b":2}`, `{"a":4,"b":5,"c":6,"d":0}`, `{"a":7,"b":8,"x":0}`, `{"n":0}`} {
		if got := string(AppendJSON(nil, objs[i])); got != want {
			t.Errorf("object %d is %s, want %s", i, got, want)
		}
	}
	if got := string(AppendJSON(nil, copied)); got != `{"a":1,"b":2,"c":3,"e":0}` {
		t.Errorf("the clone is %s", got)
	}
}

func TestJNodeIsSmall(t *testing.T) {
	if got := unsafe.Sizeof(JNode{}); got > 24 {
		t.Fatalf("a JNode takes %d bytes", got)
	}
}
