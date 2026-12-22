package command

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
	"github.com/cachestorm/cachestorm/internal/vectorset"
)

// RegisterVectorSetCommands adds the commands of Redis 8's vector sets, with
// its replies, errors and defaults.
func RegisterVectorSetCommands(router *Router) {
	for name, h := range map[string]func(*Context) error{
		"VADD": cmdVADD, "VREM": cmdVREM, "VSIM": cmdVSIM, "VDIM": cmdVDIM,
		"VCARD": cmdVCARD, "VEMB": cmdVEMB, "VLINKS": cmdVLINKS, "VINFO": cmdVINFO,
		"VSETATTR": cmdVSETATTR, "VGETATTR": cmdVGETATTR, "VRANDMEMBER": cmdVRANDMEMBER,
		"VISMEMBER": cmdVISMEMBER, "VRANGE": cmdVRANGE,
	} {
		router.Register(&CommandDef{Name: name, Handler: h})
	}
}

const (
	vsetDefaultBuildEF  = 200
	vsetDefaultSearchEF = 100
	vsetDefaultCount    = 10
)

var (
	errVsetVector = errors.New("ERR invalid vector specification")
)

func getVectorSet(ctx *Context, key string) (*store.VectorSetValue, error) {
	v, _, err := lookupValue[*store.VectorSetValue](ctx, key)
	return v, err
}

// vsetBool replies a boolean, an integer for RESP2.
func vsetBool(ctx *Context, b bool) error {
	return ctx.WriteValue(resp.BooleanValue(b))
}

func vsetDouble(f float64) *resp.Value {
	return resp.DoubleValue(formatZScore(f))
}

// parseVsetDouble reads a number, which may not follow white space.
func parseVsetDouble(b []byte) (float64, bool) {
	if len(b) == 0 || strings.IndexByte(" \t\n\r\v\f", b[0]) >= 0 {
		return 0, false
	}
	return parseZScore(string(b))
}

// parseVsetVector reads FP32 blob or VALUES n v1 ... vn from args and returns
// the vector and the number of arguments it took.
func parseVsetVector(args [][]byte) (vec []float32, used int, ok bool) {
	if len(args) < 2 {
		return nil, 0, false
	}
	switch strings.ToUpper(string(args[0])) {
	case "FP32":
		blob := args[1]
		if len(blob) == 0 || len(blob)%4 != 0 || len(blob)/4 > store.MaxVectorDim {
			return nil, 0, false
		}
		for ; len(blob) > 0; blob = blob[4:] {
			vec = append(vec, math.Float32frombits(binary.LittleEndian.Uint32(blob)))
		}
		return vec, 2, true
	case "VALUES":
		n, valid := parseRedisInt(args[1])
		if !valid || n < 1 || n > store.MaxVectorDim || n > int64(len(args)-2) {
			return nil, 0, false
		}
		for _, arg := range args[2 : 2+n] {
			f, valid := parseVsetDouble(arg)
			if !valid {
				return nil, 0, false
			}
			vec = append(vec, float32(f))
		}
		return vec, 2 + int(n), true
	}
	return nil, 0, false
}

// parseVsetReduce reads the REDUCE dim that may stand before VADD's vector.
func parseVsetReduce(args [][]byte) (dim int64, used int, ok bool) {
	if len(args) < 3 || !strings.EqualFold(string(args[0]), "REDUCE") {
		return 0, 0, true
	}
	dim, ok = parseRedisInt(args[1])
	return dim, 2, ok && dim > 0
}

// VADD key [REDUCE dim] FP32|VALUES vector element [CAS] [NOQUANT|Q8|BIN]
// [EF n] [SETATTR attrs] [M n]
func cmdVADD(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError("vadd"))
	}
	key := ctx.ArgString(0)
	wide, consumed, ok := parseVsetReduce(ctx.Args[1:])
	if !ok {
		return ctx.WriteError(errVsetVector)
	}
	vec, used, ok := parseVsetVector(ctx.Args[1+consumed:])
	if !ok || wide > int64(len(vec)) {
		return ctx.WriteError(errVsetVector)
	}
	reduce := uint32(wide)
	consumed += used
	if ctx.ArgCount()-1-consumed < 1 {
		return ctx.WriteError(arityError("vadd"))
	}
	ef := int64(vsetDefaultBuildEF)
	m := int64(vectorset.DefaultM)
	quant := vectorset.QuantQ8
	var attr []byte
	for j := 1 + consumed + 1; j < ctx.ArgCount(); j++ {
		opt := ctx.ArgString(j)
		switch {
		case strings.EqualFold(opt, "CAS"):
		case strings.EqualFold(opt, "EF") && j+1 < ctx.ArgCount():
			n, valid := parseRedisInt(ctx.Arg(j + 1))
			if !valid || n <= 0 || n > 1000000 {
				return ctx.WriteError(errors.New("ERR invalid EF"))
			}
			ef = n
			j++
		case strings.EqualFold(opt, "M") && j+1 < ctx.ArgCount():
			n, valid := parseRedisInt(ctx.Arg(j + 1))
			if !valid || n < vectorset.MinM || n > vectorset.MaxM {
				return ctx.WriteError(errors.New("ERR invalid M"))
			}
			m = n
			j++
		case strings.EqualFold(opt, "SETATTR") && j+1 < ctx.ArgCount():
			attr = ctx.Arg(j + 1)
			if attr == nil {
				attr = []byte{}
			}
			j++
		case strings.EqualFold(opt, "NOQUANT"):
			quant = vectorset.QuantNone
		case strings.EqualFold(opt, "BIN"):
			quant = vectorset.QuantBin
		case strings.EqualFold(opt, "Q8"):
			quant = vectorset.QuantQ8
		default:
			return ctx.WriteError(errors.New("ERR invalid option after element"))
		}
	}
	elem := ctx.ArgString(1 + consumed)
	v, err := getVectorSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	dim := uint32(len(vec))
	if v == nil {
		setDim := dim
		if reduce != 0 {
			setDim = reduce
		}
		v = store.NewVectorSet(setDim, quant, uint32(m))
		if reduce != 0 {
			v.Proj = store.ProjectionMatrix(dim, reduce)
			v.ProjInput = dim
			vec = v.Project(vec)
		}
		v.Insert(elem, vec, attr, int(ef))
		if err := ctx.Store.Set(key, v, store.SetOptions{}); err != nil {
			return ctx.WriteError(err)
		}
		return vsetBool(ctx, true)
	}
	v.Lock()
	defer v.Unlock()
	ix := v.Index
	switch {
	case ix.Quant() != quant:
		return ctx.WriteError(errors.New("ERR asked quantization mismatch with existing vector set"))
	case ix.M() != uint32(m):
		return ctx.WriteError(errors.New("ERR asked M value mismatch with existing vector set"))
	case v.Proj == nil && ix.Dim() != dim || v.Proj != nil && ix.Dim() != reduce:
		return ctx.WriteError(fmt.Errorf("ERR Vector dimension mismatch - got %d but set has %d", dim, ix.Dim()))
	}
	if reduce != 0 && v.Proj == nil {
		return ctx.WriteError(errors.New("ERR cannot add projection to existing set without projection"))
	}
	if v.Proj != nil {
		if dim != v.ProjInput {
			return ctx.WriteError(fmt.Errorf("ERR Input dimension mismatch for projection - got %d but projection expects %d", dim, v.ProjInput))
		}
		vec = v.Project(vec)
	}
	// Redis replicates only an added element; an update changes the vector
	// and attributes too, so it is recorded as well.
	return vsetBool(ctx, v.Insert(elem, vec, attr, int(ef)))
}

// VSIM key ELE|FP32|VALUES vector-or-element [WITHSCORES] [WITHATTRIBS]
// [COUNT n] [EPSILON d] [EF n] [FILTER expr] [FILTER-EF n] [TRUTH] [NOTHREAD]
func cmdVSIM(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError("vsim"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		return ctx.WriteArray([]*resp.Value{})
	}
	v.RLock()
	defer v.RUnlock()
	ix := v.Index
	var vec []float32
	vectorArgs := 2
	if strings.EqualFold(ctx.ArgString(1), "ELE") {
		n, ok := v.Elems[ctx.ArgString(2)]
		if !ok {
			return ctx.WriteError(errors.New("ERR element not found in set"))
		}
		vec = ix.Vector(n)
	} else {
		var ok bool
		if vec, vectorArgs, ok = parseVsetVector(ctx.Args[1:]); !ok {
			return ctx.WriteError(errVsetVector)
		}
		if v.Proj != nil && uint32(len(vec)) != ix.Dim() {
			if uint32(len(vec)) != v.ProjInput {
				return ctx.WriteError(fmt.Errorf("ERR Input dimension mismatch for projection - got %d but projection expects %d", len(vec), v.ProjInput))
			}
			vec = v.Project(vec)
		}
	}
	if uint32(len(vec)) != ix.Dim() {
		return ctx.WriteError(fmt.Errorf("ERR Vector dimension mismatch - got %d but set has %d", len(vec), ix.Dim()))
	}
	withScores, withAttribs, truth := false, false, false
	count, ef, filterEF := int64(vsetDefaultCount), int64(0), int64(0)
	epsilon := float32(2.0)
	var filter *vectorset.Expr
	for j := 1 + vectorArgs; j < ctx.ArgCount(); {
		opt := ctx.ArgString(j)
		more := j+1 < ctx.ArgCount()
		switch {
		case strings.EqualFold(opt, "WITHSCORES"):
			withScores = true
			j++
		case strings.EqualFold(opt, "WITHATTRIBS"):
			withAttribs = true
			j++
		case strings.EqualFold(opt, "TRUTH"):
			truth = true
			j++
		case strings.EqualFold(opt, "NOTHREAD"):
			j++
		case strings.EqualFold(opt, "COUNT") && more:
			n, ok := parseRedisInt(ctx.Arg(j + 1))
			if !ok || n <= 0 {
				return ctx.WriteError(errors.New("ERR invalid COUNT"))
			}
			count = n
			j += 2
		case strings.EqualFold(opt, "EPSILON") && more:
			f, ok := parseVsetDouble(ctx.Arg(j + 1))
			if !ok || f <= 0 {
				return ctx.WriteError(errors.New("ERR invalid EPSILON"))
			}
			epsilon = float32(f)
			j += 2
		case strings.EqualFold(opt, "EF") && more:
			n, ok := parseRedisInt(ctx.Arg(j + 1))
			if !ok || n <= 0 || n > 1000000 {
				return ctx.WriteError(errors.New("ERR invalid EF"))
			}
			ef = n
			j += 2
		case strings.EqualFold(opt, "FILTER-EF") && more:
			n, ok := parseRedisInt(ctx.Arg(j + 1))
			if !ok || n <= 0 {
				return ctx.WriteError(errors.New("ERR invalid FILTER-EF"))
			}
			filterEF = n
			j += 2
		case strings.EqualFold(opt, "FILTER") && more:
			src := ctx.ArgString(j + 1)
			e, errpos := vectorset.Compile(src)
			if e == nil {
				if errpos >= len(src) {
					errpos = 0
				}
				near := strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimRight(src[errpos:], "\r\n"))
				return ctx.WriteError(errors.New("ERR syntax error in FILTER expression near: " + near))
			}
			filter = e
			j += 2
		default:
			return ctx.WriteError(errors.New("ERR syntax error in VSIM command"))
		}
	}
	size := int64(ix.Len())
	if filterEF == 0 {
		filterEF = min(count, size) * 100
	}
	if ef == 0 {
		ef = vsetDefaultSearchEF
	}
	ef = min(max(ef, count), size)
	var match func(any) bool
	if filter != nil {
		match = func(value any) bool {
			e := value.(*store.VectorElem)
			return e.Attr != nil && filter.Match(e.Attr)
		}
	}
	var nodes []*vectorset.Node
	var dists []float32
	if truth {
		nodes, dists = ix.Exact(vec, int(ef), match)
	} else {
		nodes, dists = ix.Search(vec, int(ef), match, int(min(filterEF, math.MaxInt32)))
	}
	resp3 := ctx.Writer.IsRESP3()
	var out []*resp.Value
	for i := 0; i < len(nodes) && int64(i) < count; i++ {
		if dists[i]/2 > epsilon {
			break
		}
		e := nodes[i].Value.(*store.VectorElem)
		out = append(out, resp.BulkString(e.Name))
		var props []*resp.Value
		if withScores {
			props = append(props, vsetDouble(1.0-float64(dists[i])/2.0))
		}
		if withAttribs {
			if e.Attr != nil {
				props = append(props, resp.BulkBytes(e.Attr))
			} else {
				props = append(props, resp.NullBulkString())
			}
		}
		switch {
		case resp3 && len(props) == 2:
			out = append(out, resp.ArrayValue(props))
		default:
			out = append(out, props...)
		}
	}
	if resp3 && (withScores || withAttribs) {
		return ctx.WriteValue(resp.PairsValue(out))
	}
	return ctx.WriteArray(out)
}

func cmdVDIM(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError("vdim"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		return ctx.WriteError(errors.New("ERR key does not exist"))
	}
	return ctx.WriteInteger(int64(v.Index.Dim()))
}

func cmdVCARD(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError("vcard"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		return ctx.WriteInteger(0)
	}
	return ctx.WriteInteger(int64(v.Len()))
}

func cmdVREM(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError("vrem"))
	}
	key := ctx.ArgString(0)
	v, err := getVectorSet(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		ctx.PropagateAs()
		return vsetBool(ctx, false)
	}
	v.Lock()
	removed := v.Remove(ctx.ArgString(1))
	empty := len(v.Elems) == 0
	v.Unlock()
	if !removed {
		ctx.PropagateAs()
		return vsetBool(ctx, false)
	}
	if empty {
		ctx.Store.Delete(key)
	}
	return vsetBool(ctx, true)
}

func cmdVEMB(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError("vemb"))
	}
	raw := false
	for j := 2; j < ctx.ArgCount(); j++ {
		if !strings.EqualFold(ctx.ArgString(j), "raw") {
			return ctx.WriteError(errors.New("ERR invalid option"))
		}
		raw = true
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		return ctx.WriteNull()
	}
	v.RLock()
	defer v.RUnlock()
	n, ok := v.Elems[ctx.ArgString(1)]
	if !ok {
		return ctx.WriteNull()
	}
	if raw {
		out := []*resp.Value{resp.SimpleString(vsetQuantName(v.Index.Quant())), resp.BulkBytes(v.Index.Raw(n)), vsetDouble(float64(n.L2()))}
		if v.Index.Quant() == vectorset.QuantQ8 {
			out = append(out, vsetDouble(float64(n.QRange())))
		}
		return ctx.WriteArray(out)
	}
	vec := v.Index.Vector(n)
	out := make([]*resp.Value, len(vec))
	for i, f := range vec {
		out[i] = vsetDouble(float64(f))
	}
	return ctx.WriteArray(out)
}

func vsetQuantName(q vectorset.Quant) string {
	switch q {
	case vectorset.QuantNone:
		return "f32"
	case vectorset.QuantQ8:
		return "int8"
	case vectorset.QuantBin:
		return "bin"
	}
	return "unknown"
}

func cmdVSETATTR(ctx *Context) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError("vsetattr"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		ctx.PropagateAs()
		return vsetBool(ctx, false)
	}
	v.Lock()
	ok := v.SetAttr(ctx.ArgString(1), ctx.Arg(2))
	v.Unlock()
	if !ok {
		ctx.PropagateAs()
	}
	return vsetBool(ctx, ok)
}

func cmdVGETATTR(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError("vgetattr"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		return ctx.WriteNull()
	}
	v.RLock()
	defer v.RUnlock()
	n, ok := v.Elems[ctx.ArgString(1)]
	if !ok || n.Value.(*store.VectorElem).Attr == nil {
		return ctx.WriteNull()
	}
	return ctx.WriteBulkBytes(n.Value.(*store.VectorElem).Attr)
}

func cmdVLINKS(ctx *Context) error {
	if ctx.ArgCount() < 2 || ctx.ArgCount() > 3 {
		return ctx.WriteError(arityError("vlinks"))
	}
	withScores := ctx.ArgCount() == 3
	if withScores && !strings.EqualFold(ctx.ArgString(2), "WITHSCORES") {
		return ctx.WriteError(arityError("vlinks"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		return ctx.WriteNull()
	}
	v.RLock()
	defer v.RUnlock()
	n, ok := v.Elems[ctx.ArgString(1)]
	if !ok {
		return ctx.WriteNull()
	}
	levels := make([]*resp.Value, 0, n.Level()+1)
	for l := int(n.Level()); l >= 0; l-- {
		links := v.Index.Links(n, uint32(l))
		items := make([]*resp.Value, 0, len(links)*2)
		for _, link := range links {
			items = append(items, resp.BulkString(link.Value.(*store.VectorElem).Name))
			if withScores {
				d := v.Index.Distance(n, link)
				items = append(items, vsetDouble(float64(float32(1.0-float64(d)/2.0))))
			}
		}
		if withScores {
			levels = append(levels, resp.PairsValue(items))
		} else {
			levels = append(levels, resp.ArrayValue(items))
		}
	}
	return ctx.WriteArray(levels)
}

func cmdVINFO(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError("vinfo"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		return ctx.WriteNullArray()
	}
	v.RLock()
	defer v.RUnlock()
	ix := v.Index
	return ctx.WriteValue(resp.PairsValue([]*resp.Value{
		resp.SimpleString("quant-type"), resp.SimpleString(vsetQuantName(ix.Quant())),
		resp.SimpleString("hnsw-m"), resp.IntegerValue(int64(ix.M())),
		resp.SimpleString("vector-dim"), resp.IntegerValue(int64(ix.Dim())),
		resp.SimpleString("projection-input-dim"), resp.IntegerValue(int64(v.ProjInput)),
		resp.SimpleString("size"), resp.IntegerValue(int64(ix.Len())),
		resp.SimpleString("max-level"), resp.IntegerValue(int64(ix.MaxLevel())),
		resp.SimpleString("attributes-count"), resp.IntegerValue(int64(v.NumAttribs)),
		resp.SimpleString("vset-uid"), resp.IntegerValue(int64(v.UID)),
		resp.SimpleString("hnsw-max-node-uid"), resp.IntegerValue(int64(ix.LastID())),
	}))
}

func cmdVRANDMEMBER(ctx *Context) error {
	if ctx.ArgCount() != 1 && ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError("vrandmember"))
	}
	withCount := ctx.ArgCount() == 2
	count := int64(1)
	if withCount {
		n, ok := parseRedisInt(ctx.Arg(1))
		if !ok {
			return ctx.WriteError(errors.New("ERR COUNT value is not an integer"))
		}
		if n == 0 {
			return ctx.WriteArray([]*resp.Value{})
		}
		count = n
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	var nodes []*vectorset.Node
	if v != nil {
		v.RLock()
		defer v.RUnlock()
		nodes = v.Index.Nodes()
	}
	if len(nodes) == 0 {
		if withCount {
			return ctx.WriteArray([]*resp.Value{})
		}
		return ctx.WriteNull()
	}
	name := func(i int) *resp.Value { return resp.BulkString(nodes[i].Value.(*store.VectorElem).Name) }
	if !withCount {
		return ctx.WriteValue(name(rand.IntN(len(nodes))))
	}
	if count < 0 {
		if count < -1<<24 {
			return ctx.WriteError(errors.New("ERR value is out of range"))
		}
		out := make([]*resp.Value, -count)
		for i := range out {
			out[i] = name(rand.IntN(len(nodes)))
		}
		return ctx.WriteArray(out)
	}
	// The first of a shuffle, keeping only the positions it moved.
	out := make([]*resp.Value, min(count, int64(len(nodes))))
	moved := map[int]int{}
	at := func(i int) int {
		if j, ok := moved[i]; ok {
			return j
		}
		return i
	}
	for i := range out {
		j := i + rand.IntN(len(nodes)-i)
		out[i] = name(at(j))
		moved[j] = at(i)
	}
	return ctx.WriteArray(out)
}

func cmdVISMEMBER(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError("vismember"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if v == nil {
		return vsetBool(ctx, false)
	}
	v.RLock()
	_, ok := v.Elems[ctx.ArgString(1)]
	v.RUnlock()
	return vsetBool(ctx, ok)
}

// vsetBound reads one end of a VRANGE: open, for "-" and "+", or a name to
// start or stop at, or just next to.
func vsetBound(s string) (name string, inclusive, open, ok bool) {
	switch {
	case s == "-" || s == "+":
		return "", false, true, true
	case len(s) > 1 && (s[0] == '[' || s[0] == '('):
		return s[1:], s[0] == '[', false, true
	}
	return "", false, false, false
}

// cmdVRANGE is VRANGE key start end [count]: the elements in a range of byte
// order, at most count of them unless it is negative.
func cmdVRANGE(ctx *Context) error {
	if n := ctx.ArgCount(); n < 3 || n > 4 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	count := int64(-1)
	if ctx.ArgCount() == 4 {
		var err error
		if count, err = redisAtoi64(ctx.ArgString(3)); err != nil {
			return ctx.WriteError(errors.New("ERR invalid COUNT value"))
		}
	}
	from, fromIncl, first, ok := vsetBound(ctx.ArgString(1))
	if !ok {
		return ctx.WriteError(errors.New("ERR invalid start range format"))
	}
	to, toIncl, last, ok := vsetBound(ctx.ArgString(2))
	if !ok {
		return ctx.WriteError(errors.New("ERR invalid end range format"))
	}
	if ctx.ArgString(1) == "+" || ctx.ArgString(2) == "-" {
		return ctx.WriteError(errors.New("ERR '-' can only be used as first argument, '+' only as second"))
	}
	v, err := getVectorSet(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	var names []string
	if v != nil && count != 0 {
		v.RLock()
		for name := range v.Elems {
			if (first || name > from || fromIncl && name == from) && (last || name < to || toIncl && name == to) {
				names = append(names, name)
			}
		}
		v.RUnlock()
	}
	sort.Strings(names)
	if count > 0 && int64(len(names)) > count {
		names = names[:count]
	}
	out := make([]*resp.Value, len(names))
	for i, name := range names {
		out[i] = resp.BulkString(name)
	}
	return ctx.WriteArray(out)
}
