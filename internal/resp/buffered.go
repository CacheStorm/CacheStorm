package resp

import (
	"bytes"
	"sync"
)

// maxBufferedArgs bounds the arguments, the name included, of a command
// ReadBufferedCommand reads; a longer one is left to ReadClientCommand. Up to
// fewArgs it has the room to note them at hand.
const (
	maxBufferedArgs = 1024
	fewArgs         = 32
)

type argSpan struct{ from, to int }

var manySpans = sync.Pool{New: func() any { return new([maxBufferedArgs]argSpan) }}

// ReadBufferedCommand reads the next client command when all of it is in the
// read buffer already, in one pass over the buffer. whole is false, and
// nothing is consumed, for anything else: a command still arriving, an inline
// or empty one, a long one, and one ReadClientCommand would refuse. That
// reads it, or says what is wrong with it.
//
// The arguments of a command that lends (see InternCommandNames) are in the
// read buffer: they hold until ReturnArgs, before which nothing more may be
// read into the buffer.
func (r *Reader) ReadBufferedCommand() (name string, args [][]byte, whole bool) {
	if r.unauthenticated {
		return "", nil, false
	}
	buf, err := r.rd.Peek(r.rd.Buffered())
	if err != nil || len(buf) < 4 || buf[0] != byte(TypeArray) {
		return "", nil, false
	}
	count, pos, ok := headerAt(buf, 1)
	if !ok || count < 1 || count > maxBufferedArgs {
		return "", nil, false
	}
	var few [fewArgs]argSpan
	spans := few[:]
	if count > fewArgs {
		many := manySpans.Get().(*[maxBufferedArgs]argSpan)
		defer manySpans.Put(many)
		spans = many[:]
	}
	maxBulk := protoMaxBulkLen.Load()
	for i := 0; i < count; i++ {
		if pos >= len(buf) || buf[pos] != byte(TypeBulkString) {
			return "", nil, false
		}
		size, from, ok := headerAt(buf, pos+1)
		if !ok || int64(size) > maxBulk {
			return "", nil, false
		}
		to := from + size
		if to+2 > len(buf) || buf[to] != '\r' || buf[to+1] != '\n' {
			return "", nil, false
		}
		spans[i].from, spans[i].to = from, to
		pos = to + 2
	}
	if int64(pos) > queryBufferLimit.Load() {
		return "", nil, false
	}
	known := r.lookupName(buf[spans[0].from:spans[0].to])
	name = known.name
	if known.lends {
		args = r.lend(count - 1)
		for i := range args {
			args[i] = buf[spans[i+1].from:spans[i+1].to:spans[i+1].to]
		}
	} else if count > 1 {
		args = argsWithKey(count-1, buf[spans[1].from:spans[1].to])
		for i := 2; i < count; i++ {
			args[i-1] = bytes.Clone(buf[spans[i].from:spans[i].to:spans[i].to])
		}
	} else {
		args = [][]byte{}
	}
	if _, err := r.rd.Discard(pos); err != nil {
		return "", nil, false
	}
	return name, args, true
}

// headerAt parses the length at buf[pos:], digits ended by CRLF, and returns
// where the bytes after it start. A length of more than 9 digits is not ok:
// it fits no read buffer.
func headerAt(buf []byte, pos int) (n, next int, ok bool) {
	start := pos
	for ; pos < len(buf); pos++ {
		c := buf[pos] - '0'
		if c > 9 {
			break
		}
		n = n*10 + int(c)
		if pos-start >= 9 {
			return 0, 0, false
		}
	}
	if pos == start || pos+1 >= len(buf) || buf[pos] != '\r' || buf[pos+1] != '\n' {
		return 0, 0, false
	}
	return n, pos + 2, true
}

// argsWithKey returns n arguments of which the first is a copy of key, both
// in one allocation when they are few and the key is short. Only the first
// argument shares it: that is the key, which commands copy where they keep
// it, while a later one may be kept as a value and would keep the rest alive.
func argsWithKey(n int, key []byte) [][]byte {
	var args [][]byte
	var room []byte
	switch {
	case n == 1 && len(key) <= 40:
		f := new(struct {
			args [1][]byte
			key  [40]byte
		})
		args, room = f.args[:], f.key[:]
	case n == 2 && len(key) <= 32:
		f := new(struct {
			args [2][]byte
			key  [32]byte
		})
		args, room = f.args[:], f.key[:]
	case n == 3 && len(key) <= 40:
		f := new(struct {
			args [3][]byte
			key  [40]byte
		})
		args, room = f.args[:], f.key[:]
	default:
		args = make([][]byte, n)
		args[0] = bytes.Clone(key)
		return args
	}
	args[0] = room[:copy(room, key):len(key)]
	return args
}

// lentArgs is the memory of the argument lists given out until ReturnArgs.
// Idle connections hold none.
type lentArgs struct {
	list [][]byte
	// large are the buffers of arguments from largeArgs.
	large []*[]byte
}

const (
	// largeArg is the size from which an argument of a command that lends is
	// read into a buffer that others were read into before, and maxPooledArg
	// that of the largest buffer kept for it.
	largeArg     = 16 << 10
	maxPooledArg = 8 << 20
)

var largeArgs = sync.Pool{New: func() any { return new([]byte) }}

// lendLarge returns a buffer that is the reader's until ReturnArgs.
func (r *Reader) lendLarge() *[]byte {
	if r.lent == nil {
		r.lent = lentPool.Get().(*lentArgs)
	}
	buf := largeArgs.Get().(*[]byte)
	r.lent.large = append(r.lent.large, buf)
	return buf
}

// maxPooledLent is the longest list kept for reuse.
const maxPooledLent = 1024

var lentPool = sync.Pool{New: func() any { return &lentArgs{list: make([][]byte, 0, 64)} }}

func (r *Reader) lend(n int) [][]byte {
	if r.lent == nil {
		r.lent = lentPool.Get().(*lentArgs)
	}
	from := len(r.lent.list)
	for range n {
		r.lent.list = append(r.lent.list, nil)
	}
	return r.lent.list[from : from+n : from+n]
}

// SpoilReturnedArgs makes ReturnArgs overwrite the arguments it takes back,
// so that a test notices whatever still uses them.
var SpoilReturnedArgs bool

// ReturnArgs ends the use of the arguments of commands that lend. The caller
// has run them.
func (r *Reader) ReturnArgs() {
	l := r.lent
	if l == nil {
		return
	}
	r.lent = nil
	if SpoilReturnedArgs {
		for _, a := range l.list {
			for i := range a {
				a[i] = '#'
			}
		}
	}
	for i, buf := range l.large {
		if SpoilReturnedArgs {
			for i := range *buf {
				(*buf)[i] = '#'
			}
		}
		if cap(*buf) <= maxPooledArg {
			largeArgs.Put(buf)
		}
		l.large[i] = nil
	}
	l.large = l.large[:0]
	if cap(l.list) > maxPooledLent {
		return
	}
	clear(l.list)
	l.list = l.list[:0]
	lentPool.Put(l)
}

// PrefixNeeds returns how large a read buffer has to be to hold the command
// whose beginning is in it: one that ReadBufferedCommand would read once the
// rest has arrived, so the caller may wait for more before it reads. As long as
// the command's length is not known that is a byte more than there are. It
// returns 0 when there is no such beginning or the command needs more than room.
func (r *Reader) PrefixNeeds(room int) int {
	if r.unauthenticated {
		return 0
	}
	buf, err := r.rd.Peek(r.rd.Buffered())
	if err != nil || len(buf) == 0 || buf[0] != byte(TypeArray) {
		return 0
	}
	more := func(is bool) int {
		if !is || len(buf) >= room {
			return 0
		}
		return len(buf) + 1
	}
	count, pos, ok := headerAt(buf, 1)
	if !ok {
		return more(headerPrefix(buf[1:]))
	}
	if count < 1 || count > maxBufferedArgs {
		return 0
	}
	for range count {
		if pos >= len(buf) {
			return more(true)
		}
		if buf[pos] != byte(TypeBulkString) {
			return 0
		}
		size, from, ok := headerAt(buf, pos+1)
		if !ok {
			return more(headerPrefix(buf[pos+1:]))
		}
		to := from + size
		if int64(size) > protoMaxBulkLen.Load() || int64(to) > queryBufferLimit.Load() || to+2 > room {
			return 0
		}
		if to+2 > len(buf) {
			if to < len(buf) && buf[to] != '\r' {
				return 0
			}
			return to + 2
		}
		if buf[to] != '\r' || buf[to+1] != '\n' {
			return 0
		}
		pos = to + 2
	}
	return 0
}

// headerPrefix reports whether buf is the beginning of a length headerAt
// takes, with something still missing.
func headerPrefix(buf []byte) bool {
	digits := 0
	for digits < len(buf) && buf[digits]-'0' <= 9 {
		digits++
	}
	if digits > 9 {
		return false
	}
	rest := buf[digits:]
	return len(rest) == 0 || digits > 0 && len(rest) == 1 && rest[0] == '\r'
}
