// Package fpconv writes doubles as the replies of Redis do.
//
// Redis takes the digits from Grisu2, an algorithm by Florian Loitsch
// ("Printing Floating-Point Numbers Quickly and Accurately with Integers",
// PLDI 2010). It reads back as the same double but is not always the
// shortest that does: a few values in ten thousand get a digit more than
// strconv gives them, so its arithmetic has to be followed. This package is
// written from the paper; its powers of ten are computed when it is loaded.
package fpconv

import (
	"math"
	"math/big"
	"math/bits"
	"strconv"
)

// scaled is the number f * 2^e.
type scaled struct {
	f uint64
	e int
}

func (x scaled) normalized() scaled {
	n := bits.LeadingZeros64(x.f)
	return scaled{x.f << n, x.e - n}
}

// times is the product, rounded to 64 bits.
func (x scaled) times(y scaled) scaled {
	hi, lo := bits.Mul64(x.f, y.f)
	return scaled{hi + lo>>63, x.e + y.e + 64}
}

const (
	// The product of a number and its power of ten has an exponent in this
	// range: its integral part then fits in 32 bits, and a digit more in
	// 64.
	minExponent, maxExponent = -60, -32

	firstPower, powerStep, powerCount = -348, 8, 87
)

// powers are 10^firstPower and every powerStep-th power after it, to 64 bits.
var powers = func() (t [powerCount]scaled) {
	for i := range t {
		t[i] = powerOfTen(firstPower + i*powerStep)
	}
	return t
}()

func powerOfTen(k int) scaled {
	// Of a quotient, 64 bits more than the divisor has are enough.
	const spare = 1300
	n := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(max(k, -k))), nil)
	e := 0
	if k < 0 {
		n.Quo(new(big.Int).Lsh(big.NewInt(1), spare), n)
		e = -spare
	}
	if drop := n.BitLen() - 64; drop > 0 {
		half := new(big.Int).Lsh(big.NewInt(1), uint(drop-1))
		n.Rsh(n.Add(n, half), uint(drop))
		e += drop
		if n.BitLen() > 64 {
			n.Rsh(n, 1)
			e++
		}
	}
	return scaled{n.Uint64(), e}.normalized()
}

// The exponents that a midpoint above a double has once it is normalized.
const lowestExponent, highestExponent = -1137, 960

// powerAt is for each of them, from the lowest, which of powers to use.
var powerAt = func() (t [highestExponent - lowestExponent + 1]uint8) {
	for i := range t {
		t[i] = uint8(powerFor(lowestExponent + i))
	}
	return t
}()

// powerFor is which of powers brings a number with the exponent e into range.
func powerFor(e int) int {
	// A step is 26.6 bits and the range 28, so few steps from the estimate
	// one fits.
	i := int(float64(minExponent-e-64-powers[0].e) / (powerStep * math.Log2(10)))
	i = min(max(i, 0), powerCount-1)
	for i > 0 && e+powers[i].e+64 > maxExponent {
		i--
	}
	for i < powerCount-1 && e+powers[i].e+64 < minExponent {
		i++
	}
	return i
}

// shortest appends to buf the digits of a positive finite double, which is
// those digits times 10^exp.
func shortest(buf []byte, v float64) (digits []byte, exp int) {
	const fractionBits = 52
	b := math.Float64bits(v)
	x := scaled{b & (1<<fractionBits - 1), int(b >> fractionBits)}
	if x.e == 0 {
		x.e = 1
	} else {
		x.f |= 1 << fractionBits
	}
	x.e -= 1023 + fractionBits

	// Every number between the midpoints to the neighbours reads as v. The
	// neighbour below a power of two is half as far.
	above := scaled{2*x.f + 1, x.e - 1}.normalized()
	below := scaled{2*x.f - 1, x.e - 1}
	if x.f == 1<<fractionBits {
		below = scaled{4*x.f - 1, x.e - 2}
	}
	below = scaled{below.f << (below.e - above.e), above.e}

	i := int(powerAt[above.e-lowestExponent])
	ten, k := powers[i], firstPower+i*powerStep
	w, high, low := x.normalized().times(ten), above.times(ten), below.times(ten)
	// The products are off by up to one unit; stay inside.
	high.f--
	low.f++
	digits, dropped := cut(buf, high, high.f-low.f, high.f-w.f)
	return digits, dropped - k
}

// cut appends the digits of high up to the first place where what is left
// out is within slack, then lowers the last one while that comes closer to
// the number that is off below high. The digits are to be multiplied by
// 10^dropped.
func cut(buf []byte, high scaled, slack, off uint64) (digits []byte, dropped int) {
	point := uint(-high.e)
	whole, part := high.f>>point, high.f&(1<<point-1)

	start := len(buf)
	buf = strconv.AppendUint(buf, whole, 10)
	unit := uint64(1) << point
	if part <= slack {
		if at, dropped, ok := cutWhole(buf[start:], whole, part, slack, off, point); ok {
			return buf[:start+at], dropped
		}
	}
	for {
		part, slack, off = part*10, slack*10, off*10
		buf = append(buf, '0'+byte(part>>point))
		part &= unit - 1
		dropped--
		if part < slack {
			nearer(&buf[len(buf)-1], part, slack, off, unit)
			return buf, dropped
		}
	}
}

// cutWhole is cut for the digits of the integral part: how many of them are
// kept, when fewer than all or all without a fraction do.
func cutWhole(digits []byte, whole, part, slack, off uint64, point uint) (keep, dropped int, ok bool) {
	places, scale := len(digits), uint64(1)
	for range places - 1 {
		scale *= 10
	}
	for keep < places {
		whole %= scale
		keep++
		if rest := whole<<point + part; rest <= slack {
			nearer(&digits[keep-1], rest, slack, off, scale<<point)
			return keep, places - keep, true
		}
		scale /= 10
	}
	return 0, 0, false
}

// nearer lowers a last digit worth unit, with rest left out after it, as
// long as the result stays within slack and comes closer to off.
func nearer(digit *byte, rest, slack, off, unit uint64) {
	for rest < off && slack-rest >= unit && (rest+unit < off || off-rest > rest+unit-off) {
		*digit--
		rest += unit
	}
}

// Dtoa writes a double as Redis writes a score: in full with up to seven
// zeros after the digits, with up to six decimals, or with more when the
// number is at least 0.001 and below 10000; with an exponent otherwise.
func Dtoa(f float64) string {
	var space [40]byte
	return string(AppendDtoa(space[:0], f))
}

// AppendDtoa appends what Dtoa returns.
func AppendDtoa(out []byte, f float64) []byte {
	if math.Signbit(f) {
		out = append(out, '-')
		f = -f
	}
	switch {
	case f == 0:
		return append(out, '0')
	case math.IsInf(f, 0):
		return append(out, "inf"...)
	case math.IsNaN(f):
		return append(out, "nan"...)
	}
	var room [24]byte
	digits, exp := shortest(room[:0], f)
	n := len(digits)
	switch leading := n + exp - 1; {
	case exp >= 0 && exp <= 7:
		out = append(out, digits...)
		for range exp {
			out = append(out, '0')
		}
	case exp < 0 && (exp >= -6 || leading > -4 && leading < 4):
		if leading >= 0 {
			out = append(out, digits[:leading+1]...)
			out = append(out, '.')
			out = append(out, digits[leading+1:]...)
			break
		}
		out = append(out, "0."...)
		for range -leading - 1 {
			out = append(out, '0')
		}
		out = append(out, digits...)
	default:
		out = append(out, digits[0])
		if n > 1 {
			out = append(out, '.')
			out = append(out, digits[1:]...)
		}
		out = append(out, 'e')
		if leading > 0 {
			out = append(out, '+')
		}
		out = strconv.AppendInt(out, int64(leading), 10)
	}
	return out
}

// D2string writes a double as the double replies of Redis do: as Dtoa, but a
// whole number up to 2^62 in full, and NaN without a sign.
func D2string(f float64) string {
	var space [40]byte
	return string(AppendD2string(space[:0], f))
}

// AppendD2string appends what D2string returns.
func AppendD2string(out []byte, f float64) []byte {
	const limit = 1 << 62
	if math.IsNaN(f) {
		return append(out, "nan"...)
	}
	if f == math.Trunc(f) && f >= -limit && f <= limit && (f != 0 || !math.Signbit(f)) {
		return strconv.AppendInt(out, int64(f), 10)
	}
	return AppendDtoa(out, f)
}
