//go:build amd64 || arm64

package store

import "unsafe"

const canPrefetch = true

// prefetchAll has the processor fetch the two cache lines from each of the n
// addresses at at, and does not wait for them. An address need not be valid.
//
//go:noescape
func prefetchAll(at *unsafe.Pointer, n int)
