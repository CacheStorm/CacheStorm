package cmath

import (
	"math"
	"math/big"
	"math/rand/v2"
	"testing"
)

const prec = 240

func bf(x float64) *big.Float { return new(big.Float).SetPrec(prec).SetFloat64(x) }

func bigExp(x *big.Float) *big.Float {
	r := new(big.Float).SetPrec(prec).SetMantExp(x, -20)
	sum := bf(1)
	for k := 40; k > 0; k-- {
		sum.Mul(sum, r)
		sum.Quo(sum, bf(float64(k)))
		sum.Add(sum, bf(1))
	}
	for range 20 {
		sum.Mul(sum, sum)
	}
	return sum
}

// bigLog improves a first guess with y += 2(x-e^y)/(x+e^y), which triples the
// correct digits each time.
func bigLog(x float64) *big.Float {
	m, e := math.Frexp(x) // math.Log is wrong for subnormals on amd64
	y := bf(math.Log(m) + float64(e)*math.Ln2)
	if x == 1 {
		return y
	}
	for range 3 {
		e := bigExp(y)
		num := new(big.Float).SetPrec(prec).Sub(bf(x), e)
		den := new(big.Float).SetPrec(prec).Add(bf(x), e)
		num.Quo(num, den)
		y.Add(y, num.Add(num, num))
	}
	return y
}

// ulps is the distance from got to want in units of got's last place.
func ulps(got float64, want *big.Float) float64 {
	d := new(big.Float).SetPrec(prec).Sub(want, bf(got))
	u := math.Nextafter(math.Abs(got), math.Inf(1)) - math.Abs(got)
	f, _ := d.Quo(d, bf(u)).Float64()
	return math.Abs(f)
}

func TestWithinHalfAnUlp(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	bln2 := bigLog(2)
	worst := map[string]float64{}
	check := func(name string, got float64, want *big.Float, args ...float64) {
		t.Helper()
		u := ulps(got, want)
		worst[name] = max(worst[name], u)
		if u > 0.501 {
			t.Errorf("%s%v = %v, off by %.4f ulp", name, args, got, u)
		}
	}
	mul := func(a, b *big.Float) *big.Float { return new(big.Float).SetPrec(prec).Mul(a, b) }
	for range 4000 {
		x := (r.Float64() - 0.5) * 1480
		if x > 709.7 {
			x = 709.7
		}
		check("exp", Exp(x), bigExp(bf(x)), x)
		x = math.Ldexp(r.Float64()-0.5, -r.IntN(60))
		check("exp", Exp(x), bigExp(bf(x)), x)

		x = -708 - 37*r.Float64()
		check("exp subnormal", Exp(x), bigExp(bf(x)), x)

		x = math.Ldexp(1+r.Float64(), r.IntN(2000)-1000)
		if r.IntN(2) == 0 {
			x = 1 + math.Ldexp(r.Float64()-0.5, -r.IntN(50))
		}
		if x == 1 {
			continue
		}
		l := bigLog(x)
		check("log", Log(x), l, x)
		check("log2", Log2(x), new(big.Float).SetPrec(prec).Quo(l, bln2), x)

		y := (r.Float64() - 0.5) * 60
		if lf, _ := l.Float64(); math.Abs(lf*y) > 700 {
			y = 700 / lf * r.Float64()
		}
		check("pow", Pow(x, y), bigExp(mul(l, bf(y))), x, y)
	}
	x := math.MaxFloat64
	check("log", Log(x), bigLog(x), x)
	x = math.SmallestNonzeroFloat64
	check("log", Log(x), bigLog(x), x)
	t.Log(worst)
}

func TestConstants(t *testing.T) {
	l := bigLog(2)
	inv := new(big.Float).SetPrec(prec).Quo(bf(1), l)
	for _, c := range []struct {
		got  dd
		want *big.Float
	}{{ln2, l}, {invLn2, inv}} {
		hi, _ := c.want.Float64()
		lo, _ := new(big.Float).SetPrec(prec).Sub(c.want, bf(hi)).Float64()
		if c.got.hi != hi || c.got.lo != lo {
			t.Errorf("%x %x, want %x %x", c.got.hi, c.got.lo, hi, lo)
		}
	}
}

func TestExactResults(t *testing.T) {
	for e := -1074; e <= 1023; e++ {
		if got := Log2(math.Ldexp(1, e)); got != float64(e) {
			t.Fatalf("log2(2^%d) = %v", e, got)
		}
		if got := Pow(2, float64(e)); got != math.Ldexp(1, e) {
			t.Fatalf("2^%d = %v", e, got)
		}
	}
	for x := -40.0; x <= 40; x++ {
		p := 1.0
		for y := 0.0; y <= 9; y++ {
			if got := Pow(x, y); got != p {
				t.Fatalf("%v^%v = %v, want %v", x, y, got, p)
			}
			p *= x
		}
	}
	if Log(1) != 0 || Exp(0) != 1 || Pow(0.5, 1074) != math.SmallestNonzeroFloat64 {
		t.Fatal("exact results")
	}
}

func TestEdges(t *testing.T) {
	inf, nan, neg0 := math.Inf(1), math.NaN(), math.Copysign(0, -1)
	for _, c := range []struct{ got, want float64 }{
		{Exp(inf), inf}, {Exp(-inf), 0}, {Exp(710), inf}, {Exp(-746), 0}, {Exp(nan), nan},
		{Log(0), -inf}, {Log(neg0), -inf}, {Log(inf), inf}, {Log(-1), invalid}, {Log(nan), nan},
		{Log2(0), -inf}, {Log2(inf), inf}, {Log2(-inf), invalid},
		{Pow(1, nan), 1}, {Pow(nan, 0), 1}, {Pow(nan, 1), nan}, {Pow(invalid, 1), nan}, {Pow(invalid, 2), invalid}, {Pow(2, nan), nan},
		{Pow(-1, inf), 1}, {Pow(-2, 0.5), invalid}, {Pow(-2, 3), -8}, {Pow(-2, 1<<53), inf},
		{Pow(0, -1), inf}, {Pow(neg0, -1), -inf}, {Pow(neg0, 3), neg0}, {Pow(-inf, 3), -inf},
		{Pow(1e300, 2), inf}, {Pow(-1e300, 3), -inf}, {Pow(-1e-300, 3), neg0},
		{Pow(1.5, 1e300), inf}, {Pow(0.5, 1e300), 0}, {Pow(5e-324, 1e308), 0},
	} {
		if math.Signbit(c.got) != math.Signbit(c.want) || c.got != c.want && (c.got == c.got || c.want == c.want) {
			t.Errorf("got %v, want %v (sign %v, %v)", c.got, c.want, math.Signbit(c.got), math.Signbit(c.want))
		}
	}
}
