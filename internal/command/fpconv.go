package command

import "github.com/cachestorm/cachestorm/internal/fpconv"

// fpconvDtoa writes a double as Redis writes a score.
func fpconvDtoa(f float64) string { return fpconv.Dtoa(f) }
