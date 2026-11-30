package search

import (
	"slices"
	"sync"
)

// forwardPrimes are the bucket counts of RediSearch's KHTable.
var forwardPrimes = []uint32{5, 11, 23, 47, 97, 199, 409, 823, 1741, 3469, 6949, 14033,
	28411, 57557, 116731, 236897, 480881, 976369, 1982627, 4026031, 8175383, 16601593,
	33712729, 68460391, 139022417, 282312799}

// forwardHash is RediSearch's rs_fnv_32a_buf from 0, which its forward
// index hashes terms with.
func forwardHash(t string) uint32 {
	var h uint32
	for i := 0; i < len(t); i++ {
		h ^= uint32(t[i])
		h *= 16777619
	}
	return h
}

// forwardTable is the state RediSearch's forward index keeps from one
// document to the next: one pooled indexing context serves every document
// of every index, and its KHTable keeps its bucket count when it is reset,
// sized for the first document the process indexed and grown since.
var forwardTable struct {
	sync.Mutex
	buckets uint32
}

// forwardStart is the bucket count the forward index starts a document
// with; chars sizes it for the process's first document.
func forwardStart(chars int) uint32 {
	if forwardTable.buckets != 0 {
		return forwardTable.buckets
	}
	est := uint32(chars / 5)
	for _, p := range forwardPrimes {
		if p > est {
			return p
		}
	}
	return forwardPrimes[len(forwardPrimes)-1]
}

// forwardGrow is the bucket count after a table of nb buckets that held
// n terms took one more: it grows to the next prime once it holds as many
// terms as buckets.
func forwardGrow(nb, n uint32) uint32 {
	if n != nb {
		return nb
	}
	for _, p := range forwardPrimes {
		if p > n {
			return p
		}
	}
	return nb
}

// forwardObserve has the forward index take a document of n distinct
// terms, growing as it would.
func forwardObserve(n, chars int) {
	forwardTable.Lock()
	defer forwardTable.Unlock()
	nb := forwardStart(chars)
	for i := 1; i <= n; i++ {
		nb = forwardGrow(nb, uint32(i))
	}
	forwardTable.buckets = nb
}

// forwardOrder returns a document's terms, given as it first met them, in
// the order RediSearch's forward index iterates them: a KHTable (of the
// bucket count it kept from earlier documents) that puts a new term at the
// head of its bucket, grows to the next prime once it holds as many terms
// as buckets (reversing the chains it moves), and is read bucket by
// bucket.
func forwardOrder(terms []string, chars int) []string {
	forwardTable.Lock()
	defer forwardTable.Unlock()
	nb := forwardStart(chars)
	defer func() { forwardTable.buckets = nb }()
	// The buckets that hold terms, by index: a document's terms are few
	// next to the buckets a large one left behind.
	buckets := make(map[uint32][]string)
	inOrder := func() []uint32 {
		keys := make([]uint32, 0, len(buckets))
		for k := range buckets {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return keys
	}
	n := uint32(0)
	rehash := func() {
		var newCap uint32
		for _, p := range forwardPrimes {
			if p > n {
				newCap = p
				break
			}
		}
		if newCap == 0 {
			return
		}
		nbk := make(map[uint32][]string, len(buckets))
		for _, k := range inOrder() {
			for _, t := range buckets[k] {
				i := forwardHash(t) % newCap
				nbk[i] = append([]string{t}, nbk[i]...)
			}
		}
		buckets, nb = nbk, newCap
	}
	prepend := func(t string) {
		n++
		if n == nb {
			rehash()
		}
		i := forwardHash(t) % nb
		buckets[i] = append([]string{t}, buckets[i]...)
	}
	for _, t := range terms {
		i := forwardHash(t) % nb
		if len(buckets[i]) == 0 {
			n++
			if n != nb {
				buckets[i] = []string{t}
				continue
			}
			rehash()
			prepend(t)
			n--
			continue
		}
		prepend(t)
	}
	out := make([]string, 0, len(terms))
	for _, k := range inOrder() {
		out = append(out, buckets[k]...)
	}
	return out
}

// ResetForwardIndex forgets the forward index's bucket count, as a new
// process starts without one: for tests whose replies depend on it.
func ResetForwardIndex() {
	forwardTable.Lock()
	forwardTable.buckets = 0
	forwardTable.Unlock()
}
