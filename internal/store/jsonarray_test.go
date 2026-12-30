package store

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unsafe"
	"weak"
)

func randomNumbers(rng *rand.Rand, kind, size int) []*JNode {
	nodes := make([]*JNode, size)
	for i := range nodes {
		switch kind {
		case 0:
			nodes[i] = NewJInt(rng.Int63n(1<<rng.Intn(62)) - rng.Int63n(1<<rng.Intn(62)))
		case 1:
			nodes[i] = NewJFloat([]float64{rng.NormFloat64(), 0, math.Copysign(0, -1), 1e300}[rng.Intn(4)])
		case 2:
			nodes[i] = NewJInt(rng.Int63n(200) - 100)
		default:
			nodes[i] = []*JNode{NewJUint(math.MaxUint64), NewJString("x"), NewJInt(5), NewJFloat(5), NewJBool(true)}[rng.Intn(5)]
		}
	}
	return nodes
}

func sameNodes(a, b []*JNode) bool {
	return slices.EqualFunc(a, b, func(x, y *JNode) bool {
		return string(AppendJSON(nil, x)) == string(AppendJSON(nil, y)) && x.Kind == y.Kind
	})
}

// An array of numbers in its own form does what a list of nodes does, and
// tells what each change adds to its size.
func TestJSONArrayFormsActAsAList(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	numbers := 0
	for range 3000 {
		kind := rng.Intn(4)
		list := randomNumbers(rng, kind, rng.Intn(20))
		arr := NewJArray(slices.Clone(list))
		arr.Pack()
		for range 25 {
			if rng.Intn(12) == 0 {
				kind = rng.Intn(4)
			}
			before, delta, told := arr.HeapSize(), int64(0), false
			switch op := rng.Intn(7); {
			case op == 0:
				v := randomNumbers(rng, kind, 1)[0]
				list = append(list, v)
				delta, told = arr.Append(v.Clone()), true
			case op == 1 && len(list) > 0:
				i, v := rng.Intn(len(list)), randomNumbers(rng, kind, 1)[0]
				list = slices.Clone(list)
				list[i] = v
				delta, told = arr.SetAt(i, v.Clone()), true
			case op == 2:
				i, vs := rng.Intn(len(list)+1), randomNumbers(rng, kind, rng.Intn(4))
				list = slices.Insert(slices.Clone(list), i, vs...)
				arr.Insert(i, vs)
			case op == 3 && len(list) > 0:
				places := rng.Perm(len(list))[:rng.Intn(min(len(list), 4))]
				slices.Sort(places)
				list = slices.Clone(list)
				for _, at := range slices.Backward(places) {
					list = slices.Delete(list, at, at+1)
				}
				arr.RemoveAt(places...)
			case op == 4 && len(list) > 12:
				from := rng.Intn(5)
				to := from + 1 + rng.Intn(len(list)-from)
				list = list[from:min(to, len(list))]
				arr.Trim(from, min(to, from+len(list)))
			case op == 5:
				arr.Pack()
			case op == 6:
				copied := arr.Clone()
				if len(list) > 0 {
					arr.SetAt(0, NewJInt(77))
				}
				arr = copied
			}
			if told && arr.HeapSize()-before != delta {
				t.Fatalf("grew by %d, told %d", arr.HeapSize()-before, delta)
			}
			if arr.Len() != len(list) || !sameNodes(arr.Arr(), list) {
				t.Fatalf("is  %s\nnot %s", AppendJSON(nil, arr), AppendJSON(nil, NewJArray(list)))
			}
			if arr.form != jsonNodes {
				numbers++
			}
			if len(list) > 0 {
				at := rng.Intn(len(list))
				if got := arr.Find(list[at], 0, len(list)); got < 0 || got > at || !arr.At(got).Equal(list[at]) {
					t.Fatalf("found element %d of %s at %d", at, AppendJSON(nil, arr), got)
				}
			}
			if other := NewJArray(list); !arr.Equal(other) || !other.Equal(arr) || JSONIntArray(arr) != JSONIntArray(other) || arr.MemorySize() != other.MemorySize() {
				t.Fatalf("%s differs from the same list", AppendJSON(nil, arr))
			}
		}
	}
	if numbers < 10000 {
		t.Fatalf("only %d arrays had a form for numbers", numbers)
	}
}

func TestParseJSONArraysOfNumbers(t *testing.T) {
	long := func(first, rest string, n int) string { return "[" + first + strings.Repeat(","+rest, n) + "]" }
	for _, c := range []struct {
		doc  string
		form jsonForm
	}{
		{"[1,-128,127]", jsonInt8}, {"[1,128]", jsonInt16}, {"[-32769,1]", jsonInt32}, {"[1,2147483648]", jsonInt64},
		{"[1.5,2.0]", jsonFloat64}, {"[1,2.0]", jsonNodes}, {"[2.0,1]", jsonNodes}, {"[1,-0]", jsonNodes},
		{"[1,18446744073709551615]", jsonNodes}, {"[1,\"a\"]", jsonNodes}, {"[1,[2]]", jsonNodes}, {"[]", jsonNodes},
		{long("1", "2", 64), jsonInt8}, {long("1", "2", 5000), jsonInt8}, {long("1.5", "2.25", 63), jsonFloat64},
		{long("1", "70000", 200), jsonInt32}, {long("1", "2", 100) + "", jsonInt8},
		{"[" + strings.Repeat("1,", 100) + "70000,5000000000]", jsonInt64},
		{"[" + strings.Repeat("1,", 100) + "null]", jsonNodes},
		{"[" + strings.Repeat("1,", 100) + "1.5,2,[3,4]]", jsonNodes},
		{"[" + strings.Repeat("1,", 100) + "\"" + strings.Repeat(",", 1000) + "\"]", jsonNodes},
	} {
		n, err := ParseJSON(c.doc)
		if err != nil {
			t.Fatal(err)
		}
		if n.form != c.form {
			t.Errorf("%.40s has form %d, want %d", c.doc, n.form, c.form)
		}
		if n.form != jsonNodes && n.room() != n.Len() {
			t.Errorf("%.40s has room for %d of %d", c.doc, n.room(), n.Len())
		}
		if got := string(AppendJSON(nil, n)); got != strings.ReplaceAll(c.doc, "-0]", "-0.0]") {
			t.Errorf("%.80s came back as %.80s", c.doc, got)
		}
	}
}

// Values are what they were read as whatever becomes of the text, of which
// they keep nothing, and what is long is not kept by its neighbours.
func TestParseJSONKeepsNothingOfTheText(t *testing.T) {
	text := strings.Clone(`{"empty":"","a":"short","big":"` + strings.Repeat("z", 1<<20) + `","esc":"a\nb","n":1}`)
	n, err := ParseJSON(text)
	if err != nil {
		t.Fatal(err)
	}
	whole, long := weak.Make(unsafe.StringData(text)), weak.Make(unsafe.StringData(n.Get("big").Str()))
	n.Remove("big")
	runtime.GC()
	if whole.Value() != nil {
		t.Error("the text is still in use")
	}
	if long.Value() != nil {
		t.Error("the long value is still in use after it went")
	}
	if got := string(AppendJSON(nil, n)); got != `{"empty":"","a":"short","n":1,"esc":"a\nb"}` {
		t.Errorf("left is %s", got)
	}
}

func TestParseJSONNumbersAreTheNearestDoubles(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	for range 200000 {
		f := math.Float64frombits(rng.Uint64())
		if rng.Intn(2) == 0 {
			f = rng.Float64() * math.Pow(10, float64(rng.Intn(30)-12))
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		n, err := ParseJSON(FormatJSONFloat(f))
		if err != nil || n.Kind != JFloat || math.Float64bits(n.Float()) != math.Float64bits(f) {
			t.Fatalf("%v read back as %v, %v", f, n, err)
		}
	}
}

func TestNearestDouble(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for i := range 2000000 {
		value, exponent := rng.Uint64()>>rng.Intn(12), -rng.Intn(23)
		if i%4 == 0 { // halfway between two doubles, and next to it
			value = (1<<53+uint64(rng.Int63n(1<<53)))<<1 | 1
			exponent = 0
			for range rng.Intn(4) {
				if value < 1<<60 {
					value, exponent = value*10, exponent-1
				}
			}
			value += uint64(rng.Intn(3)) - 1
		}
		got, ok := nearestDouble(value, exponent)
		if !ok {
			continue
		}
		want, _ := strconv.ParseFloat(strconv.FormatUint(value, 10)+"e"+strconv.Itoa(exponent), 64)
		if got != want {
			t.Fatalf("%de%d is %v, want %v", value, exponent, got, want)
		}
	}
	for range 100000 {
		text := fmt.Sprintf("%08d", rng.Intn(1e8))
		if at := rng.Intn(16); at < 8 {
			text = text[:at] + string(rune(rng.Intn(128))) + text[at+1:]
		}
		want, err := strconv.ParseUint(text, 10, 64)
		w := binary.LittleEndian.Uint64([]byte(text))
		if eightDigits(w) != (err == nil) || err == nil && eightDigitsValue(w) != want {
			t.Fatalf("%q read as %v %d", text, eightDigits(w), eightDigitsValue(w))
		}
	}
}

func TestAppendIntIsStrconv(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	check := func(i int64) {
		if got, want := string(appendInt([]byte("x"), i)), "x"+strconv.FormatInt(i, 10); got != want {
			t.Fatalf("%s, want %s", got, want)
		}
	}
	for p := int64(1); p > 0 && p < math.MaxInt64/10; p *= 10 {
		for d := int64(-2); d < 3; d++ {
			check(p + d)
			check(-p + d)
		}
	}
	for bit := range 64 {
		check(1 << bit)
		check(1<<bit - 1)
	}
	for range 200000 {
		check(int64(rng.Uint64()) >> rng.Intn(64))
	}
}

// Keys that a text spells with escapes are not taken for the same letters
// without.
func TestParseJSONSameKeysSpelledDifferently(t *testing.T) {
	for doc, want := range map[string]string{
		`[{"a\"b":1,"c":2},{"a\"b":3,"c":4}]`:                          "",
		`[{"a":1,"b":2},{"\u0061":3,"b":4}]`:                           `[{"a":1,"b":2},{"a":3,"b":4}]`,
		`[{"ab":1},{"a":2},{"abc":3},{"ab":4}]`:                        "",
		`[{"a":1,"b":2},{"a":3,"a":4,"b":5}]`:                          `[{"a":1,"b":2},{"a":4,"b":5}]`,
		`[{"a":"x","b":2},{"a":[1],"a":"y"},{"b":"q","b":"z","a":{}}]`: `[{"a":"x","b":2},{"a":"y"},{"b":"z","a":{}}]`,
	} {
		n, err := ParseJSON(doc)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" {
			want = doc
		}
		if got := string(AppendJSON(nil, n)); got != want {
			t.Errorf("%s is %s", doc, got)
		}
	}
	for _, doc := range []string{`[{"a\"b":1},{"a"b":2}]`, `[{"a":1},{"a`, `[{"a":1},{"a"`, `[{"a":1},{"a" 1}]`} {
		if n, err := ParseJSON(doc); err == nil {
			t.Errorf("%s parsed as %s", doc, AppendJSON(nil, n))
		}
	}
}
