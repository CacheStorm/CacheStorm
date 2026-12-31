//go:build !amd64 && !arm64

package store

import "unsafe"

const canPrefetch = false

func prefetchAll(*unsafe.Pointer, int) {}
