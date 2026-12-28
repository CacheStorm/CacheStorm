package command

import (
	"errors"
	"math"
	"math/rand"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Random members for SRANDMEMBER, HRANDFIELD, ZRANDMEMBER and SPOP. A
// collection is a slice, where any member is as near as another, or a Go map,
// which can only be walked, from a place that Go picks.
//
// Drawing one member from a map walks a random number of steps, up to
// drawSteps, since where Go starts is not even over the members. When so many
// are wanted that this would cost more than one walk over the whole map, that
// walk is what is done, and the choice is then exactly even.

const drawSteps = 64

// maxRandRepeats bounds the reply of a negative random-member count.
const maxRandRepeats = 1000000

var errRandCountRange = errors.New("ERR value is out of range, value must between -9223372036854775807 and 9223372036854775807")

// parseRandCount reads the count of SRANDMEMBER, HRANDFIELD and ZRANDMEMBER:
// so many different members, or when negative, so many draws.
func parseRandCount(arg string) (int64, error) {
	count, ok := parseRedisInt([]byte(arg))
	if !ok {
		return 0, ErrNotInteger
	}
	if count == math.MinInt64 {
		return 0, errRandCountRange
	}
	return count, nil
}

// pickKey draws a key of dict or, when that is nil, one of the items all
// lists.
func pickKey[V any](dict map[string]V, all func() []string) (string, bool) {
	if dict != nil {
		return drawKey(dict)
	}
	items := all()
	if len(items) == 0 {
		return "", false
	}
	return items[rand.Intn(len(items))], true
}

// pickKeys picks count different keys of a collection given as pickKey's is,
// or all of them when it has no more, in random order; or for a negative
// count, draws that many.
func pickKeys[V any](dict map[string]V, all func() []string, count int64) []string {
	if dict == nil {
		items := all()
		picked := pickIndexes(len(items), count)
		out := make([]string, len(picked))
		for i, at := range picked {
			out[i] = items[at]
		}
		return out
	}
	n := int64(len(dict))
	if n == 0 || count == 0 {
		return nil
	}
	if count < 0 {
		draws := min(-count, maxRandRepeats)
		out := make([]string, draws)
		if draws < n/drawSteps {
			for i := range out {
				out[i], _ = drawKey(dict)
			}
			return out
		}
		keys := make([]string, 0, n)
		for key := range dict {
			keys = append(keys, key)
		}
		for i := range out {
			out[i] = keys[rand.Intn(len(keys))]
		}
		return out
	}
	count = min(count, n)
	out := make([]string, 0, count)
	if count < n/drawSteps {
		seen := make(map[string]struct{}, count)
		for int64(len(out)) < count {
			key, _ := drawKey(dict)
			if _, again := seen[key]; !again {
				seen[key] = struct{}{}
				out = append(out, key)
			}
		}
		return out
	}
	// Each key is taken with the chance that the rest of the keys leaves it.
	for key := range dict {
		if rand.Int63n(n) < count-int64(len(out)) {
			if out = append(out, key); int64(len(out)) == count {
				break
			}
		}
		n--
	}
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// pickIndexes is pickKeys for the numbers below n.
func pickIndexes(n int, count int64) []int {
	if n == 0 || count == 0 {
		return nil
	}
	if count < 0 {
		out := make([]int, min(-count, maxRandRepeats))
		for i := range out {
			out[i] = rand.Intn(n)
		}
		return out
	}
	if count >= int64(n)/drawSteps {
		return rand.Perm(n)[:min(count, int64(n))]
	}
	out := make([]int, 0, count)
	seen := make(map[int]struct{}, count)
	for int64(len(out)) < count {
		i := rand.Intn(n)
		if _, again := seen[i]; !again {
			seen[i] = struct{}{}
			out = append(out, i)
		}
	}
	return out
}

// drawKey draws one key of dict.
func drawKey[V any](dict map[string]V) (key string, ok bool) {
	if len(dict) == 0 {
		return "", false
	}
	steps := rand.Intn(min(len(dict), drawSteps))
	for key = range dict {
		if steps == 0 {
			break
		}
		steps--
	}
	return key, true
}

func setItems(set *store.SetValue) func() []string {
	return func() []string {
		items := make([]string, 0, set.Card())
		for member := range set.All() {
			items = append(items, member)
		}
		return items
	}
}

func hashItems(hash *store.HashValue) func() []string {
	return func() []string {
		items := make([]string, 0, hash.Len())
		for field := range hash.All() {
			items = append(items, field)
		}
		return items
	}
}

// cmdZRANDMEMBER is ZRANDMEMBER key [count [WITHSCORES]].
func cmdZRANDMEMBER(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	count := int64(1)
	if n > 1 {
		var err error
		if count, err = parseRandCount(ctx.ArgString(1)); err != nil {
			return ctx.WriteError(err)
		}
	}
	withScores := n > 2
	if withScores {
		if n > 3 || !strings.EqualFold(ctx.ArgString(2), "WITHSCORES") {
			return ctx.WriteError(ErrSyntaxError)
		}
		if count > math.MaxInt64/2 || count < -math.MaxInt64/2 {
			return ctx.WriteError(errValueOutOfRange)
		}
	}
	z, err := getSortedSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	var picked []store.SortedEntry
	if z != nil {
		z.RLock()
		picked = pickEntries(z, count)
		z.RUnlock()
	}
	switch {
	case n > 1:
		return writeZEntries(ctx, picked, withScores)
	case len(picked) == 0:
		return ctx.WriteNull()
	}
	return ctx.WriteBulkString(picked[0].Member)
}

// pickEntries is pickKeys for a sorted set, which the caller has locked.
func pickEntries(z *store.SortedSetValue, count int64) []store.SortedEntry {
	picked := pickIndexes(z.Card(), count)
	out := make([]store.SortedEntry, len(picked))
	if len(picked) < z.Card()/drawSteps {
		for i, at := range picked {
			out[i] = z.At(at)
		}
		return out
	}
	all := z.GetAllEntries()
	for i, at := range picked {
		out[i] = all[at]
	}
	return out
}
