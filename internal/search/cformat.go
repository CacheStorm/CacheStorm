package search

import (
	"math"
	"strconv"
)

// formatC writes a number as C's printf does with the verb and precision.
func formatC(f float64, verb byte, precision int) string {
	var s string
	switch {
	case math.IsNaN(f):
		s = "nan"
	case math.IsInf(f, 0):
		s = "inf"
	default:
		return strconv.FormatFloat(f, verb, precision, 64)
	}
	if math.Signbit(f) {
		return "-" + s
	}
	return s
}

// FormatCG is C's %g.
func FormatCG(f float64) string { return formatC(f, 'g', 6) }

// formatCF is C's %f.
func formatCF(f float64) string { return formatC(f, 'f', 6) }
