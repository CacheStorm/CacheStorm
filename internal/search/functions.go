package search

import (
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/cmath"
	"github.com/cachestorm/cachestorm/internal/store"
)

// function is one an expression can call.
type function struct {
	least, most int
	run         func(ev *evaluation, args []cell) (cell, answer)
	// lazy functions evaluate their arguments themselves, instead of run.
	lazy func(ev *evaluation, args []formula) (cell, answer)
}

var functions map[string]*function

func init() {
	on := func(least, most int, run func(*evaluation, []cell) (cell, answer)) *function {
		return &function{least: least, most: most, run: run}
	}
	functions = map[string]*function{
		"lower":         on(1, 1, changeBytes('A', 'Z')),
		"upper":         on(1, 1, changeBytes('a', 'z')),
		"substr":        on(3, 3, substring),
		"to_number":     on(1, 1, toNumber),
		"to_str":        on(1, 1, toText),
		"format":        on(1, math.MaxUint16, format),
		"split":         on(1, 3, split),
		"startswith":    on(2, 2, hasPrefix),
		"contains":      on(2, 2, contains),
		"strlen":        on(1, 1, textLength),
		"log":           on(1, 1, ofNumber(cmath.Log)),
		"log2":          on(1, 1, ofNumber(cmath.Log2)),
		"exp":           on(1, 1, ofNumber(cmath.Exp)),
		"ceil":          on(1, 1, ofNumber(math.Ceil)),
		"floor":         on(1, 1, ofNumber(math.Floor)),
		"abs":           on(1, 1, magnitude),
		"sqrt":          on(1, 1, ofNumber(math.Sqrt)),
		"geodistance":   on(2, 4, geoDistance),
		"matched_terms": on(0, 1, matchedTerms),
		"exists":        {least: 1, most: 1, lazy: exists},
		"case":          {least: 3, most: 3, lazy: choose},
		"timefmt":       on(1, 2, formatTime),
		"parsetime":     on(2, 2, parseTime),
		"minute":        on(1, 1, startOfMinute),
	}
	for name, read := range datePart {
		functions[name] = on(1, 1, ofTime(read))
	}
}

func (c *call) value(ev *evaluation) (cell, answer) {
	if c.fn.lazy != nil {
		return c.fn.lazy(ev, c.args)
	}
	args := make([]cell, len(c.args))
	for i, f := range c.args {
		var a answer
		if args[i], a = f.value(ev); a != found {
			return cell{}, broken
		}
	}
	return c.fn.run(ev, args)
}

// kind numbers c's type in error messages. A string of the expression's own
// has another number than one the row holds.
func (c cell) kind() int {
	switch {
	case c.pair():
		return 7
	case c.isArr:
		return 5
	case c.null:
		return 3
	case c.num:
		return 1
	case c.lit:
		return 2
	}
	return 4
}

func (ev *evaluation) wrongType(name string, i int, c cell, check string) (cell, answer) {
	return ev.fail("SEARCH_PARSE_ARGS ", "Invalid type ("+strconv.Itoa(c.kind())+") for argument "+strconv.Itoa(i)+
		" in function '"+name+"'. "+check+" was false.")
}

// texts fails unless the arguments from from on are strings.
func (ev *evaluation) texts(name string, args []cell, from int) (cell, answer) {
	for i, c := range args[from:] {
		if !c.isText() {
			return ev.wrongType(name, from+i, c, "VALIDATE_ARG__STRING(v, 0)")
		}
	}
	return cell{}, found
}

// exists tells whether its argument has a value. A property the row lacks is
// no error to it, and it forgives the errors before it with that one.
func exists(ev *evaluation, args []formula) (cell, answer) {
	_, a := args[0].value(ev)
	switch a {
	case broken:
		return cell{}, broken
	case absent:
		ev.state.clear()
	}
	return boolCell(a == found), found
}

// choose is case(condition, then, else).
func choose(ev *evaluation, args []formula) (cell, answer) {
	c, a := args[0].value(ev)
	if a != found {
		return cell{}, broken
	}
	if c.holds() {
		return args[1].value(ev)
	}
	return args[2].value(ev)
}

// changeBytes changes the case of the ASCII letters between first and last.
func changeBytes(first, last byte) func(*evaluation, []cell) (cell, answer) {
	return func(_ *evaluation, args []cell) (cell, answer) {
		c := args[0].plain()
		if !c.isText() {
			return nullCell, found
		}
		b := []byte(c.text())
		for i := range b {
			if b[i] >= first && b[i] <= last {
				b[i] ^= 0x20
			}
		}
		return textCell(string(b)), found
	}
}

// whole returns f without its fraction. What an int32 does not hold becomes
// the least one, as on amd64 processors.
func whole(f float64) int {
	if !(f > math.MinInt32-1 && f < math.MaxInt32+1) {
		return math.MinInt32
	}
	return int(f)
}

// substring is substr(text, from, count). A negative from counts from the
// end, a negative count leaves that many bytes out at the end. Past either end
// there is no text.
func substring(ev *evaluation, args []cell) (cell, answer) {
	for i, c := range args[1:] {
		if !c.isNumber() {
			return ev.wrongType("substr", i+1, c, "VALIDATE_ARG__TYPE(v, RSValueType_Number)")
		}
	}
	c := args[0].plain()
	if !c.isText() {
		return ev.fail("SEARCH_PARSE_ARGS ", "Invalid type for substr. Expected string")
	}
	size := len(c.text())
	from, count := whole(args[1].f), whole(args[2].f)
	if from < 0 {
		from += size
	}
	if from < 0 || from > size {
		return textCell(""), found
	}
	end := from + count
	if count < 0 {
		end = size + count
	}
	return textCell(c.text()[from:max(from, min(end, size))]), found
}

func toNumber(ev *evaluation, args []cell) (cell, answer) {
	if f, ok := args[0].asNumber(); ok {
		return numberCell(f), found
	}
	text := "(null)"
	if c := args[0].plain(); c.isText() {
		text = CString(c.text())
	}
	return ev.fail("SEARCH_PARSE_ARGS ", "to_number: cannot convert string '"+text+"'")
}

func toText(_ *evaluation, args []cell) (cell, answer) {
	c := args[0].plain()
	if c.null || c.isArr {
		return textCell(""), found
	}
	if c.num {
		return textCell(c.text()), found
	}
	return c, found
}

// format puts the arguments in the place of each %s of the first.
func format(ev *evaluation, args []cell) (cell, answer) {
	if c, a := ev.texts("format", args[:1], 0); a != found {
		return c, a
	}
	text, args := args[0].text(), args[1:]
	var out strings.Builder
	for {
		before, after, more := strings.Cut(text, "%")
		out.WriteString(before)
		switch {
		case !more:
			return textCell(out.String()), found
		case after == "":
			return ev.fail("SEARCH_PARSE_ARGS ", "Bad format string!")
		case after[0] == '%':
			out.WriteByte('%')
		case len(args) == 0:
			return ev.fail("SEARCH_PARSE_ARGS ", "Not enough arguments for format")
		case after[0] != 's':
			return ev.fail("SEARCH_PARSE_ARGS ", "Unknown format specifier passed")
		default:
			switch c := args[0].plain(); {
			case c.null:
				out.WriteString("(null)")
			case !c.isArr:
				out.WriteString(c.text())
			}
			args = args[1:]
		}
		text = after[1:]
	}
}

// split cuts a text at any byte of the second argument, a comma unless given,
// and takes the bytes of the third off both ends of every piece, spaces unless
// given. Pieces without anything left are dropped.
func split(ev *evaluation, args []cell) (cell, answer) {
	if c, a := ev.texts("split", args, 0); a != found {
		return c, a
	}
	at, trim := ",", " "
	if len(args) > 1 {
		at = CString(args[1].text())
	}
	if len(args) > 2 {
		trim = CString(args[2].text())
	}
	in := func(set string) func(byte) bool {
		return func(b byte) bool { return strings.IndexByte(set, b) >= 0 }
	}
	cuts, trims := in(at), in(trim)
	items := []cell{}
	text := args[0].text()
	for from, i := 0, 0; i <= len(text); i++ {
		if i < len(text) && !cuts(text[i]) {
			continue
		}
		first, last := from, i
		for first < last && trims(text[first]) {
			first++
		}
		for last > first && trims(text[last-1]) {
			last--
		}
		if first < last {
			items = append(items, textCell(text[first:last]))
		}
		from = i + 1
	}
	return listCell(items), found
}

func hasPrefix(ev *evaluation, args []cell) (cell, answer) {
	if c, a := ev.texts("startswith", args, 0); a != found {
		return c, a
	}
	return boolCell(strings.HasPrefix(CString(args[0].text()), CString(args[1].text()))), found
}

// contains counts the places the second text is found in the first, which may
// overlap.
func contains(ev *evaluation, args []cell) (cell, answer) {
	if c, a := ev.texts("contains", args, 0); a != found {
		return c, a
	}
	text, part := CString(args[0].text()), CString(args[1].text())
	n := 0
	for i := range len(text) + 1 {
		if strings.HasPrefix(text[i:], part) {
			n++
		}
	}
	return numberCell(float64(n)), found
}

func textLength(ev *evaluation, args []cell) (cell, answer) {
	if c, a := ev.texts("strlen", args, 0); a != found {
		return c, a
	}
	return numberCell(float64(len(args[0].text()))), found
}

// noNumber is the NaN C calls NAN; Go's has other bits, which grouping would
// tell apart.
var noNumber = math.Float64frombits(0x7ff8000000000000)

// ofNumber is a function of a number, NaN for what is none.
func ofNumber(f func(float64) float64) func(*evaluation, []cell) (cell, answer) {
	return func(_ *evaluation, args []cell) (cell, answer) {
		x, ok := args[0].asNumber()
		if !ok {
			return numberCell(noNumber), found
		}
		return numberCell(settle(f(x), x)), found
	}
}

// magnitude is a number without its sign, which a NaN has too.
func magnitude(_ *evaluation, args []cell) (cell, answer) {
	x, ok := args[0].asNumber()
	if !ok {
		x = noNumber
	}
	return numberCell(math.Abs(x)), found
}

// geoDistance is how many meters lie between two points, to the centimeter. A
// point is a "longitude,latitude" text or the number a GEO field files it
// under; with more than two arguments it may be two numbers.
func geoDistance(ev *evaluation, args []cell) (cell, answer) {
	unknown := numberCell(noNumber)
	var points [2]store.GeoPoint
	for i := range points {
		_, isNumber := args[0].asNumber()
		if len(args) == 4-2*i || len(args) == 3 && isNumber {
			lon, okLon := args[0].asNumber()
			lat, okLat := args[1].asNumber()
			if !okLon || !okLat {
				return unknown, found
			}
			points[i], args = store.GeoPoint{Lon: lon, Lat: lat}, args[2:]
			continue
		}
		switch c := args[0]; {
		case c.isText():
			lon, lat, err := readPoint(c.text())
			if err != nil {
				// Redis goes on, so an exists() can still forgive it.
				ev.fail("SEARCH_PARSE_ARGS ", err.Error())
				return unknown, found
			}
			points[i] = store.GeoPoint{Lon: lon, Lat: lat}
		case c.isNumber():
			points[i] = geoFiled(math.Trunc(max(0, min(1<<(2*geoGridLevel)-1, c.f))))
		default:
			return unknown, found
		}
		args = args[1:]
	}
	d := store.GeoDistanceMeters(points[0], points[1])
	return numberCell(settle(math.Round(d*100)/100, noNumber)), found
}

const maxMatchedTerms = 100

// matchedTerms lists the terms of the query the row's document has, at most as
// many as the argument says.
func matchedTerms(ev *evaluation, args []cell) (cell, answer) {
	if len(ev.row.terms) == 0 {
		return nullCell, found
	}
	most := maxMatchedTerms
	if len(args) > 0 {
		if f, ok := args[0].asNumber(); ok && f >= 1 && f <= maxMatchedTerms {
			most = int(f)
		}
	}
	terms := ev.row.terms[:min(most, len(ev.row.terms))]
	items := make([]cell, len(terms))
	for i, t := range terms {
		items[i] = textCell(t)
	}
	return listCell(items), found
}

// readNumber reads a whole string as a number.
func readNumber(s string) (float64, bool) {
	f, err := readFloat(s)
	return f, err == ""
}
