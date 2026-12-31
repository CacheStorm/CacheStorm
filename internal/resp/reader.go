package resp

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/names"
)

var (
	ErrInvalidType      = errors.New("invalid RESP type")
	ErrInvalidFormat    = errors.New("invalid RESP format")
	ErrBulkStringTooBig = errors.New("invalid bulk length")
	ErrArrayTooLarge    = errors.New("invalid multibulk length")
	// ErrUnauthenticatedMultibulk and ErrUnauthenticatedBulk refuse a large
	// command from a client that has yet to authenticate, as Redis does.
	ErrUnauthenticatedMultibulk = errors.New("unauthenticated multibulk length")
	ErrUnauthenticatedBulk      = errors.New("unauthenticated bulk length")
	// ErrQueryBufferLimit is a command larger than client-query-buffer-limit.
	ErrQueryBufferLimit = errors.New("query buffer limit reached")
	// ErrInlineTooBig, ErrMultibulkCountTooBig and ErrBulkCountTooBig are a
	// line of a client command longer than MaxInlineSize.
	ErrInlineTooBig         = errors.New("too big inline request")
	ErrMultibulkCountTooBig = errors.New("too big mbulk count string")
	ErrBulkCountTooBig      = errors.New("too big bulk count string")
)

// ExpectedBulkError is a command element that is not a bulk string.
type ExpectedBulkError byte

func (e ExpectedBulkError) Error() string { return "expected '$', got '" + string(rune(e)) + "'" }

const (
	MaxBulkStringSize = 512 * 1024 * 1024
	// MaxArrayElements bounds the aggregates of a reply; a client command
	// may have up to math.MaxInt32 arguments, as in Redis.
	MaxArrayElements = 1048576
	// unauthMaxArgs and unauthMaxBulk are Redis' limits on a command from a
	// client that must authenticate first.
	unauthMaxArgs = 10
	unauthMaxBulk = 16384
)

// protoMaxBulkLen and queryBufferLimit are proto-max-bulk-len and
// client-query-buffer-limit for client commands.
var (
	protoMaxBulkLen  atomic.Int64
	queryBufferLimit atomic.Int64
)

func init() {
	protoMaxBulkLen.Store(MaxBulkStringSize)
	queryBufferLimit.Store(1 << 30)
}

// SetProtoMaxBulkLen sets the largest argument a client command may have.
//
// A list holds the length of its elements in 32 bits, so no argument may be
// longer than fits there.
func SetProtoMaxBulkLen(n int64) { protoMaxBulkLen.Store(min(n, longestBulk)) }

const longestBulk = math.MaxUint32 - 1<<16

// SetQueryBufferLimit sets the largest command a client may send.
func SetQueryBufferLimit(n int64) { queryBufferLimit.Store(n) }

type Reader struct {
	rd *bufio.Reader
	// depth is the nesting level of the aggregate being read; ReadValue
	// refuses to go deeper than MaxNestingDepth so a peer cannot drive the
	// recursion into a stack overflow.
	depth int
	// unauthenticated applies the limits on a client that has to
	// authenticate before it may run commands.
	unauthenticated bool
	// name holds a command's name while it is looked up among the
	// interned names, so a known name costs no allocation.
	name []byte
	// lent holds the arguments given out of the read buffer, see
	// ReturnArgs.
	lent *lentArgs
	// lastName is what lookupName last found, in lastNames.
	lastNames *names.Spelled[knownName]
	lastName  knownName
}

// commandNames maps a command name, as clients send it in upper or lower
// case, to one shared string.
var commandNames atomic.Pointer[names.Spelled[knownName]]

type knownName struct {
	name string
	// spelled is the name as the client sends it.
	spelled string
	// lends is set for a command that takes its arguments from the read
	// buffer.
	lends bool
}

// InternCommandNames sets the command names a client command's name is
// matched against, so reading a known name allocates nothing. lends tells
// which commands keep nothing of their arguments but copies of their own:
// ReadBufferedCommand gives those the bytes in the read buffer.
func InternCommandNames(all []string, lends func(name string) bool) {
	m := make(map[string]knownName, 2*len(all))
	for _, n := range all {
		known := knownName{name: n, lends: lends(n)}
		for _, known.spelled = range []string{n, strings.ToLower(n), strings.ToUpper(n)} {
			m[known.spelled] = known
		}
	}
	commandNames.Store(names.NewSpelled(m))
}

// maxInternedName bounds the command names read into Reader.name.
const maxInternedName = 64

// SetUnauthenticated tells the reader whether the client still has to
// authenticate, which limits the size of its commands.
func (r *Reader) SetUnauthenticated(v bool) { r.unauthenticated = v }

// MaxNestingDepth bounds how deeply arrays and maps may nest in a reply.
const MaxNestingDepth = 128

func NewReader(rd io.Reader) *Reader {
	if br, ok := rd.(*bufio.Reader); ok {
		return &Reader{rd: br}
	}
	return &Reader{rd: bufio.NewReader(rd)}
}

func (r *Reader) Reset(rd io.Reader) {
	if br, ok := rd.(*bufio.Reader); ok {
		r.rd = br
	} else {
		r.rd.Reset(rd)
	}
}

func (r *Reader) ReadValue() (*Value, error) {
	b, err := r.rd.ReadByte()
	if err != nil {
		return nil, err
	}

	switch Type(b) {
	case TypeSimpleString:
		return r.readSimpleString()
	case TypeError:
		return r.readError()
	case TypeInteger:
		return r.readInteger()
	case TypeBulkString:
		return r.readBulkString()
	case TypeArray:
		return r.readArray()
	case TypeDouble:
		line, err := r.readLine()
		if err != nil {
			return nil, err
		}
		if !validRESPNumber(line, true) {
			return nil, ErrInvalidFormat
		}
		return DoubleValue(string(line)), nil
	case TypeBoolean:
		line, err := r.readLine()
		if err != nil {
			return nil, err
		}
		if len(line) != 1 || line[0] != 't' && line[0] != 'f' {
			return nil, ErrInvalidFormat
		}
		return BooleanValue(line[0] == 't'), nil
	case TypeBigNumber:
		line, err := r.readLine()
		if err != nil {
			return nil, err
		}
		if !validRESPNumber(line, false) {
			return nil, ErrInvalidFormat
		}
		return BigNumberValue(string(line)), nil
	case TypeVerbatim:
		v, err := r.readBulkString()
		if err != nil {
			return nil, err
		}
		if v.IsNull || len(v.Bulk) < 4 || v.Bulk[3] != ':' {
			return nil, ErrInvalidFormat
		}
		return VerbatimValue(string(v.Bulk[:3]), string(v.Bulk[4:])), nil
	case TypePush:
		v, err := r.readArray()
		if err != nil {
			return nil, err
		}
		if v.IsNull {
			return nil, ErrInvalidFormat
		}
		v.Type = TypePush
		return v, nil
	case TypeSet:
		v, err := r.readArray()
		if err != nil {
			return nil, err
		}
		if v.IsNull {
			return nil, ErrInvalidFormat
		}
		v.Type = TypeSet
		return v, nil
	case TypeMap:
		return r.readMap()
	case TypeNull:
		if err := r.readCRLF(); err != nil {
			return nil, err
		}
		return NullValue(), nil
	default:
		return nil, ErrInvalidType
	}
}

// ReadCommand reads one multibulk command: an array of bulk strings. It is
// the format the AOF holds. The command is parsed flat, without recursing
// into ReadValue, so a nested array is an error instead of a recursion whose
// depth the peer controls, and the header lines are length-bounded.
func (r *Reader) ReadCommand() (string, [][]byte, error) {
	for {
		b, err := r.rd.ReadByte()
		if err != nil {
			return "", nil, err
		}
		if b != byte(TypeArray) {
			return "", nil, ErrInvalidFormat
		}
		cmd, args, err := r.readMultiBulk(false)
		if err == errEmptyCommand {
			continue
		}
		return cmd, args, err
	}
}

// ReadClientCommand reads one command from a client connection. Besides the
// multibulk form it accepts the inline form Redis supports for telnet-style
// use ("PING\r\n", "SET k v\n"), with Redis' quoting rules. Empty lines are
// skipped, as Redis does.
func (r *Reader) ReadClientCommand() (string, [][]byte, error) {
	for {
		b, err := r.rd.ReadByte()
		if err != nil {
			return "", nil, err
		}
		var cmd string
		var args [][]byte
		if b == byte(TypeArray) {
			cmd, args, err = r.readMultiBulk(true)
		} else {
			if err := r.rd.UnreadByte(); err != nil {
				return "", nil, err
			}
			cmd, args, err = r.readInline()
		}
		if err == errEmptyCommand {
			continue
		}
		return cmd, args, err
	}
}

// MaxInlineSize bounds an inline command and a multibulk header line, the
// same 64 KiB limit Redis applies.
const MaxInlineSize = 64 * 1024

var (
	errEmptyCommand    = errors.New("empty command")
	ErrLineTooLong     = errors.New("protocol line exceeds maximum length")
	ErrUnbalancedQuote = errors.New("unbalanced quotes in request")
)

// readMultiBulk reads a multibulk command. A client command is held to
// proto-max-bulk-len, client-query-buffer-limit and, before the client
// authenticates, Redis' unauthenticated limits; an AOF command is not.
func (r *Reader) readMultiBulk(client bool) (string, [][]byte, error) {
	line, err := r.readBoundedLine(true)
	if err == ErrLineTooLong {
		return "", nil, ErrMultibulkCountTooBig
	}
	if err != nil {
		return "", nil, err
	}
	if len(line) > 0 && line[0] == '-' {
		// A zero or negative count is skipped, as Redis does.
		if _, ok := parseDecimal(line[1:]); !ok {
			return "", nil, ErrArrayTooLarge
		}
		return "", nil, errEmptyCommand
	}
	count, ok := parseDecimal(line)
	if !ok {
		return "", nil, ErrArrayTooLarge
	}
	if count == 0 {
		return "", nil, errEmptyCommand
	}
	if count > math.MaxInt32 {
		return "", nil, ErrArrayTooLarge
	}
	unauth := client && r.unauthenticated
	if unauth && count > unauthMaxArgs {
		return "", nil, ErrUnauthenticatedMultibulk
	}

	// Grow the argument slice as arguments arrive instead of sizing it from
	// a header the peer chose. size counts the command's bytes against
	// client-query-buffer-limit.
	args := make([][]byte, 0, min(count, 16))
	size, limit, maxBulk := int64(len(line)), int64(math.MaxInt64), int64(MaxBulkStringSize)
	if client {
		limit, maxBulk = queryBufferLimit.Load(), protoMaxBulkLen.Load()
	}
	var known knownName
	for i := int64(0); i < count; i++ {
		b, err := r.rd.ReadByte()
		if err != nil {
			return "", nil, unexpectedEOF(err)
		}
		if b != byte(TypeBulkString) {
			return "", nil, ExpectedBulkError(b)
		}
		var into *[]byte
		if i == 0 && client {
			into = &r.name
		}
		arg, err := r.readCommandBulk(limit-size, maxBulk, unauth, into, client && known.lends)
		if err != nil {
			return "", nil, unexpectedEOF(err)
		}
		args = append(args, arg)
		// "$<len>\r\n<arg>\r\n", as the bytes Redis' query buffer holds.
		size += int64(len(arg)) + int64(len(strconv.Itoa(len(arg)))) + 5
		if size > limit {
			return "", nil, ErrQueryBufferLimit
		}
		if i == 0 {
			// The name is not kept as an argument, so a known one is the
			// shared string and the bytes it was read into are reused.
			known = r.lookupName(arg)
			args = append(args[:0], nil)
		}
	}
	return known.name, args[1:], nil
}

// lookupName is the known name b spells. A pipeline mostly repeats one command,
// so the last one is tried first.
func (r *Reader) lookupName(b []byte) knownName {
	if m := commandNames.Load(); m != nil {
		if r.lastNames == m && string(b) == r.lastName.spelled {
			return r.lastName
		}
		if n := m.Get(b); n != nil {
			r.lastNames, r.lastName = m, *n
			return *n
		}
	}
	return knownName{name: string(b)}
}

// readCommandBulk reads one bulk-string argument. A large argument is read
// in chunks, so the memory held is at most eight times the bytes received and a
// header announcing 512 MB costs nothing until the data arrives.
// With into set, an argument of at most maxInternedName bytes is read into
// *into, reused from one command to the next, and with lends a large one into
// a buffer that holds until ReturnArgs.
func (r *Reader) readCommandBulk(room, maxBulk int64, unauth bool, into *[]byte, lends bool) ([]byte, error) {
	line, err := r.readBoundedLine(true)
	if err == ErrLineTooLong {
		return nil, ErrBulkCountTooBig
	}
	if err != nil {
		return nil, err
	}
	size, ok := parseDecimal(line)
	if !ok || size > maxBulk {
		return nil, ErrBulkStringTooBig
	}
	if unauth && size > unauthMaxBulk {
		return nil, ErrUnauthenticatedBulk
	}
	if size > room {
		return nil, ErrQueryBufferLimit
	}

	var buf []byte
	switch {
	case into != nil && size <= maxInternedName:
		if int64(cap(*into)) < size {
			*into = make([]byte, maxInternedName)
		}
		buf = (*into)[:size]
		_, err = io.ReadFull(r.rd, buf)
	case lends && size >= largeArg:
		large := r.lendLarge()
		*large, err = r.readLarge(*large, size)
		buf = (*large)[:len(*large):len(*large)]
	default:
		buf, err = r.readLarge(nil, size)
	}
	if err != nil {
		return nil, err
	}
	if err := r.readCRLF(); err != nil {
		return nil, err
	}
	return buf, nil
}

// readLarge reads size bytes, into buf when they fit.
func (r *Reader) readLarge(buf []byte, size int64) ([]byte, error) {
	const chunk = 1 << 20
	if buf != nil && int64(cap(buf)) >= size {
		buf = buf[:size]
		_, err := io.ReadFull(r.rd, buf)
		return buf, err
	}
	buf = nil
	room := size
	if size > chunk {
		room = chunk / 4
	}
	for got := int64(0); ; room = min(size, 8*got) {
		grown := make([]byte, room)
		copy(grown, buf)
		if _, err := io.ReadFull(r.rd, grown[got:]); err != nil {
			return buf, err
		}
		if buf, got = grown, room; got == size {
			return buf, nil
		}
	}
}

func (r *Reader) readInline() (string, [][]byte, error) {
	line, err := r.readBoundedLine(false)
	if err == ErrLineTooLong {
		return "", nil, ErrInlineTooBig
	}
	if err != nil {
		return "", nil, err
	}
	args, err := splitInlineArgs(line)
	if err != nil {
		return "", nil, err
	}
	if len(args) == 0 {
		return "", nil, errEmptyCommand
	}
	return string(args[0]), args[1:], nil
}

// readBoundedLine reads one line of at most MaxInlineSize bytes. A multibulk
// header must end in CRLF; an inline command may end in a bare LF, as Redis
// accepts.
func (r *Reader) readBoundedLine(strictCRLF bool) ([]byte, error) {
	var line []byte
	for {
		frag, err := r.rd.ReadSlice('\n')
		if len(line)+len(frag) > MaxInlineSize {
			return nil, ErrLineTooLong
		}
		if err == bufio.ErrBufferFull {
			line = append(line, frag...)
			continue
		}
		if err != nil {
			return nil, unexpectedEOF(err)
		}
		if line == nil {
			line = frag
		} else {
			line = append(line, frag...)
		}
		break
	}
	line = line[:len(line)-1]
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	} else if strictCRLF {
		return nil, ErrInvalidFormat
	}
	if strictCRLF && bytes.IndexByte(line, '\r') >= 0 {
		return nil, ErrInvalidFormat
	}
	return line, nil
}

// parseDecimal parses a non-empty run of ASCII digits. Unlike strconv it
// refuses a sign, so "+3" and "-0" are not lengths.
func parseDecimal(b []byte) (int64, bool) {
	if len(b) == 0 || len(b) > 18 {
		return 0, false
	}
	var n int64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	return n, true
}

// unexpectedEOF reports a stream that ends inside a command as truncated
// rather than as a clean end of input.
func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// splitInlineArgs splits an inline command the way Redis' sdssplitargs does:
// arguments are separated by spaces, "double quotes" support \n \r \t \b \a
// \\ \" and \xHH escapes, 'single quotes' support \', and a closing quote
// must be followed by a space or the end of the line.
func splitInlineArgs(line []byte) ([][]byte, error) {
	var args [][]byte
	i := 0
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' }
	for {
		for i < len(line) && isSpace(line[i]) {
			i++
		}
		if i >= len(line) {
			return args, nil
		}
		var cur []byte
		inDQ, inSQ := false, false
		for {
			if inDQ {
				if i >= len(line) {
					return nil, ErrUnbalancedQuote
				}
				c := line[i]
				switch {
				case c == '\\' && i+3 < len(line) && line[i+1] == 'x' && isHex(line[i+2]) && isHex(line[i+3]):
					cur = append(cur, hexVal(line[i+2])<<4|hexVal(line[i+3]))
					i += 3
				case c == '\\' && i+1 < len(line):
					i++
					switch line[i] {
					case 'n':
						cur = append(cur, '\n')
					case 'r':
						cur = append(cur, '\r')
					case 't':
						cur = append(cur, '\t')
					case 'b':
						cur = append(cur, '\b')
					case 'a':
						cur = append(cur, '\a')
					default:
						cur = append(cur, line[i])
					}
				case c == '"':
					if i+1 < len(line) && !isSpace(line[i+1]) {
						return nil, ErrUnbalancedQuote
					}
					inDQ = false
					i++
					args = append(args, cur)
					goto next
				default:
					cur = append(cur, c)
				}
				i++
				continue
			}
			if inSQ {
				if i >= len(line) {
					return nil, ErrUnbalancedQuote
				}
				c := line[i]
				switch {
				case c == '\\' && i+1 < len(line) && line[i+1] == '\'':
					cur = append(cur, '\'')
					i++
				case c == '\'':
					if i+1 < len(line) && !isSpace(line[i+1]) {
						return nil, ErrUnbalancedQuote
					}
					inSQ = false
					i++
					args = append(args, cur)
					goto next
				default:
					cur = append(cur, c)
				}
				i++
				continue
			}
			if i >= len(line) || isSpace(line[i]) {
				args = append(args, cur)
				goto next
			}
			switch line[i] {
			case '"':
				inDQ = true
			case '\'':
				inSQ = true
			default:
				cur = append(cur, line[i])
			}
			i++
		}
	next:
	}
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

func (r *Reader) readSimpleString() (*Value, error) {
	line, err := r.readLine()
	if err != nil {
		return nil, err
	}
	return SimpleString(string(line)), nil
}

func (r *Reader) readError() (*Value, error) {
	line, err := r.readLine()
	if err != nil {
		return nil, err
	}
	return ErrorValue(string(line)), nil
}

func (r *Reader) readInteger() (*Value, error) {
	line, err := r.readLine()
	if err != nil {
		return nil, err
	}
	n, err := strconv.ParseInt(string(line), 10, 64)
	if err != nil {
		return nil, ErrInvalidFormat
	}
	return IntegerValue(n), nil
}

func validRESPNumber(b []byte, fractional bool) bool {
	if len(b) > 0 && (b[0] == '+' || b[0] == '-') {
		b = b[1:]
	}
	if fractional && (string(b) == "inf" || string(b) == "nan") {
		return true
	}
	digits := func() bool {
		n := 0
		for n < len(b) && b[n] >= '0' && b[n] <= '9' {
			n++
		}
		b = b[n:]
		return n > 0
	}
	if !digits() {
		return false
	}
	if fractional && len(b) > 0 && b[0] == '.' {
		b = b[1:]
		if !digits() {
			return false
		}
	}
	if fractional && len(b) > 0 && (b[0] == 'e' || b[0] == 'E') {
		b = b[1:]
		if len(b) > 0 && (b[0] == '+' || b[0] == '-') {
			b = b[1:]
		}
		if !digits() {
			return false
		}
	}
	return len(b) == 0
}

func (r *Reader) readBulkString() (*Value, error) {
	line, err := r.readLine()
	if err != nil {
		return nil, err
	}
	if len(line) > 0 && (line[0] == '+' || line[0] == '-' && string(line) != "-1") {
		return nil, ErrInvalidFormat
	}

	size, err := strconv.ParseInt(string(line), 10, 64)
	if err != nil {
		return nil, ErrInvalidFormat
	}

	if size == -1 {
		return NullBulkString(), nil
	}

	if size < 0 {
		return nil, ErrInvalidFormat
	}

	if size > MaxBulkStringSize {
		return nil, ErrBulkStringTooBig
	}

	if size == 0 {
		if err := r.readCRLF(); err != nil {
			return nil, err
		}
		return BulkBytes([]byte{}), nil
	}

	var buf []byte
	if size > 1<<20 {
		var b bytes.Buffer
		b.Grow(1 << 20)
		if _, err := io.CopyN(&b, r.rd, size); err != nil {
			return nil, err
		}
		buf = b.Bytes()
	} else {
		buf = make([]byte, size)
		if _, err := io.ReadFull(r.rd, buf); err != nil {
			return nil, err
		}
	}

	if err := r.readCRLF(); err != nil {
		return nil, err
	}

	return BulkBytes(buf), nil
}

func (r *Reader) readArray() (*Value, error) {
	line, err := r.readLine()
	if err != nil {
		return nil, err
	}
	if len(line) > 0 && (line[0] == '+' || line[0] == '-' && string(line) != "-1") {
		return nil, ErrInvalidFormat
	}

	count, err := strconv.ParseInt(string(line), 10, 64)
	if err != nil {
		return nil, ErrInvalidFormat
	}

	if count == -1 {
		return NullArray(), nil
	}

	if count < 0 {
		return nil, ErrInvalidFormat
	}

	if count == 0 {
		return ArrayValue([]*Value{}), nil
	}

	if count > MaxArrayElements {
		return nil, ErrArrayTooLarge
	}

	if r.depth >= MaxNestingDepth {
		return nil, ErrInvalidFormat
	}
	r.depth++
	defer func() { r.depth-- }()

	elements := make([]*Value, 0, min(count, 1024))
	for i := int64(0); i < count; i++ {
		val, err := r.ReadValue()
		if err != nil {
			return nil, err
		}
		elements = append(elements, val)
	}

	return ArrayValue(elements), nil
}

func (r *Reader) readLine() ([]byte, error) {
	line, err := r.readBoundedLine(true)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(line, '\r') >= 0 {
		return nil, ErrInvalidFormat
	}
	return line, nil
}

func (r *Reader) readCRLF() error {
	b1, err := r.rd.ReadByte()
	if err != nil {
		return err
	}
	b2, err := r.rd.ReadByte()
	if err != nil {
		return err
	}
	if b1 != '\r' || b2 != '\n' {
		return ErrInvalidFormat
	}
	return nil
}

// HasCompleteCommand reports whether buf starts with a whole client command,
// multibulk or inline, so that reading it will not wait for the network.
// It is conservative: anything it cannot confirm reports false.
func HasCompleteCommand(buf []byte) bool {
	if len(buf) == 0 {
		return false
	}
	if buf[0] != byte(TypeArray) {
		return bytes.IndexByte(buf, '\n') >= 0
	}
	i := bytes.IndexByte(buf, '\n')
	if i < 0 {
		return false
	}
	n, ok := parseDecimal(bytes.TrimSuffix(buf[1:i], []byte("\r")))
	if !ok {
		return false
	}
	pos := i + 1
	for k := int64(0); k < n; k++ {
		if pos >= len(buf) || buf[pos] != byte(TypeBulkString) {
			return false
		}
		j := bytes.IndexByte(buf[pos:], '\n')
		if j < 0 {
			return false
		}
		l, ok := parseDecimal(bytes.TrimSuffix(buf[pos+1:pos+j], []byte("\r")))
		if !ok || l < 0 {
			return false
		}
		pos += j + 1
		if l > int64(len(buf)-pos)-2 {
			return false
		}
		pos += int(l) + 2
	}
	return true
}

// SplitArgs splits line into arguments with Redis' quoting rules, as an
// inline command or a redis.conf line uses them.
func SplitArgs(line string) ([]string, error) {
	parts, err := splitInlineArgs([]byte(line))
	if err != nil {
		return nil, err
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = string(p)
	}
	return out, nil
}

// HasCompleteNonEmptyCommand is HasCompleteCommand for a command that is not
// empty: a multibulk with at least one argument, or an inline line with a
// word on it. Reading one cannot block, where ReadClientCommand skips an
// empty command and waits for the one after it.
func HasCompleteNonEmptyCommand(buf []byte) bool {
	if !HasCompleteCommand(buf) {
		return false
	}
	i := bytes.IndexByte(buf, '\n')
	if buf[0] != byte(TypeArray) {
		return len(bytes.Trim(buf[:i], " \t\r\n\v\f")) > 0
	}
	n, ok := parseDecimal(bytes.TrimSuffix(buf[1:i], []byte("\r")))
	return ok && n > 0
}

// OnlyEmptyCommands reports whether buf holds nothing but complete empty
// commands (blank inline lines, *0, *-1), which the reader skips before it
// waits on the network. Anything else, a partial command included, is a
// command still to come.
func OnlyEmptyCommands(buf []byte) bool {
	for len(buf) > 0 {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return false
		}
		line := bytes.TrimSuffix(buf[:i], []byte("\r"))
		if len(line) > 0 && line[0] == byte(TypeArray) {
			count := line[1:]
			negative := len(count) > 0 && count[0] == '-'
			if negative {
				count = count[1:]
			}
			n, ok := parseDecimal(count)
			if !ok || !negative && n > 0 {
				return false
			}
		} else if len(bytes.Trim(line, " \t\r\n\v\f")) > 0 {
			return false
		}
		buf = buf[i+1:]
	}
	return true
}
