package command

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// The commands that give hash fields and set members an expiry speak one
// small language: a counted block that names them (FIELDS 2 a b), and around
// it, in any order, a condition and a time. expirySyntax says which words a
// command knows, and read reads its arguments.

// expiryCond is a condition on the expiry a name has, for the EXPIRE
// commands, or on whether the names are there, for those that store them.
type expiryCond int

const (
	condNone expiryCond = iota
	condNX              // no expiry yet; or none of the names is there
	condXX              // an expiry already; or all of the names are there
	condGT              // a later expiry than the one it has
	condLT              // an earlier one
)

// allows reports whether a name that expires at has, 0 for never, may get
// the expiry at. Never counts as later than any time.
func (c expiryCond) allows(has, at int64) bool {
	switch c {
	case condNX:
		return has == 0
	case condXX:
		return has != 0
	case condGT:
		return has != 0 && at > has
	case condLT:
		return has == 0 || at < has
	}
	return true
}

// blockWords are the words around a counted block, and its errors.
type blockWords struct {
	keyword                          string
	twice, missing, short, misplaced error
	notPositive, mismatch            error // where the block ends the command
	badCount, badNumber              error // where options may follow it
}

func newBlockWords(plural string) *blockWords {
	keyword, param := strings.ToUpper(plural), "num"+plural
	return &blockWords{
		keyword:     keyword,
		twice:       errors.New("ERR " + keyword + " keyword specified multiple times"),
		missing:     errors.New("ERR missing " + keyword + " argument"),
		short:       errors.New("ERR " + keyword + " requires at least " + param + " and one " + strings.TrimSuffix(plural, "s") + " argument"),
		misplaced:   errors.New("ERR Mandatory argument " + keyword + " is missing or not at the right position"),
		notPositive: errors.New("ERR Number of " + plural + " must be a positive integer"),
		mismatch:    errors.New("ERR The `" + param + "` parameter must match the number of arguments"),
		badCount:    errors.New("ERR Parameter `num" + strings.ToUpper(plural[:1]) + plural[1:] + "` should be greater than 0"),
		badNumber:   errors.New("ERR invalid number of " + plural),
	}
}

var (
	fieldsBlock  = newBlockWords("fields")
	membersBlock = newBlockWords("members")

	errExpiryNegative = errors.New("ERR invalid expire time, must be >= 0")
	errExpiryMissing  = errors.New("ERR missing expire time")
	errBlockShort     = errors.New("ERR wrong number of arguments")
	errCondsTwice     = errors.New("ERR Multiple condition flags specified")
)

// names reads args that are nothing but a block, FIELDS 2 a b, whose count
// has to match the names exactly.
func (w *blockWords) names(args [][]byte) ([]string, error) {
	if len(args) < 2 || !strings.EqualFold(string(args[0]), w.keyword) {
		return nil, w.misplaced
	}
	n, ok := parseRedisInt(args[1])
	switch {
	case !ok || n < 1:
		return nil, w.notPositive
	case n != int64(len(args)-2):
		return nil, w.mismatch
	}
	return namesOf(args[2:]), nil
}

func namesOf(args [][]byte) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = string(a)
	}
	return out
}

// expirySyntax is what a command takes beside its key.
type expirySyntax struct {
	block *blockWords
	pairs bool // the block holds a value after each name
	conds map[string]expiryCond
	// extra is set for the commands that take the time as an option (EX, PX,
	// EXAT, PXAT) or in its place the word extra.
	extra     string
	condTwice error // a second condition; nil when one may be repeated
	timeTwice error
}

func newExpirySyntax(block *blockWords, nx, xx, extra string) *expirySyntax {
	s := &expirySyntax{block: block, extra: extra}
	s.timeTwice = errors.New("ERR Only one of EX, PX, EXAT, PXAT or " + extra + " arguments can be specified")
	if nx != "" {
		s.conds = map[string]expiryCond{nx: condNX, xx: condXX}
		s.condTwice = errors.New("ERR Only one of " + xx + " or " + nx + " arguments can be specified")
	}
	return s
}

// expiryArgs is what a command was given.
type expiryArgs struct {
	block [][]byte // the names, or names and values
	cond  expiryCond
	timed bool
	at    int64 // the expiry in unix milliseconds, when timed
	extra bool
}

// expiryUnits are the options that carry a time: the milliseconds of their
// unit, and whether it counts from now.
var expiryUnits = map[string]struct {
	ms       int64
	relative bool
}{"EX": {1000, true}, "PX": {1, true}, "EXAT": {1000, false}, "PXAT": {1, false}}

func (s *expirySyntax) read(ctx *Context, args [][]byte) (expiryArgs, error) {
	var a expiryArgs
	clash := false
	for len(args) > 0 {
		word := strings.ToUpper(string(args[0]))
		unit, isTime := expiryUnits[word]
		cond, isCond := s.conds[word]
		switch {
		case word == s.block.keyword:
			if a.block != nil {
				return a, s.block.twice
			}
			var err error
			if a.block, err = s.readBlock(ctx, args[1:]); err != nil {
				return a, err
			}
			args = args[2+len(a.block):]
			continue
		case isCond:
			if a.cond != condNone && s.condTwice != nil {
				return a, s.condTwice
			}
			clash = clash || a.cond != condNone && a.cond != cond
			a.cond = cond
		case s.extra != "" && (isTime || word == s.extra):
			if a.timed || a.extra {
				return a, s.timeTwice
			}
			if !isTime {
				a.extra = true
				break
			}
			if len(args) < 2 {
				return a, errExpiryMissing
			}
			at, err := readExpiry(ctx, args[1], unit.ms, unit.relative)
			if err != nil {
				return a, err
			}
			a.timed, a.at = true, at
			args = args[1:]
		default:
			return a, errors.New("ERR unknown argument: " + string(args[0]))
		}
		args = args[1:]
	}
	if a.block == nil {
		return a, s.block.missing
	}
	if clash {
		return a, errCondsTwice
	}
	return a, nil
}

// readBlock reads the count and the names after the block's keyword.
func (s *expirySyntax) readBlock(ctx *Context, args [][]byte) ([][]byte, error) {
	badCount := s.block.badCount
	if s.extra != "" {
		badCount = s.block.badNumber
		if len(args) == 0 {
			return nil, arityError(ctx.Command)
		}
	} else if len(args) < 2 {
		return nil, s.block.short
	}
	n, ok := parseRedisInt(args[0])
	if !ok || n < 1 || n > math.MaxInt32 {
		return nil, badCount
	}
	if s.pairs {
		n *= 2
	}
	if n > int64(len(args)-1) {
		return nil, errBlockShort
	}
	return args[1 : 1+n], nil
}

// readExpiry reads a time in units of unitMS milliseconds, counted from the
// command's time when relative, as unix milliseconds.
func readExpiry(ctx *Context, arg []byte, unitMS int64, relative bool) (int64, error) {
	v, ok := parseRedisInt(arg)
	if !ok {
		return 0, ErrNotInteger
	}
	if v < 0 {
		return 0, errExpiryNegative
	}
	var from int64
	if relative {
		from = ctx.commandNow()
	}
	if v > (store.MaxHashFieldExpireMS-from)/unitMS {
		return 0, errInvalidExpireIn(strings.ToLower(ctx.Command))
	}
	at := from + v*unitMS
	if at == 0 {
		at = 1
	}
	return at, nil
}

// blockArgs are the arguments of a recorded command: the key, before, and a
// block of names.
func blockArgs(w *blockWords, key string, names []string, before ...string) [][]byte {
	args := append(cmdArgs(key), cmdArgs(before...)...)
	args = append(args, cmdArgs(w.keyword, strconv.Itoa(len(names)))...)
	return append(args, cmdArgs(names...)...)
}
