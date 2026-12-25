package command

import (
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"sync"

	"github.com/cachestorm/cachestorm/internal/cmath"
	"github.com/cachestorm/cachestorm/internal/store"
)

// tdigestSketch is a merging t-digest, after "Computing Extremely Accurate
// Quantiles Using t-Digests" by Ted Dunning and Otmar Ertl (2019).
//
// Its samples are kept as centroids, a mean and how many samples it stands
// for. The first merged of them are in order of their means, and small
// enough for the quantile they are at: the nearer to an end, the fewer
// samples one may hold. Samples added since then follow in no order, until
// the room is used up or a query needs the order.
type tdigestSketch struct {
	mu             sync.Mutex
	compression    int64
	centroids      []tdCentroid
	merged         int
	mergedWeight   int64
	unmergedWeight int64
	min, max       float64
	compressions   int64
}

type tdCentroid struct {
	mean   float64
	weight int64
}

var errTDigestOverflow = errors.New("ERR T-Digest: overflow detected")

func newTDigestSketch(compression int64) *tdigestSketch {
	td := &tdigestSketch{compression: compression}
	td.resetLocked()
	return td
}

func (td *tdigestSketch) Type() store.DataType { return store.DataTypeTDigest }
func (td *tdigestSketch) String() string       { return "tdigest" }
func (td *tdigestSketch) ExtensionType() byte  { return store.ExtensionTDigest }

func (td *tdigestSketch) SizeOf() int64 {
	td.mu.Lock()
	defer td.mu.Unlock()
	return int64(cap(td.centroids))*16 + 128
}

func (td *tdigestSketch) Clone() store.Value {
	td.mu.Lock()
	defer td.mu.Unlock()
	return &tdigestSketch{
		compression:    td.compression,
		centroids:      slices.Clone(td.centroids),
		merged:         td.merged,
		mergedWeight:   td.mergedWeight,
		unmergedWeight: td.unmergedWeight,
		min:            td.min,
		max:            td.max,
		compressions:   td.compressions,
	}
}

// tdHeader is the size of what MarshalBinary writes before the centroids.
const tdHeader = 64

func (td *tdigestSketch) MarshalBinary() ([]byte, error) {
	td.mu.Lock()
	defer td.mu.Unlock()
	out := make([]byte, 0, tdHeader+16*len(td.centroids))
	for _, v := range [tdHeader / 8]uint64{
		uint64(td.compression), uint64(td.merged), uint64(td.mergedWeight), uint64(td.unmergedWeight),
		uint64(td.compressions), math.Float64bits(td.min), math.Float64bits(td.max), uint64(len(td.centroids)),
	} {
		out = binary.LittleEndian.AppendUint64(out, v)
	}
	for _, c := range td.centroids {
		out = binary.LittleEndian.AppendUint64(out, math.Float64bits(c.mean))
		out = binary.LittleEndian.AppendUint64(out, uint64(c.weight))
	}
	return out, nil
}

func decodeTDigest(data []byte) (store.Value, error) {
	if len(data) < tdHeader {
		return nil, store.ErrExtensionFormat
	}
	next := func() uint64 {
		v := binary.LittleEndian.Uint64(data)
		data = data[8:]
		return v
	}
	compression := int64(next())
	if compression <= 0 || compression > 1<<20 {
		return nil, store.ErrExtensionFormat
	}
	td := newTDigestSketch(compression)
	merged := next()
	next() // the weights, which are counted below
	next()
	td.compressions = int64(next())
	td.min, td.max = math.Float64frombits(next()), math.Float64frombits(next())
	n := next()
	if n > uint64(td.capacity()) || uint64(len(data)) != 16*n || merged > n {
		return nil, store.ErrExtensionFormat
	}
	td.merged = int(merged)
	td.centroids = make([]tdCentroid, n)
	for i := range td.centroids {
		td.centroids[i] = tdCentroid{math.Float64frombits(next()), int64(next())}
	}
	if !td.countWeights() {
		return nil, store.ErrExtensionFormat
	}
	return td, nil
}

func init() {
	store.RegisterExtension(store.ExtensionTDigest, decodeTDigest)
	store.LoadRedisTDigest = loadRedisTDigest
}

// RedisTDigestState is the digest as Redis saves it. Saving compresses the
// digest itself, as in Redis, so that the copy and the original go on alike.
func (td *tdigestSketch) RedisTDigestState() (store.TDigestState, error) {
	td.mu.Lock()
	defer td.mu.Unlock()
	td.compressLocked()
	st := store.TDigestState{
		Compression:       float64(td.compression),
		Min:               td.min,
		Max:               td.max,
		Cap:               int64(td.capacity()),
		MergedNodes:       int64(td.merged),
		TotalCompressions: td.compressions,
		MergedWeight:      td.mergedWeight,
		Means:             make([]float64, td.merged),
		Weights:           make([]int64, td.merged),
	}
	for i, c := range td.centroids {
		st.Means[i], st.Weights[i] = c.mean, c.weight
	}
	return st, nil
}

// loadRedisTDigest builds a digest from what Redis saved. Redis 8.2 leaves
// a single sample uncompressed and out of the file; it is the minimum.
func loadRedisTDigest(st store.TDigestState) (store.Value, error) {
	compression := int64(st.Compression)
	if compression <= 0 || float64(compression) != st.Compression || compression > (math.MaxInt64-10)/6 {
		return nil, store.ErrExtensionFormat
	}
	td := newTDigestSketch(compression)
	n := len(st.Means)
	if st.Cap != int64(td.capacity()) || int64(n) != st.MergedNodes || n != len(st.Weights) ||
		st.UnmergedNodes < 0 || st.MergedNodes+st.UnmergedNodes > st.Cap {
		return nil, store.ErrExtensionFormat
	}
	td.min, td.max, td.compressions = st.Min, st.Max, st.TotalCompressions
	td.merged = n
	td.centroids = make([]tdCentroid, n, n+1)
	for i := range td.centroids {
		td.centroids[i] = tdCentroid{st.Means[i], st.Weights[i]}
	}
	if n == 0 && st.UnmergedWeight > 0 && st.Min == st.Max {
		td.centroids = append(td.centroids, tdCentroid{st.Min, st.UnmergedWeight})
	}
	if !td.countWeights() {
		return nil, store.ErrExtensionFormat
	}
	return td, nil
}

// countWeights sets the weights of a loaded digest from its centroids; Redis
// saves them as doubles, which need not add up. It is false when they are
// more than a digest can count.
func (td *tdigestSketch) countWeights() bool {
	td.mergedWeight, td.unmergedWeight = 0, 0
	for i, c := range td.centroids {
		if c.weight <= 0 || c.weight > math.MaxInt64-td.total() {
			return false
		}
		if i < td.merged {
			td.mergedWeight += c.weight
		} else {
			td.unmergedWeight += c.weight
		}
	}
	return true
}

// capacity is how many centroids the digest has room for.
func (td *tdigestSketch) capacity() int { return int(6*td.compression + 10) }

func (td *tdigestSketch) resetLocked() {
	td.centroids = td.centroids[:0]
	td.merged, td.mergedWeight, td.unmergedWeight, td.compressions = 0, 0, 0, 0
	td.min, td.max = math.MaxFloat64, -math.MaxFloat64
}

func (td *tdigestSketch) unmergedNodes() int { return len(td.centroids) - td.merged }

func (td *tdigestSketch) total() int64 { return td.mergedWeight + td.unmergedWeight }

func (td *tdigestSketch) addLocked(mean float64, weight int64) error {
	if len(td.centroids) >= td.capacity()-1 {
		td.compressLocked()
	}
	if weight > math.MaxInt64-td.total() {
		return errTDigestOverflow
	}
	td.centroids = append(td.centroids, tdCentroid{mean, weight})
	td.unmergedWeight += weight
	td.min, td.max = min(td.min, mean), max(td.max, mean)
	return nil
}

// mergeFrom adds the centroids of another digest, after compressing both.
func (td *tdigestSketch) mergeFrom(from *tdigestSketch) error {
	td.compressLocked()
	from.compressLocked()
	for _, c := range from.centroids {
		if err := td.addLocked(c.mean, c.weight); err != nil {
			return err
		}
	}
	return nil
}

var tdScratch = sync.Pool{New: func() any { return new([]tdCentroid) }}

// compressLocked puts the centroids in order and joins neighbours as long
// as the result is small enough for its place.
func (td *tdigestSketch) compressLocked() {
	if td.unmergedNodes() == 0 {
		return
	}
	all := td.centroids
	added := all[td.merged:]
	slices.SortFunc(added, func(a, b tdCentroid) int {
		return cmp.Or(cmp.Compare(a.mean, b.mean), cmp.Compare(a.weight, b.weight))
	})
	if td.merged > 0 && added[0].mean < all[td.merged-1].mean {
		scratch := tdScratch.Get().(*[]tdCentroid)
		late := (*scratch)[:0]
		late = append(late, added...)
		i, at := td.merged-1, len(all)-1
		for j := len(late) - 1; j >= 0; at-- {
			if i >= 0 && all[i].mean > late[j].mean {
				all[at] = all[i]
				i--
			} else {
				all[at] = late[j]
				j--
			}
		}
		*scratch = late
		tdScratch.Put(scratch)
	}

	total := float64(td.total())
	scale := float64(td.compression) / (2 * math.Pi * total * cmath.Log(total))
	// room is what the paper's scale function k2 allows at a quantile.
	room := func(q float64) float64 { return q * (1 - q) }
	last := 0
	before := 0.0 // the weight of the centroids up to last
	for _, c := range all[1:] {
		into := &all[last]
		joined := float64(into.weight) + float64(c.weight)
		if size := joined * scale; size <= room(before/total) && size <= room((before+joined)/total) {
			into.weight += c.weight
			into.mean += (c.mean - into.mean) * float64(c.weight) / float64(into.weight)
			continue
		}
		before += float64(into.weight)
		last++
		all[last] = c
	}
	td.centroids = all[:last+1]
	td.merged = last + 1
	td.mergedWeight, td.unmergedWeight = td.total(), 0
	td.compressions++
}

// The samples of a centroid are taken to lie evenly around its mean, half on
// either side, save that a single sample is a point. Between two centroids
// the rank so rises from the half of one to the half of the other; next to a
// point it does so from the far side of its own half.

// margin is how much of a centroid's half is not spread out.
func (c tdCentroid) margin() float64 {
	if c.weight == 1 {
		return 0.5
	}
	return 0
}

// between is the value with the ranks left and right to the two centroids.
func (c tdCentroid) between(next tdCentroid, left, right float64) float64 {
	x := (c.mean*right + next.mean*left) / (left + right)
	return max(c.mean, min(x, next.mean))
}

// cdfLocked estimates the share of samples below v, an equal one counting
// half.
func (td *tdigestSketch) cdfLocked(v float64) float64 {
	td.compressLocked()
	n := float64(td.mergedWeight)
	switch {
	case td.merged == 0:
		return math.NaN()
	case v < td.min:
		return 0
	case v > td.max:
		return 1
	case td.merged == 1:
		if td.min == td.max {
			return 0.5
		}
		return (v - td.min) / (td.max - td.min)
	}
	all := td.centroids[:td.merged]
	first, last := all[0], all[len(all)-1]
	if v < first.mean {
		return tdTail(v-td.min, first.mean-td.min, first.weight) / n
	}
	if v > last.mean {
		return 1 - tdTail(td.max-v, td.max-last.mean, last.weight)/n
	}

	before := 0.0
	i := 0
	for ; all[i].mean < v; i++ {
		before += float64(all[i].weight)
	}
	if all[i].mean == v {
		equal := 0.0
		for ; i < len(all) && all[i].mean == v; i++ {
			equal += float64(all[i].weight)
		}
		return (before + equal/2) / n
	}
	a, b := all[i-1], all[i]
	before -= float64(a.weight)
	half := float64(a.weight) / 2
	spread := half + float64(b.weight)/2 - a.margin() - b.margin()
	return (before + half + a.margin() + spread*(v-a.mean)/(b.mean-a.mean)) / n
}

// tdTail is the rank of a value at a distance from the end of the digest,
// where the outermost centroid is reach away. The end itself is a sample.
func tdTail(distance, reach float64, weight int64) float64 {
	if distance == 0 {
		return 0.5
	}
	return 1 + distance/reach*(float64(weight)/2-1)
}

// tdCursor finds values by rank, faster when the ranks rise.
type tdCursor struct {
	td     *tdigestSketch
	i      int
	before float64 // the weight of the centroids before i
}

// quantiles compresses the digest and starts a search in it.
func (td *tdigestSketch) quantiles() tdCursor {
	td.compressLocked()
	return tdCursor{td: td}
}

func (td *tdigestSketch) quantileLocked(q float64) float64 {
	c := td.quantiles()
	return c.at(q)
}

// at estimates the value at the quantile q.
func (c *tdCursor) at(q float64) float64 {
	td := c.td
	all := td.centroids[:td.merged]
	switch len(all) {
	case 0:
		return math.NaN()
	case 1:
		return all[0].mean
	}
	n := float64(td.mergedWeight)
	rank := q * n
	first, last := all[0], all[len(all)-1]
	if rank < 1 {
		return td.min
	}
	if half := float64(first.weight) / 2; first.weight > 1 && rank < half {
		return td.min + (rank-1)/(half-1)*(first.mean-td.min)
	}
	if rank > n-1 {
		return td.max
	}
	if half := float64(last.weight) / 2; last.weight > 1 && n-rank <= half {
		return td.max - (n-rank-1)/(half-1)*(td.max-last.mean)
	}

	if rank < c.before+float64(all[c.i].weight)/2 {
		c.i, c.before = 0, 0
	}
	for ; c.i < len(all)-1; c.i++ {
		a, b := all[c.i], all[c.i+1]
		start := c.before + float64(a.weight)/2
		end := start + (float64(a.weight)+float64(b.weight))/2
		if rank < end {
			switch {
			case a.weight == 1 && rank-start < 0.5:
				return a.mean
			case b.weight == 1 && end-rank <= 0.5:
				return b.mean
			}
			return a.between(b, rank-start-a.margin(), end-rank-b.margin())
		}
		c.before += float64(a.weight)
	}
	return last.mean
}

// trimmedMeanLocked is the mean of the samples from one quantile to another.
func (td *tdigestSketch) trimmedMeanLocked(low, high float64) float64 {
	td.compressLocked()
	n := float64(td.mergedWeight)
	from, to := math.Floor(low*n), math.Ceil(high*n)
	sum, weight, before := 0.0, 0.0, 0.0
	for _, c := range td.centroids[:td.merged] {
		after := before + float64(c.weight)
		if before <= from && to <= after {
			return c.mean
		}
		if inside := min(after, to) - max(before, from); inside > 0 {
			sum += c.mean * inside
			weight += inside
		}
		if before = after; before >= to {
			break
		}
	}
	return sum / weight
}

func (td *tdigestSketch) meanLocked() float64 { return td.trimmedMeanLocked(0, 1) }

// rankLocked estimates how many samples are below v, or above it: -1 beyond
// that end, and -2 of an empty digest.
func (td *tdigestSketch) rankLocked(v float64, above bool) int64 {
	n := td.total()
	if n == 0 {
		return -2
	}
	low, high := int64(-1), n
	if above {
		low, high = n, -1
	}
	switch {
	case v < td.min:
		return low
	case v > td.max:
		return high
	}
	// Half of an equal sample is below v, half above; neither is counted.
	below := td.cdfLocked(v) * float64(n)
	if above {
		return n - int64(math.Round(below))
	}
	return int64(math.Ceil(below - 0.5))
}

// byRankLocked estimates the value with rank samples below it, or above it.
func (td *tdigestSketch) byRankLocked(rank float64, above bool) float64 {
	n := float64(td.total())
	switch {
	case n == 0:
		return math.NaN()
	case rank >= n && above:
		return math.Inf(-1)
	case rank >= n:
		return math.Inf(1)
	case above:
		rank = n - rank - 1
	}
	return td.quantileLocked(rank / n)
}
