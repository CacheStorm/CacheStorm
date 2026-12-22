// Package cmath has exp, log, log2 and pow within 0.501 units in the last
// place, the same on every platform. Go's own differ by architecture and are
// off by up to one unit.
//
// Each works in pairs of float64s whose sum carries about 106 bits. The
// argument is reduced against a table of 128 steps, built at start-up from
// the defining series, and a short Taylor polynomial covers what is left.
package cmath

import "math"

const (
	steps    = 128
	logFirst = 90
	logLast  = 182
)

// dd is the unevaluated sum hi+lo, with |lo| at most half a unit of hi.
type dd struct{ hi, lo float64 }

var (
	ln2     = dd{0x1.62e42fefa39efp-1, 0x1.abc9e3b39803fp-56}
	invLn2  = dd{0x1.71547652b82fep+0, 0x1.777d0ffda0d24p-56}
	expStep [steps]dd
	logStep [logLast - logFirst + 1]struct {
		inv float64
		log dd
	}
)

func init() {
	for i := range expStep {
		x := ln2.mul(dd{hi: float64(i) / steps})
		sum := dd{hi: 1}
		for k := 30; k > 0; k-- {
			sum = dd{hi: 1}.add(sum.mul(x).div(dd{hi: float64(k)}))
		}
		expStep[i] = sum
	}
	for i := range logStep {
		inv := steps / float64(logFirst+i)
		logStep[i].inv = inv
		// -log(inv) = 2 atanh(s) = 2(s + s^3/3 + s^5/5 + ...)
		s := twoSum(1, -inv).div(twoSum(1, inv))
		sq, sum := s.mul(s), dd{}
		for k := 61; k > 0; k -= 2 {
			sum = sum.mul(sq).add(dd{hi: 1}.div(dd{hi: float64(k)}))
		}
		sum = sum.mul(s)
		logStep[i].log = dd{2 * sum.hi, 2 * sum.lo}
	}
}

func twoSum(a, b float64) dd {
	s := a + b
	t := s - a
	return dd{s, (a - (s - t)) + (b - t)}
}

// quickSum is twoSum for |a| >= |b|.
func quickSum(a, b float64) dd {
	s := a + b
	return dd{s, b - (s - a)}
}

func twoProd(a, b float64) dd {
	p := float64(a * b)
	return dd{p, math.FMA(a, b, -p)}
}

func (x dd) add(y dd) dd {
	s, t := twoSum(x.hi, y.hi), twoSum(x.lo, y.lo)
	s = quickSum(s.hi, s.lo+t.hi)
	return quickSum(s.hi, s.lo+t.lo)
}

func (x dd) mul(y dd) dd {
	p := twoProd(x.hi, y.hi)
	return quickSum(p.hi, p.lo+(float64(x.hi*y.lo)+float64(x.lo*y.hi)))
}

func (x dd) div(y dd) dd {
	q1 := x.hi / y.hi
	r := x.add(y.mul(dd{hi: -q1}))
	q2 := r.hi / y.hi
	r = r.add(y.mul(dd{hi: -q2}))
	return quickSum(q1, q2).add(dd{hi: r.hi / y.hi})
}

// logPair is log(x) for a finite x > 0.
func logPair(x float64) dd {
	m, e := math.Frexp(x)
	if m < math.Sqrt2/2 {
		m *= 2
		e--
	}
	t := &logStep[int(m*steps+0.5)-logFirst]
	p := twoProd(m, t.inv)
	r := quickSum(p.hi-1, p.lo)

	// log(1+r) = r - r^2/2 + r^3(1/3 - r/4 + ...)
	z := r.hi
	tail := 1.0 / 10
	for k := 9.0; k >= 3; k-- {
		tail = 1/k - float64(z*tail)
	}
	sq := twoProd(z, z)
	tail = float64(tail*z)*sq.hi - float64(z*r.lo) - sq.lo/2
	v := twoSum(z, -sq.hi/2)
	v = quickSum(v.hi, v.lo+(tail+r.lo))
	if t.inv != 1 {
		v = t.log.add(v)
	}
	if e != 0 {
		v = ln2.mul(dd{hi: float64(e)}).add(v)
	}
	return v
}

// expRound is exp(x), rounded once.
func expRound(x dd) float64 {
	switch {
	case x.hi > 710:
		return math.Inf(1)
	case x.hi < -746:
		return 0
	}
	return scale(expPair(x))
}

// expPair is exp(x) as v*2^e, for |x| < 1000.
func expPair(x dd) (v dd, e int) {
	n := math.RoundToEven(x.hi * (steps * math.Log2E))
	p := twoProd(n, ln2.hi/steps)
	r := twoSum(x.hi-p.hi, x.lo-p.lo-float64(n*(ln2.lo/steps)))

	// exp(r) - 1 = r + r^2/2 + r^3(1/6 + r/24 + ...)
	z := r.hi
	tail := 1.0 / 5040
	for _, c := range [...]float64{1.0 / 720, 1.0 / 120, 1.0 / 24, 1.0 / 6} {
		tail = c + float64(z*tail)
	}
	sq := twoProd(z, z)
	tail = float64(tail*z)*sq.hi + float64(z*r.lo) + sq.lo/2
	v = twoSum(z, sq.hi/2)
	v = quickSum(v.hi, v.lo+(tail+r.lo))

	i := int(n)
	t := expStep[i&(steps-1)]
	return t.add(t.mul(v)), i >> 7
}

// scale returns v*2^e. Rounding v to a float64 and then to the fewer bits of
// a subnormal could go wrong at a tie, so those round once, by adding a number
// whose last place is the smallest subnormal.
func scale(v dd, e int) float64 {
	if math.Ldexp(v.hi, e) >= 0x1p-1022 {
		return math.Ldexp(v.hi, e)
	}
	big := math.Ldexp(1, 52-1074-e)
	s := quickSum(big, v.hi)
	return math.Ldexp(s.hi+(s.lo+v.lo)-big, e)
}

// invalid is what an operation with no answer gives: x86 sets the sign of
// the NaN it makes up, and replies show it ("-nan").
var invalid = math.Copysign(math.NaN(), -1)

func finitePositive(x float64) bool { return x > 0 && x <= math.MaxFloat64 }

// Exp returns e**x.
func Exp(x float64) float64 {
	if x != x {
		return x
	}
	return expRound(dd{hi: x})
}

// logEdge is the logarithm, to any base, of what is not finite and positive.
func logEdge(x float64) float64 {
	switch {
	case x == 0:
		return math.Inf(-1)
	case x < 0:
		return invalid
	}
	return x
}

// Log returns the natural logarithm of x.
func Log(x float64) float64 {
	if !finitePositive(x) {
		return logEdge(x)
	}
	return logPair(x).hi
}

// Log2 returns the binary logarithm of x, exact for powers of two.
func Log2(x float64) float64 {
	if !finitePositive(x) {
		return logEdge(x)
	}
	if m, e := math.Frexp(x); m == 0.5 {
		return float64(e - 1)
	}
	return logPair(x).mul(invLn2).hi
}

// Pow returns x**y, with C99's results for zeros, infinities and NaNs. An odd
// power of a NaN is positive and any other keeps its sign, as Redis replies.
func Pow(x, y float64) float64 {
	switch {
	case x == 1 || y == 0:
		return 1
	case x != x:
		if math.Mod(y, 2) != 0 && y == math.Trunc(y) {
			return math.Abs(x)
		}
		return x
	case y != y:
		return y
	}
	ax := math.Abs(x)
	if !finitePositive(ax) || math.IsInf(y, 0) {
		return math.Pow(x, y)
	}
	negative := false
	if x < 0 {
		if y != math.Trunc(y) {
			return invalid
		}
		negative = math.Mod(y, 2) != 0
	}
	l := logPair(ax)
	var v float64
	switch p := l.hi * y; {
	case p > 710:
		v = math.Inf(1)
	case p < -746:
		v = 0
	default:
		v = expRound(l.mul(dd{hi: y}))
	}
	if negative {
		return -v
	}
	return v
}
