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

// VecParams are a vector query's resolved runtime parameters.
type VecParams struct {
	EfRuntime int64
	Epsilon   float64
	BatchSize int64
	// Policy is 0 when not given, else vecPolicyBatches or vecPolicyAdhoc.
	Policy int
}

const (
	vecPolicyBatches = 1
	vecPolicyAdhoc   = 2
)

// Batches reports whether the BATCHES policy was asked for.
func (p VecParams) Batches() bool { return p.Policy == vecPolicyBatches }

// Adhoc reports whether the ADHOC_BF policy was asked for.
func (p VecParams) Adhoc() bool { return p.Policy == vecPolicyAdhoc }

// The resolver's failures, as RediSearch reports them: a code, its default
// message, and the vector library's own words after it.
var (
	vecErrDup      = [2]string{"SEARCH_PARAM_DUP", "Parameter was specified twice"}
	vecErrUnknown  = [2]string{"SEARCH_OPTION_INVALID", "Invalid option"}
	vecErrBadVal   = [2]string{"SEARCH_VALUE_BAD", "Invalid value was given"}
	vecErrNHybrid  = [2]string{"SEARCH_HYBRID_ATTR_NON_HYBRID", "hybrid query attributes were sent for a non-hybrid query"}
	vecErrPolicy   = [2]string{"SEARCH_HYBRID_POLICY_BAD", "invalid hybrid policy was given"}
	vecErrAdhocBS  = [2]string{"SEARCH_ADHOC_BATCH_SIZE_IRRELEVANT", "'batch size' is irrelevant for the selected policy"}
	vecErrAdhocEF  = [2]string{"SEARCH_ADHOC_EF_RUNTIME_IRRELEVANT", "'EF_RUNTIME' is irrelevant for the selected policy"}
	vecErrNonRange = [2]string{"SEARCH_RANGE_ATTR_NON_RANGE", "range query attributes were sent for a non-range query"}
)

func vecResolveErr(kind [2]string, detail string) error {
	// The library formats its message into a 256-byte buffer.
	if len(detail) > 255 {
		detail = detail[:255]
	}
	return CodedError(kind[0]+" ", kind[1]+" ("+detail+")")
}

// ResolveVectorParams checks a vector query's parameters against its
// field's algorithm and the kind of search, as VectorSimilarity 8.12's
// VecSimIndex_ResolveParams does, in order: the first that fails is the
// error.
func ResolveVectorParams(spec *VectorSpec, params [][2]string, qt VecQueryType) (VecParams, error) {
	var p VecParams
	hnsw, svs := spec.Algorithm == "HNSW", spec.Algorithm == "SVS-VAMANA"
	var windowSize, bufferCapacity int64
	var historySet bool
	for _, raw := range params {
		name := CString(raw[0])
		switch {
		case strings.EqualFold(name, "EF_RUNTIME"):
			switch {
			case !hnsw:
				return p, vecResolveErr(vecErrUnknown, "EF_RUNTIME is only valid for HNSW indexes")
			case qt == VecRange:
				return p, vecResolveErr(vecErrUnknown, "EF_RUNTIME is not a valid parameter for range queries")
			case p.EfRuntime != 0:
				return p, vecResolveErr(vecErrDup, "EF_RUNTIME was specified more than once")
			}
			n, ok := vecPositiveInt(raw[1])
			if !ok {
				return p, vecResolveErr(vecErrBadVal, "EF_RUNTIME must be a positive integer")
			}
			p.EfRuntime = n
		case strings.EqualFold(name, "EPSILON"):
			switch {
			case !hnsw && !svs:
				return p, vecResolveErr(vecErrUnknown, "EPSILON is only valid for HNSW or SVS indexes")
			case qt != VecRange:
				return p, vecResolveErr(vecErrNonRange, "EPSILON is only valid for range queries")
			case p.Epsilon != 0:
				return p, vecResolveErr(vecErrDup, "EPSILON was specified more than once")
			}
			f, ok := vecPositiveFloat(raw[1])
			if !ok {
				return p, vecResolveErr(vecErrBadVal, "EPSILON must be a positive number")
			}
			p.Epsilon = f
		case strings.EqualFold(name, "RERANK"):
			// Only disk-based HNSW indexes take it.
			return p, vecResolveErr(vecErrUnknown, "RERANK is only valid for disk-based HNSW indexes")
		case strings.EqualFold(name, "BATCH_SIZE"):
			switch {
			case qt != VecHybrid:
				return p, vecResolveErr(vecErrNHybrid, "BATCH_SIZE is only valid for hybrid queries")
			case p.BatchSize != 0:
				return p, vecResolveErr(vecErrDup, "BATCH_SIZE was specified more than once")
			}
			n, ok := vecPositiveInt(raw[1])
			if !ok {
				return p, vecResolveErr(vecErrBadVal, "BATCH_SIZE must be a positive integer")
			}
			p.BatchSize = n
		case strings.EqualFold(name, "HYBRID_POLICY"):
			switch {
			case qt != VecHybrid:
				return p, vecResolveErr(vecErrNHybrid, "HYBRID_POLICY is only valid for hybrid queries")
			case p.Policy != 0:
				return p, vecResolveErr(vecErrDup, "HYBRID_POLICY was specified more than once")
			}
			v := CString(raw[1])
			switch {
			case strings.EqualFold(v, "batches"):
				p.Policy = vecPolicyBatches
			case strings.EqualFold(v, "adhoc_bf"):
				p.Policy = vecPolicyAdhoc
			default:
				return p, vecResolveErr(vecErrPolicy, "invalid value '"+v+"' for HYBRID_POLICY: expected 'batches' or 'adhoc_bf'")
			}
		case strings.EqualFold(name, "SEARCH_WINDOW_SIZE"), strings.EqualFold(name, "SEARCH_BUFFER_CAPACITY"):
			pname := strings.ToUpper(name)
			slot := &windowSize
			if pname == "SEARCH_BUFFER_CAPACITY" {
				slot = &bufferCapacity
			}
			switch {
			case !svs:
				return p, vecResolveErr(vecErrUnknown, pname+" is only valid for SVS indexes")
			case *slot != 0:
				return p, vecResolveErr(vecErrDup, pname+" was specified more than once")
			}
			n, ok := vecPositiveInt(raw[1])
			if !ok {
				return p, vecResolveErr(vecErrBadVal, pname+" must be a positive integer")
			}
			*slot = n
		case strings.EqualFold(name, "USE_SEARCH_HISTORY"):
			switch {
			case !svs:
				return p, vecResolveErr(vecErrUnknown, "USE_SEARCH_HISTORY is only valid for SVS indexes")
			case historySet:
				return p, vecResolveErr(vecErrDup, "USE_SEARCH_HISTORY was specified more than once")
			}
			switch strings.ToUpper(raw[1]) {
			case "ON", "OFF":
				// AUTO is the unset value, so giving it leaves the
				// parameter free to be given again.
				historySet = true
			case "AUTO":
			default:
				return p, vecResolveErr(vecErrBadVal, "USE_SEARCH_HISTORY must be one of: ON, OFF, AUTO")
			}
		default:
			return p, vecResolveErr(vecErrUnknown, "Unknown query parameter: '"+name+"'")
		}
	}
	if p.Policy == vecPolicyAdhoc && p.BatchSize > 0 {
		return p, vecResolveErr(vecErrAdhocBS, "BATCH_SIZE is irrelevant for the 'adhoc_bf' hybrid policy")
	}
	if p.Policy == vecPolicyAdhoc && hnsw && p.EfRuntime > 0 {
		return p, vecResolveErr(vecErrAdhocEF, "EF_RUNTIME is irrelevant for the 'adhoc_bf' hybrid policy")
	}
	if svs && windowSize != 0 && bufferCapacity != 0 && bufferCapacity < windowSize {
		return p, CodedError("SEARCH_VALUE_BAD ", "Error parsing vector similarity parameters: SEARCH_BUFFER_CAPACITY must not be smaller than SEARCH_WINDOW_SIZE ("+strconv.FormatInt(bufferCapacity, 10)+" < "+strconv.FormatInt(windowSize, 10)+")")
	}
	return p, nil
}

// vecPositiveInt is the vector library's positive integer: C's strtoll in
// base 0 over the whole value, above 0 and below LLONG_MAX.
func vecPositiveInt(s string) (int64, bool) {
	i := 0
	for i < len(s) && IsCSpaceByte(s[i]) {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	base := uint64(10)
	switch {
	case i+2 < len(s) && s[i] == '0' && (s[i+1] == 'x' || s[i+1] == 'X') && hexDigit(s[i+2]) >= 0:
		base, i = 16, i+2
	case i < len(s) && s[i] == '0':
		base = 8
	}
	start := i
	var v uint64
	over := false
	for i < len(s) {
		d := hexDigit(s[i])
		if d < 0 || uint64(d) >= base {
			break
		}
		if v > (math.MaxUint64-uint64(d))/base {
			over = true
		} else {
			v = v*base + uint64(d)
		}
		i++
	}
	if i == start || i != len(s) || neg || over || v >= math.MaxInt64 || v == 0 {
		return 0, false
	}
	return int64(v), true
}

func hexDigit(c byte) int {
	switch {
	case '0' <= c && c <= '9':
		return int(c - '0')
	case 'a' <= c && c <= 'f':
		return int(c-'a') + 10
	case 'A' <= c && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// vecPositiveFloat is the vector library's positive number: C's strtod over
// the whole value, above 0, finite unless spelled infinite, not DBL_MAX,
// and not out of range. NaN passes, as no comparison refuses it.
func vecPositiveFloat(s string) (float64, bool) {
	if s == "" || CString(s) != s {
		return 0, false
	}
	f, ok := CStrtod(s)
	if !ok || f <= 0 || f == math.MaxFloat64 {
		return 0, false
	}
	body := strings.ToLower(strings.TrimLeft(strings.TrimLeft(s, " \t\n\v\f\r"), "+"))
	if math.IsInf(f, 1) && !strings.HasPrefix(body, "inf") {
		// An overflow (ERANGE).
		return 0, false
	}
	if f < 0x1p-1022 && !strings.HasPrefix(body, "0x") {
		// An underflow to a subnormal (ERANGE).
		return 0, false
	}
	return f, true
}
