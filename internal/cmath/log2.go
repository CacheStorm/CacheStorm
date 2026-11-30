package cmath

import "math"

// Log2 is glibc's log2 (sysdeps/ieee754/dbl-64/e_log2.c) as x86-64 runs it,
// which RediSearch's log2() calls: built with FMA, so the code takes its
// __FP_FAST_FMA branch and the compiler fuses each product whose every use
// is an addition into it. Checked bit for bit against glibc on 40,000
// inputs and against Redis 8.2. Go's math.Log2 differs from it in the last
// bit for many inputs, which moves a GROUPBY group (hashed by its bits).
func Log2(x float64) float64 {
	fma := math.FMA
	ix := math.Float64bits(x)
	top := uint32(ix >> 48)
	const lo1, hi1 = 0x3feea4af00000000, 0x3ff0b55900000000 // 1-0x1.5b51p-5, 1+0x1.6ab2p-5
	if ix-lo1 < hi1-lo1 {
		if ix == math.Float64bits(1.0) {
			return 0
		}
		B := &log2Poly1
		r := x - 1.0
		hi := float64(r * log2InvLn2hi)
		lo := fma(r, log2InvLn2lo, fma(r, log2InvLn2hi, -hi))
		r2 := float64(r * r)
		r4 := float64(r2 * r2)
		t := fma(r, B[1], B[0])
		y := fma(r2, t, hi)
		lo += fma(r2, t, hi-y)
		a := fma(r2, fma(r, B[5], B[4]), fma(r, B[3], B[2]))
		c := fma(r2, fma(r, B[9], B[8]), fma(r, B[7], B[6]))
		lo = fma(r4, fma(r4, c, a), lo)
		return y + lo
	}
	if top-0x0010 >= 0x7ff0-0x0010 {
		switch {
		case ix*2 == 0:
			return math.Inf(-1)
		case ix == math.Float64bits(math.Inf(1)):
			return x
		case top&0x8000 != 0 || top&0x7ff0 == 0x7ff0:
			if x != x {
				return x
			}
			// __math_invalid: 0/0, the NaN x86 makes, sign bit set.
			return math.Float64frombits(0xfff8000000000000)
		}
		ix = math.Float64bits(x * 0x1p52)
		ix -= 52 << 52
	}
	const off = 0x3fe6000000000000
	tmp := ix - off
	i := (tmp >> (52 - 6)) % 64
	k := int64(tmp) >> 52
	iz := ix - (tmp & (0xfff << 52))
	invc, logc := log2Tab[i][0], log2Tab[i][1]
	z := math.Float64frombits(iz)
	r := fma(z, invc, -1.0)
	t1 := float64(r * log2InvLn2hi)
	t2 := fma(r, log2InvLn2lo, fma(r, log2InvLn2hi, -t1))
	t3 := float64(k) + logc
	hi := t3 + t1
	lo := t3 - hi + t1 + t2
	r2 := float64(r * r)
	r4 := float64(r2 * r2)
	A := &log2Poly
	p := fma(r4, fma(r, A[5], A[4]), fma(r2, fma(r, A[3], A[2]), fma(r, A[1], A[0])))
	return fma(r2, p, lo) + hi
}
