// Package cmath has the math functions whose results must match the C
// library's to the last bit: Go's math.Log can be one unit in the last
// place away from glibc's log.
package cmath

import "math"

// Log is glibc's log (sysdeps/ieee754/dbl-64/e_log.c) as x86-64 runs it,
// which RediSearch's BM25 IDF and log() call: built with FMA, so the code
// takes its __FP_FAST_FMA branch and the compiler fuses each product whose
// every use is an addition into it. glibc's log is not correctly rounded
// (up to 0.519 ULP), so a correctly rounded log differs from it now and
// then. Checked bit for bit against glibc on 1,000,000 inputs.
func Log(x float64) float64 {
	fma := math.FMA
	ix := math.Float64bits(x)
	top := uint32(ix >> 48)
	const lo1, hi1 = 0x3fee000000000000, 0x3ff1090000000000 // 1-0x1p-4, 1+0x1.09p-4
	if ix-lo1 < hi1-lo1 {
		if ix == math.Float64bits(1.0) {
			return 0
		}
		B := &logPoly1
		r := x - 1.0
		r2 := float64(r * r)
		r3 := float64(r * r2)
		p := fma(r3, fma(r3, B[10], fma(r2, B[9], fma(r, B[8], B[7]))), fma(r2, B[6], fma(r, B[5], B[4])))
		p = fma(r3, p, fma(r2, B[3], fma(r, B[2], B[1])))
		// r*2^27 and rhi*rhi*B[0] are exact, fused or not.
		w := float64(r * 0x1p27)
		rhi := r + w - w
		rlo := r - rhi
		w = float64(rhi*rhi) * B[0]
		hi := r + w
		lo := r - hi + w
		lo = fma(float64(B[0]*rlo), rhi+r, lo)
		y := fma(r3, p, lo)
		return y + hi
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
	i := (tmp >> (52 - 7)) % 128
	k := int64(tmp) >> 52
	iz := ix - (tmp & (0xfff << 52))
	invc, logc := logTab[i][0], logTab[i][1]
	z := math.Float64frombits(iz)
	r := fma(z, invc, -1.0)
	kd := float64(k)
	w := fma(kd, logLn2hi, logc)
	hi := w + r
	lo := fma(kd, logLn2lo, w-hi+r)
	r2 := float64(r * r)
	A := &logPoly
	q := fma(r2, fma(r, A[4], A[3]), fma(r, A[2], A[1]))
	y := fma(float64(r*r2), q, fma(r2, A[0], lo))
	return y + hi
}
