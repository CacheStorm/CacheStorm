package command

import (
	"errors"
	"math"
	"math/rand"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// Random members for SRANDMEMBER, HRANDFIELD, ZRANDMEMBER and SPOP. A
// collection draws one member at a time, each as likely as another, which costs
// about as much as going past drawSteps members does: when more are wanted
// than that pays for, one walk over the whole collection is what is done.

const drawSteps = 16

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

// drawn is a hash or set, which the caller has locked.
type drawn interface {
	size() int
	draw() string
	each(fn func(key string) bool)
}

type drawnHash struct{ *store.HashValue }

func (h drawnHash) size() int    { return h.Len() }
func (h drawnHash) draw() string { field, _ := h.Draw(); return field }
func (h drawnHash) each(fn func(string) bool) {
	h.Range(func(field string, _ []byte) bool { return fn(field) })
}

type drawnSet struct{ *store.SetValue }

func (s drawnSet) size() int                 { return s.Card() }
func (s drawnSet) draw() string              { member, _ := s.Draw(); return member }
func (s drawnSet) each(fn func(string) bool) { s.Range(fn) }

// pickKeys picks count different keys of c, or all of them when it has no
// more, in random order; or for a negative count, draws that many.
func pickKeys(c drawn, count int64) []string {
	n := int64(c.size())
	if n == 0 || count == 0 {
		return nil
	}
	if count < 0 {
		draws := min(-count, maxRandRepeats)
		out := make([]string, draws)
		if draws < n/drawSteps {
			for i := range out {
				out[i] = c.draw()
			}
			return out
		}
		keys := make([]string, 0, n)
		c.each(func(key string) bool {
			keys = append(keys, key)
			return true
		})
		for i := range out {
			out[i] = keys[rand.Intn(len(keys))]
		}
		return out
	}
	count = min(count, n)
	out := make([]string, 0, count)
	if count <= n/drawSteps {
		seen := make(map[string]struct{}, count)
		for int64(len(out)) < count {
			key := c.draw()
			if _, again := seen[key]; !again {
				seen[key] = struct{}{}
				out = append(out, key)
			}
		}
		return out
	}
	// Each key is taken with the chance that the rest of the keys leaves it.
	c.each(func(key string) bool {
		if rand.Int63n(n) < count-int64(len(out)) {
			out = append(out, key)
		}
		n--
		return int64(len(out)) < count
	})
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
