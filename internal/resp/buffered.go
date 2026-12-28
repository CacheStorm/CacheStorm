package resp

import "bytes"

// maxBufferedArgs bounds the arguments, the name included, of a command
// ReadBufferedCommand reads; a longer one is left to ReadClientCommand.
const maxBufferedArgs = 32

// ReadBufferedCommand reads the next client command when all of it is in the
// read buffer already, in one pass over the buffer. whole is false, and
// nothing is consumed, for anything else: a command still arriving, an inline
// or empty one, a long one, and one ReadClientCommand would refuse. That
// reads it, or says what is wrong with it.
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
	var spans [maxBufferedArgs]struct{ from, to int }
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
	name = internedName(buf[spans[0].from:spans[0].to])
	if count > 1 {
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
