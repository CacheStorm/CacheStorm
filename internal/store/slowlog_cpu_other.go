//go:build !unix

package store

import "time"

// processCPUTime is not measured here; slow commands are charged their
// whole duration.
func processCPUTime() (time.Duration, bool) { return 0, false }
