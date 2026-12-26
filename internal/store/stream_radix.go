package store

import "math/bits"

// radixKeyLen is the length of a key in the radix tree of a stream: the ID of a
// node's first entry, its milliseconds and sequence in big-endian order.
const radixKeyLen = 16

// commonBytes is how many leading bytes the keys of two IDs share.
func commonBytes(a, b StreamID) int {
	if a.Ms != b.Ms {
		return bits.LeadingZeros64(uint64(a.Ms^b.Ms)) / 8
	}
	return 8 + bits.LeadingZeros64(uint64(a.Seq^b.Seq))/8
}

// streamRadixNodes is XINFO STREAM's radix-tree-nodes: how many nodes a radix
// tree over the stream's keys has. Such a tree has a node where keys part, one
// at the end of every key, and one for all the bytes in a row, if there are any,
// that lead from one of these to the next without a choice.
//
// The keys are in order, so the places where they part follow from what each
// shares with the next: forks holds the depths of those on the way to the
// current key, and one is complete when the next key parts above it.
func streamRadixNodes(nodes []*streamNode) int {
	if len(nodes) == 0 {
		return 1
	}
	total := 0
	// place counts a fork or an end at depth, and the bytes that lead to it
	// from the byte after the fork above, which is at -1 when there is none.
	place := func(depth, above int) {
		total++
		if depth > above+1 {
			total++
		}
	}
	forks := append(make([]int, 0, radixKeyLen+1), -1)
	for i, n := range nodes {
		shared := -1
		if i+1 < len(nodes) {
			shared = commonBytes(n.master, nodes[i+1].master)
		}
		if shared > forks[len(forks)-1] {
			forks = append(forks, shared)
		}
		place(radixKeyLen, forks[len(forks)-1])
		for top := len(forks) - 1; forks[top] > shared; top = len(forks) - 1 {
			depth := forks[top]
			forks = forks[:top]
			if shared > forks[top-1] {
				forks = append(forks, shared)
			}
			place(depth, forks[len(forks)-1])
		}
	}
	return total
}
