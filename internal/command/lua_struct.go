package command

import (
	"encoding/binary"
	"math"
	"strings"

	lua "github.com/cachestorm/cachestorm/third_party/gopherlua"
)

// Lua scripts have a struct library to write and read binary data:
//
//	struct.pack(format, v1, v2, ...)     the values as a string
//	struct.unpack(format, data [, pos])  the values in data, then the position after them
//	struct.size(format)                  the length of what the format describes
//
// A format is made of these options, and spaces:
//
//	>  <       big endian, little endian (at first)
//	![n]       align numbers to their size, at most to n (8), a power of two
//	x          a zero byte
//	b B        a signed and an unsigned byte
//	h H        2 bytes
//	i[n] I[n]  n bytes (4), at most 32
//	l L T      8 bytes
//	f d        a float and a double
//	s          a string and a zero byte
//	c[n]       n characters (1); c0 packs a whole string, and unpacks as many
//	           characters as the number before it says
const (
	structMaxInteger   = 32
	structDefaultAlign = 8
)

func openStruct(L *lua.LState) {
	L.SetGlobal("struct", L.SetFuncs(L.NewTable(), map[string]lua.LGFunction{
		"pack": structPack, "unpack": structUnpack, "size": structSize,
	}))
}

// structFormat reads a format option by option.
type structFormat struct {
	L     *lua.LState
	text  string
	big   bool
	align int
	// limit is where the data to unpack ends.
	limit int
}

// structOption is a letter of a format with the bytes it takes and the bytes
// of padding before them.
type structOption struct {
	letter byte
	size   int
	pad    int
}

func newStructFormat(L *lua.LState) *structFormat {
	return &structFormat{L: L, text: L.CheckString(1), align: 1, limit: math.MaxInt}
}

// number reads the number the text starts with, def when there is none.
func (f *structFormat) number(def int) int {
	n, digits := 0, 0
	for ; digits < len(f.text) && f.text[digits] >= '0' && f.text[digits] <= '9'; digits++ {
		digit := int(f.text[digits] - '0')
		if n > (math.MaxInt32-digit)/10 {
			f.L.RaiseError("integral size overflow")
		}
		n = n*10 + digit
	}
	if f.text = f.text[digits:]; digits == 0 {
		return def
	}
	return n
}

// next returns the option that follows pos bytes of data, and false at the
// end of the format. It applies the options that say how to read others.
func (f *structFormat) next(pos int) (structOption, bool) {
	for f.text != "" {
		letter := f.text[0]
		f.text = f.text[1:]
		// Past the end of the data every option is an error, but a wrong size
		// is told first.
		if pos > f.limit && letter != 'c' && letter != 'i' && letter != 'I' {
			f.tooShort()
		}
		switch letter {
		case ' ':
		case '<', '>':
			f.big = letter == '>'
		case '!':
			if f.align = f.number(structDefaultAlign); f.align < 1 || f.align&(f.align-1) != 0 {
				f.L.RaiseError("alignment %d is not a power of 2", f.align)
			}
		case 'x', 'b', 'B':
			return structOption{letter: letter, size: 1}, true
		case 'c':
			return structOption{letter: letter, size: f.number(1)}, true
		case 'h', 'H':
			return f.aligned(letter, 2, pos), true
		case 'f':
			return f.aligned(letter, 4, pos), true
		case 'd', 'l', 'L', 'T':
			return f.aligned(letter, 8, pos), true
		case 'i', 'I':
			size := f.number(4)
			if size > structMaxInteger {
				f.L.RaiseError("integral size %d is larger than limit of %d", size, structMaxInteger)
			}
			return f.aligned(letter, size, pos), true
		default:
			return structOption{letter: letter}, true
		}
	}
	return structOption{}, false
}

// aligned pads the option to a multiple of its size. Sizes that are no power
// of two get the padding that Redis' masks give them.
func (f *structFormat) aligned(letter byte, size, pos int) structOption {
	opt := structOption{letter: letter, size: size}
	if to := min(size, f.align); to > 1 {
		opt.pad = (to - pos&(to-1)) & (to - 1)
	}
	return opt
}

func (f *structFormat) tooShort() { f.L.ArgError(2, "data string too short") }

func (f *structFormat) invalid(letter byte) {
	f.L.ArgError(1, "invalid format option '"+string([]byte{letter})+"'")
}

func structPack(L *lua.LState) int {
	f := newStructFormat(L)
	// The first value missing is nil in the error, as in Redis.
	L.Push(lua.LNil)
	var out []byte
	arg := 2
	for opt, ok := f.next(0); ok; opt, ok = f.next(len(out)) {
		out = append(out, make([]byte, opt.pad)...)
		switch opt.letter {
		case 'x':
			out = append(out, 0)
			continue
		case 'b', 'B', 'h', 'H', 'i', 'I', 'l', 'L', 'T':
			out = f.appendInteger(out, structInteger(float64(L.CheckNumber(arg))), opt.size)
		case 'f':
			out = f.appendInteger(out, uint64(math.Float32bits(float32(L.CheckNumber(arg)))), 4)
		case 'd':
			out = f.appendInteger(out, math.Float64bits(float64(L.CheckNumber(arg))), 8)
		case 's':
			out = append(append(out, L.CheckString(arg)...), 0)
		case 'c':
			text := L.CheckString(arg)
			if opt.size > len(text) {
				L.ArgError(arg+1, "string too short")
			}
			if opt.size > 0 {
				text = text[:opt.size]
			}
			out = append(out, text...)
		default:
			f.invalid(opt.letter)
		}
		arg++
	}
	L.Push(lua.LString(out))
	return 1
}

// structInteger is the 64 bits of a number as an integer. Numbers past what
// they hold, and NaN, are the lowest signed one.
func structInteger(n float64) uint64 {
	switch {
	case n >= 1<<63 && n < 1<<64:
		return uint64(n)
	case n >= -1<<63 && n < 1<<63:
		return uint64(int64(n))
	}
	return 1 << 63
}

// appendInteger writes the low bytes of n, and zeros past its 8.
func (f *structFormat) appendInteger(out []byte, n uint64, size int) []byte {
	start := len(out)
	out = append(out, make([]byte, size)...)
	for i := range min(size, 8) {
		at := start + i
		if f.big {
			at = len(out) - 1 - i
		}
		out[at] = byte(n >> (8 * i))
	}
	return out
}

// integer reads a number of len(data) bytes, of which the low 8 count.
func (f *structFormat) integer(data []byte) uint64 {
	var low [8]byte
	size := min(len(data), 8)
	if f.big {
		copy(low[8-size:], data[len(data)-size:])
		return binary.BigEndian.Uint64(low[:])
	}
	copy(low[:], data[:size])
	return binary.LittleEndian.Uint64(low[:])
}

func structUnpack(L *lua.LState) int {
	f := newStructFormat(L)
	data := L.CheckString(2)
	f.limit = len(data)
	pos := 0
	if L.Get(3) != lua.LNil {
		// A negative position is past the end, as in Redis.
		start := math.Trunc(float64(L.CheckNumber(3)))
		if start == 0 {
			L.ArgError(3, "offset must be 1 or greater")
		}
		if !(start > 0 && start < math.MaxInt32) {
			start = math.MaxInt32
		}
		pos = int(start) - 1
	}
	var values []lua.LValue
	for opt, ok := f.next(pos); ok; opt, ok = f.next(pos) {
		pos += opt.pad
		if pos > len(data) || opt.size > len(data)-pos {
			f.tooShort()
		}
		if opt.letter == 'c' && opt.size == 0 {
			// The number before says how many characters, and is no value.
			last := len(values) - 1
			var n lua.LNumber
			numeric := false
			if last >= 0 {
				n, numeric = lua.LVToNumber(values[last])
			}
			if !numeric {
				L.RaiseError("format 'c0' needs a previous size")
			}
			if !(n > -1 && n < lua.LNumber(len(data)-pos+1)) {
				f.tooShort()
			}
			opt.size = int(n)
			values = values[:last]
		}
		field := data[pos : pos+opt.size]
		switch opt.letter {
		case 'x':
		case 'b', 'h', 'i', 'l':
			n := int64(f.integer([]byte(field)))
			if unused := 64 - 8*opt.size; unused > 0 && unused < 64 {
				n = n << unused >> unused
			}
			values = append(values, lua.LNumber(n))
		case 'B', 'H', 'I', 'L', 'T':
			values = append(values, lua.LNumber(f.integer([]byte(field))))
		case 'f':
			values = append(values, lua.LNumber(math.Float32frombits(uint32(f.integer([]byte(field))))))
		case 'd':
			values = append(values, lua.LNumber(math.Float64frombits(f.integer([]byte(field)))))
		case 's':
			end := strings.IndexByte(data[pos:], 0)
			if end < 0 {
				L.RaiseError("unfinished string in data")
			}
			values = append(values, lua.LString(data[pos:pos+end]))
			pos += end + 1
		case 'c':
			values = append(values, lua.LString(field))
		default:
			f.invalid(opt.letter)
		}
		pos += opt.size
	}
	for _, v := range values {
		L.Push(v)
	}
	L.Push(lua.LNumber(pos + 1))
	return len(values) + 1
}

func structSize(L *lua.LState) int {
	f := newStructFormat(L)
	size := 0
	for opt, ok := f.next(0); ok; opt, ok = f.next(size) {
		switch {
		case opt.letter == 's':
			L.ArgError(1, "option 's' has no fixed size")
		case opt.letter == 'c' && opt.size == 0:
			L.ArgError(1, "option 'c0' has no fixed size")
		case !isAlnumRune(rune(opt.letter)):
			f.invalid(opt.letter)
		}
		size += opt.pad + opt.size
	}
	L.Push(lua.LNumber(size))
	return 1
}
