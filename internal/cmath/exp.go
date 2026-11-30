package cmath

import "math"

// Exp is a port of glibc's exp (sysdeps/ieee754/dbl-64/e_exp.c, its FMA
// build on x86-64), which RediSearch's exp() calls. Go's math.Exp differs
// from it in the last bit for some inputs. It shares the exp core and
// table of Pow.
func Exp(x float64) float64 {
	bits := math.Float64bits(x)
	abstop := uint32(bits>>52) & 0x7ff
	if abstop >= 0x409 {
		switch {
		case bits == math.Float64bits(math.Inf(-1)):
			return 0
		case abstop >= 0x7ff:
			return 1.0 + x
		case bits>>63 != 0:
			return 0
		}
		return math.Inf(1)
	}
	return powExp(x, 0, 0)
}
