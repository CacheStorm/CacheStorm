package vectorset

import (
	"cmp"
	"errors"
	"math"
	"slices"
)

// The RDB encoding of a node is its vector and a list of numbers: its id, its
// level with the version in the fourth byte, for each level from 0 up the
// number of links, the most it may have, the ids at their other ends and,
// from version 1, the distance of the farthest and its position, and last the
// Q8 scale and the vector's length as float32 bits.
const (
	serialVersion = 1
	maxSerialRoom = 4 * MaxM
)

var errCorrupt = errors.New("vectorset: corrupt index data")

func packFloat(hi float32, lo uint32) uint64 {
	return uint64(math.Float32bits(hi))<<32 | uint64(lo)
}

// Serialize returns the RDB encoding of a node.
func (ix *Index) Serialize(n *Node) (raw []byte, params []uint64) {
	params = []uint64{n.id, serialVersion<<24 | uint64(n.Level())}
	for level, links := range n.links {
		params = append(params, uint64(len(links)), uint64(max(ix.room(level), len(links))))
		for _, l := range links {
			params = append(params, ix.nodes[l.slot].id)
		}
		if last := len(links) - 1; last >= 0 {
			params = append(params, packFloat(links[last].dist, uint32(last)))
		} else {
			params = append(params, 0)
		}
	}
	return ix.Raw(n), append(params, packFloat(n.scale, math.Float32bits(n.length)))
}

// Load adds a node from its RDB encoding. Once all are added FinishLoad links
// them; until then, and after an error, the index is of no other use.
func (ix *Index) Load(raw []byte, params []uint64, value any) (*Node, error) {
	if len(raw) != ix.VectorBytes() || len(params) < 3 {
		return nil, errCorrupt
	}
	level, version := params[1]&0xff, params[1]>>24
	if level >= MaxLevel || version > serialVersion {
		return nil, errCorrupt
	}
	n := &Node{Value: value, id: params[0], links: make([][]link, level+1)}
	ends := make([][]uint64, level+1)
	rest := params[2:]
	for i := range ends {
		if len(rest) < 2 {
			return nil, errCorrupt
		}
		count, room := rest[0], rest[1]
		rest = rest[2:]
		if count > room || room > maxSerialRoom || count+uint64(version) > uint64(len(rest)) {
			return nil, errCorrupt
		}
		ends[i] = slices.Clone(rest[:count])
		rest = rest[count:]
		if version > 0 {
			if farthest := uint64(uint32(rest[0])); farthest >= max(count, 1) {
				return nil, errCorrupt
			}
			rest = rest[1:]
		}
	}
	if len(rest) != 1 {
		return nil, errCorrupt
	}
	n.length = math.Float32frombits(uint32(rest[0]))
	var scale float32
	if ix.quant == QuantQ8 {
		scale = math.Float32frombits(uint32(rest[0] >> 32))
	}
	v := vectorFromBytes(raw, ix.quant, scale)
	ix.add(n, &v)
	ix.loading = append(ix.loading, ends)
	ix.lastID = max(ix.lastID, n.id)
	return n, nil
}

// FinishLoad links the nodes added by Load. Links must join two different
// nodes of the level once, and be known to both.
func (ix *Index) FinishLoad() error {
	slots := make(map[uint64]uint32, len(ix.nodes))
	for _, n := range ix.nodes {
		slots[n.id] = n.slot
	}
	if len(slots) != len(ix.nodes) {
		return errCorrupt
	}
	for slot, levels := range ix.loading {
		n := ix.nodes[slot]
		for level, ids := range levels {
			links := make([]link, len(ids))
			for i, id := range ids {
				end, ok := slots[id]
				if !ok || end == n.slot || len(ix.nodes[end].links) <= level {
					return errCorrupt
				}
				links[i].slot = end
			}
			slices.SortFunc(links, bySlot)
			for i := 1; i < len(links); i++ {
				if links[i].slot == links[i-1].slot {
					return errCorrupt
				}
			}
			n.links[level] = links
			ix.links += int64(len(links))
		}
	}
	ix.loading = nil
	for _, n := range ix.nodes {
		v := ix.at(n.slot)
		for level, links := range n.links {
			for i := range links {
				back := ix.nodes[links[i].slot].links[level]
				at, ok := slices.BinarySearchFunc(back, link{slot: n.slot}, bySlot)
				if !ok {
					return errCorrupt
				}
				if links[i].slot > n.slot {
					links[i].dist = ix.from(&v, links[i].slot)
					back[at].dist = links[i].dist
				}
			}
		}
		if ix.entry == nil || len(n.links) > len(ix.entry.links) {
			ix.entry = n
		}
	}
	for _, n := range ix.nodes {
		for _, links := range n.links {
			slices.SortFunc(links, byDistance)
		}
	}
	ix.mend()
	return nil
}

func bySlot(a, b link) int { return cmp.Compare(a.slot, b.slot) }
