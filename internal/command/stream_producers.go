package command

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
	"github.com/cachestorm/cachestorm/internal/xxh3"
)

// contentIID is the idempotent ID that XADD IDMPAUTO gives an entry: 16
// bytes that depend on the fields and values and not on their order. Redis
// gives the same, so a producer can send again to either server.
//
// Each field and value is hashed with XXH3-128 as the field, its length in 8
// bytes and the value. The halves of all hashes are added up and XORed up;
// each half of the result is its sum XOR the other half's XOR rotated by one
// bit. Numbers are little-endian.
func contentIID(pairs []store.StreamField) string {
	var sumLo, sumHi, xorLo, xorHi uint64
	var buf []byte
	for _, p := range pairs {
		buf = append(buf[:0], p.Name...)
		buf = binary.LittleEndian.AppendUint64(buf, uint64(len(p.Name)))
		buf = append(buf, p.Value...)
		h := xxh3.Hash128(buf)
		sumLo, sumHi = sumLo+h.Lo, sumHi+h.Hi
		xorLo, xorHi = xorLo^h.Lo, xorHi^h.Hi
	}
	iid := binary.LittleEndian.AppendUint64(make([]byte, 0, 16), sumLo^bits.RotateLeft64(xorHi, 1))
	return string(binary.LittleEndian.AppendUint64(iid, sumHi^bits.RotateLeft64(xorLo, 1)))
}

//nolint:staticcheck // the texts clients know
var (
	errIDMPDuration      = errors.New("ERR IDMP-DURATION must be between 1 and 86400 seconds")
	errIDMPMaxSize       = errors.New("ERR IDMP-MAXSIZE must be between 1 and 10000 entries")
	errIDMPDurationTwice = errors.New("ERR IDMP-DURATION specified multiple times")
	errIDMPMaxSizeTwice  = errors.New("ERR IDMP-MAXSIZE specified multiple times")
	errIDMPNoSetting     = errors.New("ERR At least one parameter must be specified")
	errIDMPEmptyPID      = errors.New("ERR producer ID must be non-empty")
	errIDMPEmptyIID      = errors.New("ERR idempotent ID must be non-empty")
)

// idmpSetting reads one setting of XCFGSET into value, which is 0 until then.
func idmpSetting(value *int64, arg []byte, highest int64, twice, outside error) error {
	if *value != 0 {
		return twice
	}
	n, ok := parseRedisInt(arg)
	switch {
	case !ok:
		return ErrNotInteger
	case n < 1 || n > highest:
		return outside
	}
	*value = n
	return nil
}

// cmdXCFGSET is XCFGSET key [IDMP-DURATION seconds] [IDMP-MAXSIZE count].
func cmdXCFGSET(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(arityError("xcfgset"))
	}
	stream, err := lookupStream(ctx, ctx.ArgString(0))
	if err == nil && stream == nil {
		err = errStreamNoSuchKey
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	var duration, maxSize int64
	for rest := ctx.Args[1:]; len(rest) > 0; rest = rest[2:] {
		err := error(ErrSyntaxError)
		if len(rest) > 1 {
			switch strings.ToUpper(string(rest[0])) {
			case "IDMP-DURATION":
				err = idmpSetting(&duration, rest[1], 86400, errIDMPDurationTwice, errIDMPDuration)
			case "IDMP-MAXSIZE":
				err = idmpSetting(&maxSize, rest[1], 10000, errIDMPMaxSizeTwice, errIDMPMaxSize)
			}
		}
		if err != nil {
			return ctx.WriteError(err)
		}
	}
	if duration == 0 && maxSize == 0 {
		return ctx.WriteError(errIDMPNoSetting)
	}
	if !stream.ConfigureIDMP(duration, maxSize) {
		ctx.PropagateAs()
	}
	return ctx.WriteOK()
}

// cmdXIDMPRECORD is XIDMPRECORD key pid iid id: the stream is told which
// entry a producer's idempotent ID became, as the AOF does to restore it.
func cmdXIDMPRECORD(ctx *Context) error {
	if ctx.ArgCount() != 4 {
		return ctx.WriteError(arityError("xidmprecord"))
	}
	id, err := store.ParseStreamID(ctx.ArgString(3), 0)
	if err != nil {
		return ctx.WriteError(err)
	}
	pid, iid := ctx.ArgString(1), ctx.ArgString(2)
	if pid == "" {
		return ctx.WriteError(errIDMPEmptyPID)
	}
	if iid == "" {
		return ctx.WriteError(errIDMPEmptyIID)
	}
	stream, err := lookupStream(ctx, ctx.ArgString(0))
	if err == nil && stream == nil {
		err = errStreamNoSuchKey
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	changed, err := stream.IDMPRecord(pid, iid, id, ctx.nowMS(), ctx.FromMaster || ctx.Replaying)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !changed {
		ctx.PropagateAs()
	}
	return ctx.WriteOK()
}

// idmpInfoFields is what XINFO STREAM tells of a stream's producers. A
// stream without IDMP lists nothing: Redis 8.6 lists the fields for every
// stream, but clients older than it fail on fields they do not know.
func idmpInfoFields(ctx *Context, stream *store.StreamValue) []*resp.Value {
	m := stream.DescribeIDMP(ctx.nowMS())
	if m == nil {
		return nil
	}
	iids := 0
	for _, p := range m.Producers {
		iids += len(p.Entries)
	}
	var out []*resp.Value
	field := func(name string, n int64) { out = append(out, resp.BulkString(name), resp.IntegerValue(n)) }
	field("idmp-duration", m.Duration)
	field("idmp-maxsize", m.MaxSize)
	field("pids-tracked", int64(len(m.Producers)))
	field("iids-tracked", int64(iids))
	field("iids-added", m.Added)
	field("iids-duplicates", m.Duplicates)
	return out
}
