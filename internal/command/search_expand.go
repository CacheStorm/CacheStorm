package command

import (
	"math"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// expandJSONMatches is FORMAT EXPAND's value of a path's matches: an array
// of them as RESP3 values.
func expandJSONMatches(ms []*store.JNode) *resp.Value {
	out := make([]*resp.Value, len(ms))
	for i, m := range ms {
		out[i] = expandJSON(m)
	}
	return resp.ArrayValue(out)
}

// expandNumber is a number as RediSearch's expanded reply sends it
// (replyRSValue): an integer when it is whole and fits one, else a double.
func expandNumber(f float64) *resp.Value {
	if f >= -0x1p63 && f < 0x1p63 && f == math.Trunc(f) {
		return resp.IntegerValue(int64(f))
	}
	return resp.DoubleValue(fpconvDtoa(f))
}

// expandJSON is a JSON value as RediSearch's expanded reply sends it:
// objects as maps, arrays as arrays, booleans and whole numbers as
// integers, other numbers as doubles.
func expandJSON(n *store.JNode) *resp.Value {
	switch n.Kind {
	case store.JNull:
		return resp.NullBulkString()
	case store.JBool:
		if n.Bool() {
			return resp.IntegerValue(1)
		}
		return resp.IntegerValue(0)
	case store.JInt:
		return resp.IntegerValue(n.Int())
	case store.JUint:
		if n.Uint() <= math.MaxInt64 {
			return resp.IntegerValue(int64(n.Uint()))
		}
		return resp.DoubleValue(fpconvDtoa(float64(n.Uint())))
	case store.JFloat:
		return resp.DoubleValue(fpconvDtoa(n.Float()))
	case store.JString:
		return resp.BulkString(n.Str())
	case store.JArray:
		return expandJSONMatches(n.Arr())
	}
	pairs := make([]*resp.Value, 0, 2*len(n.Keys()))
	for i, k := range n.Keys() {
		pairs = append(pairs, resp.BulkString(k), expandJSON(n.Vals()[i]))
	}
	return resp.PairsValue(pairs)
}

// expandFormat marks a RESP3 reply's format EXPAND.
func expandFormat(v *resp.Value, expand bool) *resp.Value {
	if !expand || v.Type != resp.TypeMap {
		return v
	}
	for i := 0; i+1 < len(v.Array); i += 2 {
		if v.Array[i].Str == "format" {
			v.Array[i+1] = resp.SimpleString("EXPAND")
		}
	}
	return v
}
