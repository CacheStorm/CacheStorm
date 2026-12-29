package store

import (
	"bytes"
	"math/rand"
	"strconv"
	"testing"
)

func listArgs(vals ...string) [][]byte {
	out := make([][]byte, len(vals))
	for i, v := range vals {
		out[i] = []byte(v)
	}
	return out
}

func wantListEncoding(t *testing.T, step string, v *ListValue, want string) {
	t.Helper()
	if got := v.Encoding(); got != want {
		t.Fatalf("%s: encoding = %s, want %s", step, got, want)
	}
}

// The expectations below are Redis 7.4's replies to the same commands, but for
// one: Redis keeps the two elements left at the end of r a quicklist, because
// they are in two of its nodes.
func TestListEncodingFollowsRedis(t *testing.T) {
	defer SetListMaxListpackSize(-2)

	SetListMaxListpackSize(4)
	q := &ListValue{}
	q.PushBack(listArgs("1", "2", "3", "4", "5")...)
	wantListEncoding(t, "RPUSH q 1..5", q, "quicklist")
	q.PopBack(1)
	wantListEncoding(t, "RPOP q", q, "quicklist")
	q.PopBack(2)
	wantListEncoding(t, "RPOP q 2", q, "listpack")

	r := &ListValue{}
	r.PushBack(listArgs("1", "2", "3", "4")...)
	r.PushBack(listArgs("5", "6", "7", "8", "9")...)
	r.TryGrow([]byte("x"))
	r.InsertAt(2, []byte("x"), false)
	wantListEncoding(t, "LINSERT r BEFORE 3 x", r, "quicklist")
	if got := bytes.Join(r.PopFront(8), []byte(" ")); string(got) != "1 2 x 3 4 5 6 7" {
		t.Fatalf("LPOP r 8 = %q", got)
	}
	wantListEncoding(t, "LPOP r 8", r, "listpack")

	SetListMaxListpackSize(-2)
	big := &ListValue{}
	for i := 0; i < 40; i++ {
		big.PushBack(bytes.Repeat([]byte("w"), 300))
	}
	wantListEncoding(t, "RPUSH 40 x 300 bytes", big, "quicklist")
	big.Trim(0, 5)
	wantListEncoding(t, "LTRIM 0 5", big, "listpack")
}

func TestListEncodingLargeElementPinsQuicklist(t *testing.T) {
	v := &ListValue{}
	v.PushBack(listArgs("a", "b")...)
	huge := bytes.Repeat([]byte("z"), 9000)
	v.TryGrow(huge)
	v.SetAt(0, huge)
	wantListEncoding(t, "LSET of a 9000-byte element", v, "quicklist")
	v.DeleteAt([]int{0})
	wantListEncoding(t, "LREM of the large element", v, "listpack")
}

func TestPackedElemSize(t *testing.T) {
	for _, c := range []struct {
		el   string
		want int
	}{
		{"0", 2}, {"127", 2}, {"128", 3}, {"-4096", 3}, {"32767", 4},
		{"8388607", 5}, {"2147483647", 6}, {"9223372036854775807", 10},
		{"007", 5}, {"-0", 4}, {"", 2}, {string(bytes.Repeat([]byte("v"), 63)), 65},
		{string(bytes.Repeat([]byte("v"), 64)), 67},
	} {
		if got := packedElemSize([]byte(c.el)); got != c.want {
			t.Errorf("packedElemSize(%q) = %d, want %d", c.el, got, c.want)
		}
	}
}

// What a list remembers about itself is what counting its elements gives.
func TestListKeepsItsPackedSize(t *testing.T) {
	defer SetListMaxListpackSize(-2)
	seen := map[string]int{}
	for _, limit := range []int64{-2, -1, 4, 128, 0} {
		SetListMaxListpackSize(limit)
		rng := rand.New(rand.NewSource(limit + 9))
		v := &ListValue{}
		for step := range 4000 {
			el := strconv.AppendInt(nil, rng.Int63()>>rng.Intn(63)-rng.Int63n(3000), 10)
			if rng.Intn(3) == 0 {
				el = bytes.Repeat([]byte("x"), rng.Intn(1<<rng.Intn(13)))
			}
			switch op := rng.Intn(10); {
			case op < 3:
				v.PushBack(el, el)
			case op < 4:
				v.PushFront(el)
			case op < 5:
				v.PopFront(rng.Intn(4))
			case op < 6:
				v.PopBack(rng.Intn(4))
			case v.Len() == 0:
			case op < 7:
				v.TryGrow(el)
				v.SetAt(rng.Intn(v.Len()), el)
			case op < 8:
				v.TryGrow(el)
				v.InsertAt(rng.Intn(v.Len()), el, rng.Intn(2) == 0)
			case op < 9:
				v.DeleteAt([]int{rng.Intn(v.Len())})
			case rng.Intn(20) == 0:
				v.Trim(v.Len()/4, v.Len()/2)
			default:
				v.Rotate(rng.Intn(2) == 0, rng.Intn(2) == 0)
			}
			fresh := NewListFrom(v.Elements())
			if v.packedElems() != fresh.packedElems() || v.Len() != fresh.Len() {
				t.Fatalf("limit %d step %d: packed %d for %d elements, counted %d for %d", limit, step, v.packedElems(), v.Len(), fresh.packedElems(), fresh.Len())
			}
			if v.Encoding() == "listpack" && fresh.Encoding() == "quicklist" && v.packedElems() < listCountedBytes/2 {
				t.Fatalf("limit %d step %d: a list over the limit is a listpack", limit, step)
			}
			seen[v.Encoding()]++
		}
	}
	if seen["listpack"] < 1000 || seen["quicklist"] < 1000 {
		t.Fatalf("encodings seen: %v", seen)
	}
}
