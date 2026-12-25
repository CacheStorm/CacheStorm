package command

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// parseDecimalFloat reads a decimal number, "inf", "infinity" or "nan" in
// any case. A number past the range of a double is an infinity.
func parseDecimalFloat(s string) (float64, bool) {
	if strings.ContainsAny(s, "xX_") {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil || errors.Is(err, strconv.ErrRange)
}

// decodeBase64 reads padded base64 without line breaks.
func decodeBase64(s string) ([]byte, bool) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	return b, err == nil
}

// parseUUID reads 32 hex digits, or the form with hyphens, which may stand
// in braces or after "urn:uuid:".
func parseUUID(s string) ([]byte, bool) {
	if len(s) != 32 {
		if inner, ok := strings.CutPrefix(s, "urn:uuid:"); ok {
			s = inner
		} else if len(s) == 38 && s[0] == '{' && s[37] == '}' {
			s = s[1:37]
		}
		if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return nil, false
		}
		s = s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	}
	b, err := hex.DecodeString(s)
	return b, err == nil
}

// parseBSONDate reads an RFC 3339 time as milliseconds since 1970. The T
// and Z may be in lower case, and a space may stand for the T.
func parseBSONDate(s string) (int64, bool) {
	s = strings.ToUpper(s)
	if len(s) > 10 && s[10] == ' ' {
		s = s[:10] + "T" + s[11:]
	}
	var t time.Time
	if strings.Contains(s, ",") || t.UnmarshalText([]byte(s)) != nil {
		return 0, false
	}
	return t.UnixMilli(), true
}

// decimal128 is an IEEE 754 decimal: digits (without leading zeros, "0" for
// zero) times ten to the exp, or the name of a value that is not finite.
type decimal128 struct {
	neg    bool
	digits string
	exp    int
	name   string
}

const (
	decimalDigits = 34
	decimalMinExp = -6176
	decimalMaxExp = 6111
)

// decimalFromBits decodes the little-endian binary integer encoding.
func decimalFromBits(v []byte) decimal128 {
	lo, hi := binary.LittleEndian.Uint64(v), binary.LittleEndian.Uint64(v[8:])
	d := decimal128{neg: hi>>63 == 1, digits: "0"}
	// The five bits after the sign tell the special values apart.
	switch kind := hi >> 58 & 0x1f; {
	case kind == 0x1f:
		return decimal128{name: "NaN"}
	case kind == 0x1e:
		d.name = "Infinity"
	case kind >= 0x18:
		// This form only holds coefficients past 34 digits, which count
		// as zero.
		d.exp = int(hi>>47&0x3fff) + decimalMinExp
	default:
		d.exp = int(hi>>49&0x3fff) + decimalMinExp
		n := new(big.Int).SetUint64(hi & (1<<49 - 1))
		n.Lsh(n, 64).Or(n, new(big.Int).SetUint64(lo))
		if s := n.String(); len(s) <= decimalDigits {
			d.digits = s
		}
	}
	return d
}

// parseDecimal128 reads a decimal number exactly: one that would have to be
// rounded, or that is out of range, is refused.
func parseDecimal128(s string) (decimal128, bool) {
	var d decimal128
	if s != "" && (s[0] == '-' || s[0] == '+') {
		d.neg = s[0] == '-'
		s = s[1:]
	}
	switch strings.ToLower(s) {
	case "inf", "infinity":
		d.name = "Infinity"
		return d, true
	case "nan":
		return decimal128{name: "NaN"}, true
	}
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		exp, err := strconv.ParseInt(s[i+1:], 10, 31)
		if err != nil {
			return d, false
		}
		d.exp = int(exp)
		s = s[:i]
	}
	whole, frac, _ := strings.Cut(s, ".")
	all := whole + frac
	if all == "" || strings.Trim(all, "0123456789") != "" {
		return d, false
	}
	d.exp -= len(frac)
	d.digits = strings.TrimLeft(all, "0")
	if d.digits == "" {
		d.digits = "0"
		d.exp = min(max(d.exp, decimalMinExp), decimalMaxExp)
		return d, true
	}
	// Trailing zeros move between the digits and the exponent to make
	// both fit.
	if drop := max(len(d.digits)-decimalDigits, decimalMinExp-d.exp); drop > 0 {
		if drop >= len(d.digits) || strings.Trim(d.digits[len(d.digits)-drop:], "0") != "" {
			return d, false
		}
		d.digits = d.digits[:len(d.digits)-drop]
		d.exp += drop
	}
	if add := d.exp - decimalMaxExp; add > 0 {
		if add > decimalDigits-len(d.digits) {
			return d, false
		}
		d.digits += strings.Repeat("0", add)
		d.exp = decimalMaxExp
	}
	return d, true
}

// String writes plain notation while the exponent is not positive and at
// most five zeros follow the point, and scientific notation otherwise.
func (d decimal128) String() string {
	sign := ""
	if d.neg {
		sign = "-"
	}
	if d.name != "" {
		return sign + d.name
	}
	point := len(d.digits) + d.exp // digits in front of the decimal point
	switch {
	case d.exp > 0 || point < -5:
		s := sign + d.digits[:1]
		if len(d.digits) > 1 {
			s += "." + d.digits[1:]
		}
		e := strconv.Itoa(point - 1)
		if point > 0 {
			e = "+" + e
		}
		return s + "E" + e
	case d.exp == 0:
		return sign + d.digits
	case point > 0:
		return sign + d.digits[:point] + "." + d.digits[point:]
	}
	return sign + "0." + strings.Repeat("0", -point) + d.digits
}
