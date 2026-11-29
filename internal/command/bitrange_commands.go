package command

import (
	"errors"
	"math"
	"math/bits"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
)

var errBitRangeLimit = errors.New("ERR LIMIT can't be negative")

func registerBitRangeCommands(router *Router) {
	router.Register(&CommandDef{Name: "BITRANGEINTARRAY", Handler: cmdBITRANGEINTARRAY})
}

// cmdBITRANGEINTARRAY is Redis 8.12's BITRANGEINTARRAY key start end
// [BIT|BYTE] [LIMIT count] [ZEROS]: the offsets of the set bits (or, with
// ZEROS, the clear ones) in the range, which reads as in BITCOUNT and never
// runs past the value. With LIMIT a BIT range stops at count offsets; a BYTE
// range finishes the byte holding the last one, so the next page starts at
// the following byte.
func cmdBITRANGEINTARRAY(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	start, err := redisAtoi64(ctx.ArgString(1))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}
	end, err := redisAtoi64(ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}
	isBit, zeros := false, false
	limit := int64(math.MaxInt64)
	for j := 3; j < ctx.ArgCount(); j++ {
		opt := ctx.ArgString(j)
		more := ctx.ArgCount() - 1 - j
		switch {
		case strings.EqualFold(opt, "BIT"):
			isBit = true
		case strings.EqualFold(opt, "BYTE"):
			isBit = false
		case strings.EqualFold(opt, "LIMIT") && more > 0:
			j++
			if limit, err = redisAtoi64(ctx.ArgString(j)); err != nil {
				return ctx.WriteError(ErrNotInteger)
			}
			if limit < 0 {
				return ctx.WriteError(errBitRangeLimit)
			}
		case strings.EqualFold(opt, "ZEROS"):
			zeros = true
		default:
			return ctx.WriteError(ErrSyntaxError)
		}
	}
	var offsets []int64
	_, _, err = readBitmap(ctx, ctx.ArgString(0), func(data []byte) int64 {
		offsets = bitRangeOffsets(data, start, end, isBit, zeros, limit)
		return 0
	})
	if err != nil {
		return ctx.WriteError(err)
	}
	out := make([]*resp.Value, len(offsets))
	for i, o := range offsets {
		out[i] = resp.IntegerValue(o)
	}
	return ctx.WriteArray(out)
}

// bitRangeOffsets lists the offsets of the bits equal to !zeros in data
// within the range, as Redis 8.12's bitrangeintarrayString does.
func bitRangeOffsets(data []byte, start, end int64, isBit, zeros bool, limit int64) []int64 {
	n := int64(len(data))
	if n == 0 || (start < 0 && end < 0 && start > end) {
		return nil
	}
	total := n
	if isBit {
		total <<= 3
	}
	if start < 0 {
		start += total
	}
	if end < 0 {
		end += total
	}
	start, end = max(start, 0), max(end, 0)
	if end >= total {
		end = total - 1
	}
	if start > end || limit == 0 {
		return nil
	}
	bitStart, bitEnd := uint64(start), uint64(end)+1
	if !isBit {
		bitStart, bitEnd = uint64(start)<<3, (uint64(end)+1)<<3
	}
	stop := bitEnd // offsets at or past it are not returned
	var out []int64
	for i := bitStart >> 3; i < (bitEnd+7)>>3; i++ {
		b := data[i]
		if zeros {
			b = ^b
		}
		for b != 0 {
			pos := uint64(bits.LeadingZeros8(b))
			off := i*8 + pos
			b &^= 0x80 >> pos
			if off < bitStart {
				continue
			}
			if off >= stop {
				return out
			}
			out = append(out, int64(off))
			if int64(len(out)) == limit {
				if isBit {
					return out
				}
				stop = (off | 7) + 1
			}
		}
	}
	return out
}
