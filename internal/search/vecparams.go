package search

import (
	"math"
	"strconv"
	"strings"
)

// VecQueryType is the kind of search a vector iterator runs, which decides
// the query parameters it takes.
type VecQueryType int

const (
	// VecKNN is a KNN search over the whole vector index.
	VecKNN VecQueryType = iota
	// VecHybrid is a KNN search filtered by a subquery's iterator.
	VecHybrid
	// VecRange is a range search.
	VecRange
)

// VecParams are the parameters of a vector query that change how it runs. The
// search is exact, so EF_RUNTIME and EPSILON are only checked.
type VecParams struct {
	// Batches is set when the query asks for the batches search, by its
	// policy or by a batch size, BatchSize (0 when it gives none).
	Batches   bool
	BatchSize int
}

// vecRefusal is a kind of refusal: Redis' error code and its words, which the
// detail follows.
type vecRefusal struct{ code, text string }

var (
	vecGivenTwice  = vecRefusal{"SEARCH_PARAM_DUP", "Parameter was specified twice"}
	vecNoOption    = vecRefusal{"SEARCH_OPTION_INVALID", "Invalid option"}
	vecBadValue    = vecRefusal{"SEARCH_VALUE_BAD", "Invalid value was given"}
	vecNotFiltered = vecRefusal{"SEARCH_HYBRID_ATTR_NON_HYBRID", "hybrid query attributes were sent for a non-hybrid query"}
	vecNoPolicy    = vecRefusal{"SEARCH_HYBRID_POLICY_BAD", "invalid hybrid policy was given"}
	vecAdhocBatch  = vecRefusal{"SEARCH_ADHOC_BATCH_SIZE_IRRELEVANT", "'batch size' is irrelevant for the selected policy"}
	vecAdhocEF     = vecRefusal{"SEARCH_ADHOC_EF_RUNTIME_IRRELEVANT", "'EF_RUNTIME' is irrelevant for the selected policy"}
	vecNotRange    = vecRefusal{"SEARCH_RANGE_ATTR_NON_RANGE", "range query attributes were sent for a non-range query"}
)

func (r vecRefusal) because(detail string) error {
	return CodedError(r.code+" ", r.text+" ("+detail+")")
}

// ResolveVectorParams checks a vector query's parameters against its field's
// algorithm and the kind of search. The first that does not suit them is the
// error; a policy that rules others out is held against them at the end.
func ResolveVectorParams(spec *VectorSpec, params [][2]string, qt VecQueryType) (VecParams, error) {
	var out VecParams
	hnsw := spec.Algorithm == "HNSW"
	given := make(map[string]bool)
	adhoc := false
	for _, param := range params {
		name, value := strings.ToUpper(param[0]), param[1]
		var size int64
		whole := func() (ok bool) {
			size, ok = positiveInt(value)
			return ok
		}
		// Each rule that holds refuses the parameter.
		type rule struct {
			broken  bool
			refusal vecRefusal
			detail  string
		}
		var rules []rule
		twice := rule{given[name], vecGivenTwice, name + " was specified more than once"}
		switch name {
		case "EF_RUNTIME":
			rules = []rule{
				{!hnsw, vecNoOption, "EF_RUNTIME is only valid for HNSW indexes"},
				{qt == VecRange, vecNoOption, "EF_RUNTIME is not a valid parameter for range queries"},
				twice,
				{!whole(), vecBadValue, "EF_RUNTIME must be a positive integer"},
			}
		case "EPSILON":
			rules = []rule{
				{!hnsw, vecNoOption, "EPSILON is only valid for HNSW or SVS indexes"},
				{qt != VecRange, vecNotRange, "EPSILON is only valid for range queries"},
				twice,
				{!positiveFloat(value), vecBadValue, "EPSILON must be a positive number"},
			}
		case "BATCH_SIZE":
			rules = []rule{
				{qt != VecHybrid, vecNotFiltered, "BATCH_SIZE is only valid for hybrid queries"},
				twice,
				{!whole(), vecBadValue, "BATCH_SIZE must be a positive integer"},
			}
		case "HYBRID_POLICY":
			policy := strings.ToLower(value)
			rules = []rule{
				{qt != VecHybrid, vecNotFiltered, "HYBRID_POLICY is only valid for hybrid queries"},
				twice,
				{policy != "batches" && policy != "adhoc_bf", vecNoPolicy, "invalid value '" + CString(value) + "' for HYBRID_POLICY: expected 'batches' or 'adhoc_bf'"},
			}
		case "SEARCH_WINDOW_SIZE", "SEARCH_BUFFER_CAPACITY", "USE_SEARCH_HISTORY":
			rules = []rule{{true, vecNoOption, name + " is only valid for SVS indexes"}}
		case "RERANK":
			rules = []rule{{true, vecNoOption, "RERANK is only valid for disk-based HNSW indexes"}}
		default:
			rules = []rule{{true, vecNoOption, "Unknown query parameter: '" + param[0] + "'"}}
		}
		for _, r := range rules {
			if r.broken {
				return VecParams{}, r.refusal.because(r.detail)
			}
		}
		given[name] = true
		switch name {
		case "BATCH_SIZE":
			out.BatchSize = int(min(size, math.MaxInt32))
		case "HYBRID_POLICY":
			adhoc = strings.EqualFold(value, "adhoc_bf")
		}
	}
	switch {
	case adhoc && given["BATCH_SIZE"]:
		return VecParams{}, vecAdhocBatch.because("BATCH_SIZE is irrelevant for the 'adhoc_bf' hybrid policy")
	case adhoc && given["EF_RUNTIME"]:
		return VecParams{}, vecAdhocEF.because("EF_RUNTIME is irrelevant for the 'adhoc_bf' hybrid policy")
	}
	out.Batches = !adhoc && (given["HYBRID_POLICY"] || given["BATCH_SIZE"])
	return out, nil
}

// positiveInt reads a whole string as C does an integer: in base 16 after 0x,
// in base 8 after a 0, else in base 10. The largest one stands for an overflow.
func positiveInt(s string) (int64, bool) {
	s = strings.TrimLeftFunc(s, func(r rune) bool { return r < 0x80 && IsCSpaceByte(byte(r)) })
	s = strings.TrimPrefix(s, "+")
	base := 10
	if len(s) > 1 && s[0] == '0' {
		if base = 8; s[1]|0x20 == 'x' {
			s, base = s[2:], 16
		}
	}
	n, err := strconv.ParseUint(s, base, 63)
	return int64(n), err == nil && n > 0 && n < math.MaxInt64
}

// positiveFloat reports whether a whole string reads as a number above 0 that
// a double holds. An infinity must be spelled as one; a NaN passes.
func positiveFloat(s string) bool {
	const leastNormal = 0x1p-1022
	f, ok := CStrtod(s)
	ok = ok && !strings.Contains(s, "\x00")
	if math.IsInf(f, 1) {
		return ok && strings.ContainsAny(s, "nN")
	}
	return ok && !(f < leastNormal) && f != math.MaxFloat64
}
