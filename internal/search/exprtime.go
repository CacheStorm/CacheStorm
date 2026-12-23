package search

import (
	"math"
	"strconv"
	"strings"
	"time"
)

const daySeconds = 24 * 60 * 60

// calendar is a moment as a calendar shows it, in UTC. The fields may lie
// outside their ranges: second 60, or day 0 for the last of the month before.
type calendar struct {
	year, month, day, hour, minute, second int
}

func (c calendar) time() time.Time {
	return time.Date(c.year, time.Month(c.month), c.day, c.hour, c.minute, c.second, 0, time.UTC)
}

// yearStart is when a year starts, in seconds since 1970. As in Redis every
// fourth year is a leap year, so it is late from 2101 on.
func yearStart(year int) int {
	return ((year-1970)*365 + (year-1969)/4) * daySeconds
}

func dayStart(t time.Time) int { return yearStart(t.Year()) + (t.YearDay()-1)*daySeconds }

// datePart holds the functions that read a part of a time.
var datePart = map[string]func(t time.Time) int{
	"hour":        func(t time.Time) int { return dayStart(t) + t.Hour()*3600 },
	"day":         dayStart,
	"month":       func(t time.Time) int { return yearStart(t.Year()) + (t.YearDay()-t.Day())*daySeconds },
	"year":        func(t time.Time) int { return t.Year() },
	"dayofweek":   func(t time.Time) int { return int(t.Weekday()) },
	"dayofmonth":  func(t time.Time) int { return t.Day() },
	"dayofyear":   func(t time.Time) int { return t.YearDay() - 1 },
	"monthofyear": func(t time.Time) int { return int(t.Month()) - 1 },
}

// timeOf reads a value as seconds since 1970. A time in a year that no int32
// counts from 1900 is none.
func timeOf(c cell) (time.Time, bool) {
	f, ok := c.asNumber()
	if !ok || !(math.Abs(f) < 1<<56) {
		return time.Time{}, false
	}
	t := time.Unix(int64(f), 0).UTC()
	return t, t.Year()-1900 >= math.MinInt32 && t.Year()-1900 <= math.MaxInt32
}

// startOfMinute rounds a time down to its minute. It is plain arithmetic, so
// unlike the other functions it takes any number that is not below 0.
func startOfMinute(_ *evaluation, args []cell) (cell, answer) {
	f, ok := args[0].asNumber()
	if !ok || f < 0 {
		return nullCell, found
	}
	return numberCell(settle(math.Trunc(f)-math.Mod(math.Trunc(f), 60), f)), found
}

// ofTime is a function of a time since 1970.
func ofTime(read func(time.Time) int) func(*evaluation, []cell) (cell, answer) {
	return func(_ *evaluation, args []cell) (cell, answer) {
		t, ok := timeOf(args[0])
		if f, _ := args[0].asNumber(); !ok || f < 0 {
			return nullCell, found
		}
		return numberCell(float64(read(t))), found
	}
}

// longestTime is the longest text timefmt makes.
const longestTime = 1023

func formatTime(ev *evaluation, args []cell) (cell, answer) {
	layout := "%FT%TZ"
	if len(args) > 1 {
		if c, a := ev.texts("time", args, 1); a != found {
			return c, a
		}
		layout = CString(args[1].v)
	}
	t, ok := timeOf(args[0])
	if !ok {
		return nullCell, found
	}
	out := strftime(layout, t)
	if out == "" || len(out) > longestTime {
		return nullCell, found
	}
	return textCell(out), found
}

func parseTime(ev *evaluation, args []cell) (cell, answer) {
	if c, a := ev.texts("parsetime", args, 0); a != found {
		return c, a
	}
	t, ok := strptime(CString(args[0].v), CString(args[1].v))
	if !ok {
		return nullCell, found
	}
	return numberCell(float64(t.Unix())), found
}

// timeShorthand holds the conversions that stand for a longer layout.
var timeShorthand = map[byte]string{
	'c': "%a %b %e %H:%M:%S %Y", 'D': "%m/%d/%y", 'F': "%Y-%m-%d", 'R': "%H:%M", 'r': "%I:%M:%S %p",
	'T': "%H:%M:%S", 'x': "%m/%d/%y", 'X': "%H:%M:%S",
}

// takes reports whether the E or O before a conversion means anything there.
func takes(modifier, c byte) bool {
	if modifier == 'E' {
		return strings.IndexByte("cCnpPrRstTuxXyYzZ%", c) >= 0
	}
	return strings.IndexByte("aAcDFxXY", c) < 0
}

// weekOf is the number of the week t is in, when weeks start on the given day
// and the first one starts with the year's first such day.
func weekOf(t time.Time, starts time.Weekday) int {
	return (t.YearDay() + 6 - int(t.Weekday()-starts+7)%7) / 7
}

// strftime writes a time as the C function does in the C locale. Between the %
// and the conversion a flag (_ or - or 0 to pad with spaces, nothing or zeros,
// ^ or # to change the case) and a width may stand. What is no conversion is
// written as it is.
func strftime(layout string, t time.Time) string {
	var out strings.Builder
	for {
		before, after, more := strings.Cut(layout, "%")
		out.WriteString(before)
		if !more {
			return out.String()
		}
		n := spec(&out, after, t)
		layout = after[n:]
	}
}

// spec writes the conversion s starts with, and returns how long it is.
func spec(out *strings.Builder, s string, t time.Time) int {
	n := 0
	var pad byte
	upper, swap := false, false
	for ; n < len(s) && strings.IndexByte("_-0^#", s[n]) >= 0; n++ {
		switch s[n] {
		case '^':
			upper = true
		case '#':
			swap = true
		default:
			pad = s[n]
		}
	}
	width := 0
	for ; n < len(s) && isDigit(s[n]); n++ {
		width = min(width*10+int(s[n]-'0'), longestTime+1)
	}
	var modifier, c byte
	if n < len(s) && (s[n] == 'E' || s[n] == 'O') {
		modifier = s[n]
		n++
	}
	if n < len(s) {
		c = s[n]
		n++
	}
	c2 := conversion(c, t)
	if c2 == nil || modifier != 0 && !takes(modifier, c) {
		c, c2 = 0, &converted{text: "%" + s[:n]}
	}
	text, least, fill := c2.text, c2.least, c2.fill
	switch {
	case swap && (c == 'p' || c == 'Z'):
		text = strings.ToLower(text)
	case upper && c != 'P' && c != 'c', swap && c != 0 && strings.IndexByte("aAbBh", c) >= 0:
		text = strings.ToUpper(text)
	case c == 'c':
		width = 0
		if upper {
			text = strings.ToUpper(text)
		}
	}
	if fill == 0 {
		fill = ' '
	}
	switch pad {
	case '0':
		fill = '0'
	case '_':
		fill = ' '
	case '-':
		least, fill = 0, ' '
	}
	sign := ""
	if c == 'z' {
		// The sign takes the width by itself, and so does the number.
		blank := byte(' ')
		if pad == '0' {
			blank = '0'
		}
		out.WriteString(strings.Repeat(string(blank), max(0, width-1)))
		out.WriteByte('+')
	} else if fill == '0' && c2.number && text[0] == '-' {
		sign, text = "-", text[1:]
		width--
	}
	gap := strings.Repeat(string(fill), max(0, max(width, least)-len(text)))
	out.WriteString(sign + gap + text)
	return n
}

// converted is what a conversion writes: the least characters of it, and what
// fills them up, a space unless given.
type converted struct {
	text   string
	least  int
	fill   byte
	number bool
}

// conversion returns nil for what is no conversion.
func conversion(c byte, t time.Time) *converted {
	number := func(n, least int, fill byte) *converted {
		return &converted{strconv.Itoa(n), least, fill, true}
	}
	text := func(s string) *converted { return &converted{text: s} }
	year, century := t.Year(), int(math.Floor(float64(t.Year())/100))
	isoYear, isoWeek := t.ISOWeek()
	half := (t.Hour()+11)%12 + 1
	switch c {
	case 'a':
		return text(t.Weekday().String()[:3])
	case 'A':
		return text(t.Weekday().String())
	case 'b', 'h':
		return text(t.Month().String()[:3])
	case 'B':
		return text(t.Month().String())
	case 'C':
		return number(century, 2, '0')
	case 'd':
		return number(t.Day(), 2, '0')
	case 'e':
		return number(t.Day(), 2, ' ')
	case 'g':
		return number((isoYear%100+100)%100, 2, '0')
	case 'G':
		return number(isoYear, 1, '0')
	case 'H':
		return number(t.Hour(), 2, '0')
	case 'I':
		return number(half, 2, '0')
	case 'j':
		return number(t.YearDay(), 3, '0')
	case 'k':
		return number(t.Hour(), 2, ' ')
	case 'l':
		return number(half, 2, ' ')
	case 'm':
		return number(int(t.Month()), 2, '0')
	case 'M':
		return number(t.Minute(), 2, '0')
	case 'n':
		return text("\n")
	case 'p', 'P':
		s := "AM"
		if t.Hour() >= 12 {
			s = "PM"
		}
		if c == 'P' {
			s = strings.ToLower(s)
		}
		return text(s)
	case 's':
		return number(int(t.Unix()), 1, ' ')
	case 'S':
		return number(t.Second(), 2, '0')
	case 't':
		return text("\t")
	case 'u':
		return number(int(t.Weekday()+6)%7+1, 1, '0')
	case 'U':
		return number(weekOf(t, time.Sunday), 2, '0')
	case 'V':
		return number(isoWeek, 2, '0')
	case 'w':
		return number(int(t.Weekday()), 1, '0')
	case 'W':
		return number(weekOf(t, time.Monday), 2, '0')
	case 'y':
		return number(year-century*100, 2, '0')
	case 'Y':
		return number(year, 1, '0')
	case 'z':
		return number(0, 4, '0')
	case 'Z':
		return text("GMT")
	case '%':
		return text("%")
	}
	if long, ok := timeShorthand[c]; ok {
		return text(strftime(long, t))
	}
	return nil
}

// timeReader is what strptime has read so far; -1 stands for what it has not.
type timeReader struct {
	calendar
	century, shortYear     int
	halfHour               int
	afternoon              bool
	yearDay, weekDay       int
	sundayWeek, mondayWeek int
	dated                  bool
	hasMonth, hasDay       bool
}

// strptime reads a time as the C function does in the C locale. What the
// layout does not name is that of the last day before 1900, or day 0 of the
// month.
func strptime(s, layout string) (time.Time, bool) {
	r := &timeReader{calendar: calendar{year: 1900, month: 1}, century: -1, shortYear: -1, halfHour: -1, yearDay: -1,
		weekDay: -1, sundayWeek: -1, mondayWeek: -1}
	if _, ok := r.read(s, layout); !ok {
		return time.Time{}, false
	}
	r.finish()
	return r.time(), true
}

func skipSpace(s string) string {
	for s != "" && IsCSpaceByte(s[0]) {
		s = s[1:]
	}
	return s
}

func (r *timeReader) read(s, layout string) (rest string, ok bool) {
	for i := 0; i < len(layout); i++ {
		c := layout[i]
		if IsCSpaceByte(c) {
			s = skipSpace(s)
			continue
		}
		if c != '%' {
			if s == "" || s[0] != c {
				return "", false
			}
			s = s[1:]
			continue
		}
		i++
		for i < len(layout) && strings.IndexByte("_-^#0123456789", layout[i]) >= 0 {
			i++
		}
		if i < len(layout) && (layout[i] == 'E' || layout[i] == 'O') {
			takes := "cCxXY"
			if layout[i] == 'O' {
				takes = "bBhdeHImMSUVWwy"
			}
			if i++; i == len(layout) || strings.IndexByte(takes, layout[i]) < 0 {
				return "", false
			}
		}
		if i == len(layout) {
			return "", false
		}
		if s, ok = r.conversion(layout[i], s); !ok {
			return "", false
		}
	}
	return s, true
}

// number reads up to most digits after any spaces, a number from low to high.
// It leaves a digit once any more would make the number too high.
func number(s string, most, low, high int) (n int, rest string, ok bool) {
	s = strings.TrimLeft(s, " ")
	i := 0
	for i < min(most, len(s)) && isDigit(s[i]) && (i == 0 || n*10 <= high) {
		n = n*10 + int(s[i]-'0')
		i++
	}
	return n, s[i:], i > 0 && n >= low && n <= high
}

// name reads one of the names of what is counted from 0 to count, in full or
// its first three letters, in any case.
func name(s string, count int, names func(i int) string) (n int, rest string, ok bool) {
	for i := range count {
		full := names(i)
		for _, text := range []string{full, full[:3]} {
			if len(s) >= len(text) && strings.EqualFold(s[:len(text)], text) {
				return i, s[len(text):], true
			}
		}
	}
	return 0, s, false
}

func (r *timeReader) conversion(c byte, s string) (rest string, ok bool) {
	var n int
	switch c {
	case '%':
		return strings.CutPrefix(s, "%")
	case 'n', 't':
		return skipSpace(s), true
	case 'a', 'A':
		n, s, ok = name(s, 7, func(i int) string { return time.Weekday(i).String() })
		r.weekDay = n
	case 'b', 'B', 'h':
		n, s, ok = name(s, 12, func(i int) string { return time.Month(i + 1).String() })
		r.month, r.hasMonth = n+1, true
	case 'C':
		n, s, ok = number(s, 2, 0, 99)
		r.century, r.dated = n, true
	case 'd', 'e':
		n, s, ok = number(s, 2, 1, 31)
		r.day, r.hasDay = n, true
	case 'g':
		_, s, ok = number(s, 2, 0, 99)
	case 'G':
		if s == "" || !isDigit(s[0]) {
			return "", false
		}
		return s[digits(s, 0):], true
	case 'H', 'k':
		n, s, ok = number(s, 2, 0, 23)
		r.hour, r.halfHour = n, -1
	case 'I', 'l':
		n, s, ok = number(s, 2, 1, 12)
		r.halfHour = n % 12
	case 'j':
		n, s, ok = number(s, 3, 1, 366)
		r.yearDay = n
	case 'm':
		n, s, ok = number(s, 2, 1, 12)
		r.month, r.hasMonth = n, true
	case 'M':
		n, s, ok = number(s, 2, 0, 59)
		r.minute = n
	case 'p':
		if len(s) < 2 || s[1]|0x20 != 'm' || s[0]|0x20 != 'a' && s[0]|0x20 != 'p' {
			return "", false
		}
		r.afternoon = s[0]|0x20 == 'p'
		return s[2:], true
	case 's':
		end := digits(s, 0)
		sec, err := strconv.ParseInt(s[:end], 10, 64)
		if err != nil {
			return "", false
		}
		t := time.Unix(sec, 0).UTC()
		r.calendar = calendar{t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second()}
		return s[end:], true
	case 'S':
		n, s, ok = number(s, 2, 0, 61)
		r.second = n
	case 'u':
		n, s, ok = number(s, 1, 1, 7)
		r.weekDay = n % 7
	case 'U':
		n, s, ok = number(s, 2, 0, 53)
		r.sundayWeek = n
	case 'V':
		_, s, ok = number(s, 2, 0, 53)
	case 'w':
		n, s, ok = number(s, 1, 0, 6)
		r.weekDay = n
	case 'W':
		n, s, ok = number(s, 2, 0, 53)
		r.mondayWeek = n
	case 'y':
		n, s, ok = number(s, 2, 0, 99)
		r.shortYear, r.dated = n, true
	case 'Y':
		n, s, ok = number(s, 4, 0, 9999)
		r.year, r.shortYear, r.dated = n, -1, true
	case 'z':
		return zone(skipSpace(s))
	case 'Z':
		for s = skipSpace(s); s != "" && !IsCSpaceByte(s[0]); {
			s = s[1:]
		}
		return s, true
	default:
		long, isLong := timeShorthand[c]
		if !isLong {
			return "", false
		}
		return r.read(s, long)
	}
	return s, ok
}

// zone reads a distance from UTC, which changes nothing: Z, or a sign, two
// digits for the hours and maybe two for the minutes, after a colon or not.
func zone(s string) (rest string, ok bool) {
	if s == "" || s[0] == 'Z' {
		return strings.CutPrefix(s, "Z")
	}
	if s[0] != '+' && s[0] != '-' || digits(s, 1) < 3 {
		return "", false
	}
	s, colon := strings.CutPrefix(s[3:], ":")
	switch digits(s, 0) {
	case 0:
		return s, !colon || s == ""
	case 1:
		return "", false
	}
	return s[2:], s[0] < '6'
}

// finish works out the date from what was read in parts.
func (r *timeReader) finish() {
	if r.halfHour >= 0 {
		if r.hour = r.halfHour; r.afternoon {
			r.hour += 12
		}
	}
	switch {
	case r.century >= 0:
		r.year = r.century*100 + max(0, r.shortYear)
	case r.shortYear >= 69:
		r.year = 1900 + r.shortYear
	case r.shortYear >= 0:
		r.year = 2000 + r.shortYear
	}
	switch {
	case r.yearDay > 0 && r.weekDay < 0 && (r.dated || r.hasMonth || r.hasDay):
		r.setYearDay(r.yearDay)
	case r.sundayWeek >= 0 && r.weekDay >= 0:
		r.setWeek(r.sundayWeek, time.Sunday)
	case r.mondayWeek >= 0 && r.weekDay >= 0:
		r.setWeek(r.mondayWeek, time.Monday)
	}
}

// setWeek sets the date to the day read in the week of the year with that
// number, when weeks start on the given day.
func (r *timeReader) setWeek(week int, starts time.Weekday) {
	first := time.Date(r.year, 1, 1, 0, 0, 0, 0, time.UTC).Weekday()
	r.setYearDay(1 + int(starts-first+7)%7 + (week-1)*7 + int(time.Weekday(r.weekDay)-starts+7)%7)
}

// setYearDay sets the month and the day to those of a day of the year, but not
// one that was read.
func (r *timeReader) setYearDay(day int) {
	t := time.Date(r.year, 1, day, 0, 0, 0, 0, time.UTC)
	if !r.hasMonth {
		r.month = int(t.Month())
	}
	if !r.hasDay {
		r.day = t.Day()
	}
}
