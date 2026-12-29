package command

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// The JSON commands follow RedisJSON, the module built into Redis 8: a path
// starting with $ is JSONPath and answers per match, any other path is the
// legacy syntax and answers for its first match. Replies and error texts
// were checked against Redis 8.2; some of RedisJSON's carry no ERR prefix.

//nolint:staticcheck // RedisJSON's reply texts
var (
	errJSONWrongKeyType   = errors.New("Existing key has wrong Redis type")
	errJSONNoKey          = errors.New("ERR could not perform this operation on a key that doesn't exist")
	errJSONRootOnly       = errors.New("ERR new objects must be created at the root")
	errJSONStaticPath     = store.ErrJSONStaticPath
	errJSONPathMissing    = errors.New("ERR Path does not exist")
	errJSONNotNumber      = errors.New("ERR Path does not exist or does not contains a number")
	errJSONNotString      = errors.New("ERR Path does not exist or not a string")
	errJSONNotArray       = errors.New("ERR Path does not exist or not an array")
	errJSONNotObject      = errors.New("ERR Path does not exist or not an object")
	errJSONNotBool        = errors.New("ERR Path does not exist or not a bool")
	errJSONExpectString   = errors.New("WRONGTYPE wrong type of path value - expected string")
	errJSONExpectArray    = errors.New("WRONGTYPE wrong type of path value - expected array")
	errJSONExpectObject   = errors.New("WRONGTYPE wrong type of path value - expected object")
	errJSONBadNumber      = errors.New("bad input number")
	errJSONNotFinite      = errors.New("ERR result is not a number")
	errJSONIndexBounds    = errors.New("ERR index out of bounds")
	errJSONParseInteger   = errors.New("Couldn't parse as integer")
	errJSONDebugSubcomand = errors.New("ERR unknown subcommand - try `JSON.DEBUG HELP`")
)

func RegisterJSONCommands(router *Router) {
	for name, handler := range map[string]func(*Context) error{
		"JSON.GET": cmdJSONGET, "JSON.SET": cmdJSONSET,
		"JSON.MGET":  jsonTextArgs(cmdJSONMGET, func(n int) []int { return []int{n - 1} }),
		"JSON.MSET":  jsonTextArgs(cmdJSONMSET, jsonMSETTextArgs),
		"JSON.MERGE": cmdJSONMERGE, "JSON.TYPE": cmdJSONTYPE,
		"JSON.DEL":    jsonTextArgs(cmdJSONDEL, jsonArgsFrom(1, 2)),
		"JSON.FORGET": jsonTextArgs(cmdJSONDEL, jsonArgsFrom(1, 2)),
		// The numeric operations, ARRINDEX and STRAPPEND read the path and
		// the JSON value after it as text.
		"JSON.NUMINCRBY": jsonTextArgs(cmdJSONNUMINCRBY, jsonArgsFrom(1, 3)),
		"JSON.NUMMULTBY": jsonTextArgs(cmdJSONNUMMULTBY, jsonArgsFrom(1, 3)),
		"JSON.NUMPOWBY":  jsonTextArgs(cmdJSONNUMPOWBY, jsonArgsFrom(1, 3)),
		"JSON.STRAPPEND": jsonTextArgs(cmdJSONSTRAPPEND, jsonArgsFrom(1, 3)),
		"JSON.STRLEN":    cmdJSONSTRLEN,
		"JSON.ARRAPPEND": jsonTextArgs(cmdJSONARRAPPEND, jsonArgsFrom(1, -1)),
		"JSON.ARRINDEX":  jsonTextArgs(cmdJSONARRINDEX, jsonArgsFrom(1, 3)),
		"JSON.ARRINSERT": jsonTextArgs(cmdJSONARRINSERT, func(n int) []int { return append([]int{1}, jsonArgsFrom(3, -1)(n)...) }),
		"JSON.ARRLEN":    cmdJSONARRLEN, "JSON.ARRPOP": cmdJSONARRPOP,
		"JSON.ARRTRIM": jsonTextArgs(cmdJSONARRTRIM, jsonArgsFrom(1, 2)),
		"JSON.OBJKEYS": cmdJSONOBJKEYS, "JSON.OBJLEN": cmdJSONOBJLEN,
		"JSON.TOGGLE": jsonTextArgs(cmdJSONTOGGLE, jsonArgsFrom(1, 2)),
		"JSON.CLEAR":  cmdJSONCLEAR,
		"JSON.RESP":   jsonTextArgs(cmdJSONRESP, jsonArgsFrom(1, 2)),
		"JSON.DEBUG":  cmdJSONDEBUG,
	} {
		router.Register(&CommandDef{Name: name, Handler: jsonEventsAfter(handler)})
	}
}

// jsonTextArgs refuses, before anything else, a command whose arguments at
// the given positions are not UTF-8: RedisJSON reads those as text and
// fails with "Couldn't parse as UTF-8 string".
func jsonTextArgs(h func(*Context) error, positions func(n int) []int) func(*Context) error {
	return func(ctx *Context) error {
		n := ctx.ArgCount()
		for _, i := range positions(n) {
			if i >= 0 && i < n && !utf8.Valid(ctx.Arg(i)) {
				return ctx.WriteError(errJSONNotUTF8)
			}
		}
		return h(ctx)
	}
}

// jsonArgsFrom lists positions from to end (exclusive; -1 for all).
func jsonArgsFrom(from, end int) func(n int) []int {
	return func(n int) []int {
		last := end
		if last < 0 || last > n {
			last = n
		}
		var out []int
		for i := from; i < last; i++ {
			out = append(out, i)
		}
		return out
	}
}

// jsonMSETTextArgs lists each triple's path and value.
func jsonMSETTextArgs(n int) []int {
	var out []int
	for i := 0; i+2 < n; i += 3 {
		out = append(out, i+1, i+2)
	}
	return out
}

// getJSON returns the document at key, nil when the key is absent.
func getJSON(ctx *Context, key string) (*store.JSONValue, error) {
	entry, exists := ctx.Store.Get(key)
	if !exists {
		return nil, nil
	}
	jv, ok := entry.Value().(*store.JSONValue)
	if !ok {
		return nil, errJSONWrongKeyType
	}
	return jv, nil
}

func parseJSONPathArg(ctx *Context, i int) (*store.JSONPath, error) {
	// RedisJSON's read commands take a path that is not UTF-8 for no path
	// at all; the others refuse it first (jsonTextArgs).
	if i >= ctx.ArgCount() || !utf8.Valid(ctx.Arg(i)) {
		return store.RootJSONPath(), nil
	}
	return store.ParseJSONPathNoProjection(ctx.ArgString(i))
}

// jsonPathArgLegacy reports whether the path argument i is a legacy path
// (no path at all is the legacy root), without parsing it: RedisJSON looks
// at the key before it parses the path.
func jsonPathArgLegacy(ctx *Context, i int) bool {
	return i >= ctx.ArgCount() || !utf8.Valid(ctx.Arg(i)) || store.JSONPathLegacy(ctx.ArgString(i))
}

// jsonLegacyProjection reports a legacy path argument that is a computed
// expression, which JSON.TYPE and JSON.OBJKEYS refuse before they look at
// the key.
func jsonLegacyProjection(ctx *Context, i int) bool {
	if !jsonPathArgLegacy(ctx, i) || i >= ctx.ArgCount() || !utf8.Valid(ctx.Arg(i)) {
		return false
	}
	p, err := store.ParseJSONPath(ctx.ArgString(i))
	return err == nil && p.Projection
}

// parseJSONArg parses a JSON argument; prefixed errors carry ERR, as some
// RedisJSON commands report them.
func parseJSONArg(b []byte, prefixed bool) (*store.JNode, error) {
	n, err := store.ParseJSONBytes(b)
	if err != nil && prefixed {
		return nil, errors.New("ERR " + err.Error())
	}
	return n, err
}

func jsonBulk(n *store.JNode) *resp.Value {
	return resp.BulkBytes(store.AppendJSON(nil, n))
}

func jsonArrayBulk(nodes []*store.JNode) *resp.Value {
	out := []byte{'['}
	for i, n := range nodes {
		if i > 0 {
			out = append(out, ',')
		}
		if n == nil {
			out = append(out, "null"...)
		} else {
			out = store.AppendJSON(out, n)
		}
	}
	return resp.BulkBytes(append(out, ']'))
}

// jsonApplyTargets writes what value returns for each of UpdateTargets'
// targets, adding a key only to an object that lacks it, as RedisJSON's
// dict_add does, and skipping a value an earlier target removed; it
// reports whether anything changed.
func jsonApplyTargets(jv *store.JSONValue, targets []store.JSONMatch, value func(old *store.JNode) *store.JNode) bool {
	return jsonApplyCount(jv, targets, value) > 0
}

// jsonApplyCount writes value at each target and returns how many it
// wrote (a new key under a value that is not an object is skipped).
func jsonApplyCount(jv *store.JSONValue, targets []store.JSONMatch, value func(old *store.JNode) *store.JNode) int {
	return jsonApplyChecked(jv, targets, value, nil)
}

// jsonApplyChecked is jsonApplyCount where fits, when given, decides before
// the write whether a target takes it; otherwise a value that would nest
// the document JSONMaxDepth levels deep is not written, as RedisJSON 8.12
// skips it (set_value fails and the command answers as if the target took
// nothing).
func jsonApplyChecked(jv *store.JSONValue, targets []store.JSONMatch, value func(old *store.JNode) *store.JNode, fits func(m store.JSONMatch) bool) int {
	applied := 0
	for _, m := range targets {
		if m.Node == nil && m.Parent != nil {
			if m.Parent.Kind != store.JObject || m.Parent.Get(m.Key) != nil {
				continue
			}
		} else if m.Path != nil {
			cur, ok := m.Follow(jv.Root)
			if !ok {
				continue
			}
			m = cur
		}
		if fits != nil && !fits(m) {
			continue
		}
		v := value(m.Node)
		if fits == nil && !store.JSONWriteFits(m.Path, v) {
			continue
		}
		if m.Node != nil {
			jv.Resized(v.HeapSize() - m.Node.HeapSize())
			jv.Root = replaceMatch(jv.Root, m, v)
		} else {
			before := m.Parent.OwnSize()
			jv.Root = replaceMatch(jv.Root, m, v)
			jv.Resized(v.HeapSize() + m.Parent.OwnSize() - before)
		}
		applied++
	}
	return applied
}

// jsonWrongType is RedisJSON's error for a value an earlier write in the
// same command changed to another type.
func jsonWrongType(want store.JKind) error {
	name := map[store.JKind]string{store.JArray: "array", store.JString: "string", store.JBool: "bool"}[want]
	return errors.New("WRONGTYPE wrong type of path value - expected " + name)
}

// jsonOnceThenClones hands out v the first time and copies of it after.
func jsonOnceThenClones(v *store.JNode) func(*store.JNode) *store.JNode {
	used := false
	return func(*store.JNode) *store.JNode {
		if used {
			return v.Clone()
		}
		used = true
		return v
	}
}

// replaceMatch puts v where m sits; it returns the new document root.
func replaceMatch(root *store.JNode, m store.JSONMatch, v *store.JNode) *store.JNode {
	switch {
	case m.Parent == nil:
		return v
	case m.Parent.Kind == store.JArray:
		m.Parent.Arr()[m.Index] = v
	default:
		m.Parent.Put(m.Key, v)
	}
	return root
}

// jsonWrite runs fn on the document at key under its write lock and, when
// fn reports a change, accounts for it.
func jsonWrite(ctx *Context, key string, jv *store.JSONValue, fn func() bool) {
	ctx.jsonMatched = false
	jv.Lock()
	changed := fn()
	jv.Unlock()
	if changed {
		valueWritten(ctx, key)
	}
	if changed || ctx.jsonMatched {
		jsonNotify(ctx, key)
	}
}

// jsonNotify notes RedisJSON's keyspace event for a write to key: "json."
// and the command's name (JSON.FORGET is JSON.DEL), in the module class
// (d). jsonEventsAfter sends it once the command ends, unless it ends with
// an error: RedisJSON returns before it notifies, also after a partial
// write (JSON.CLEAR $..* failing on a path the first clear removed).
func jsonNotify(ctx *Context, key string) {
	ctx.jsonEvents = append(ctx.jsonEvents, key)
}

// jsonEventsAfter runs a JSON command and sends the events it noted.
func jsonEventsAfter(h func(*Context) error) func(*Context) error {
	return func(ctx *Context) error {
		ctx.jsonEvents = nil
		before := ctx.Writer.Errors()
		err := h(ctx)
		if len(ctx.jsonEvents) > 0 && ctx.Writer.Errors() == before {
			name := strings.ToLower(ctx.Command)
			if name == "json.forget" {
				name = "json.del"
			}
			for _, key := range ctx.jsonEvents {
				ctx.notify(store.NotifyModule, name, key)
			}
		}
		ctx.jsonEvents = nil
		return err
	}
}

// perMatch answers a command that works on each match: an array of
// replies for a JSONPath, the first match's reply (or legacyErr when no
// match qualifies) for a legacy path.
func perMatch(ctx *Context, path *store.JSONPath, matches []store.JSONMatch, fn func(m store.JSONMatch) *resp.Value, legacyErr error) error {
	replies := make([]*resp.Value, 0, len(matches))
	for _, m := range matches {
		replies = append(replies, fn(m))
	}
	if !path.Legacy {
		return ctx.WriteArray(replies)
	}
	var last *resp.Value
	for _, r := range replies {
		if !r.IsNull {
			last = r
		}
	}
	if last == nil {
		return ctx.WriteError(legacyErr)
	}
	return ctx.WriteValue(last)
}

func cmdJSONSET(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if !utf8.Valid(ctx.Arg(1)) {
		return ctx.WriteError(errJSONNotUTF8)
	}
	nx, xx := false, false
	bson := false
	for i := 3; i < n; i++ {
		arg := ctx.Arg(i)
		if !utf8.Valid(arg) {
			return ctx.WriteError(errJSONNotUTF8)
		}
		switch opt := string(arg); {
		case strings.EqualFold(opt, "NX") && !nx && !xx:
			nx = true
		case strings.EqualFold(opt, "XX") && !nx && !xx:
			xx = true
		case strings.EqualFold(opt, "FORMAT"):
			f, err := jsonFormatArg(ctx, &i)
			if err != nil {
				return ctx.WriteError(err)
			}
			bson = f
		default:
			return ctx.WriteError(ErrSyntaxError)
		}
	}
	if !bson && !utf8.Valid(ctx.Arg(2)) {
		return ctx.WriteError(errJSONNotUTF8)
	}
	key := ctx.ArgString(0)
	jv, err := getJSON(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	value, err := parseJSONInput(ctx.Arg(2), bson)
	if err != nil {
		return ctx.WriteError(err)
	}
	pathText := ctx.ArgString(1)
	if jv == nil {
		if xx {
			return ctx.WriteNullBulkString()
		}
		return jsonSetNewDocument(ctx, key, pathText, value)
	}
	if nx && jsonRootText(pathText) {
		return ctx.WriteNullBulkString()
	}
	if !jsonRootText(pathText) && jsonAutoCreate.Load() {
		return jsonSetAutoCreate(ctx, key, jv, pathText, value, nx, xx)
	}
	path, err := parseJSONWritePath(pathText)
	if err != nil {
		return ctx.WriteError(err)
	}
	var reply *resp.Value
	jsonWrite(ctx, key, jv, func() bool {
		targets, err := path.UpdateTargets(jv.Root, nx, xx)
		if err != nil {
			reply = resp.ErrorValue(err.Error())
			return false
		}
		jv.TrackSize()
		changed := jsonApplyTargets(jv, store.TopLevel(targets), jsonOnceThenClones(value))
		reply = resp.NullBulkString()
		if changed {
			reply = resp.SimpleString("OK")
		}
		return changed
	})
	return ctx.WriteValue(reply)
}

//nolint:staticcheck // RedisJSON's reply text
var errJSONNotUTF8 = errors.New("Couldn't parse as UTF-8 string")

var errJSONWrongFormat = errors.New("ERR wrong format")

// jsonFormatArg reads the value of JSON.SET and JSON.MERGE's FORMAT option
// (JSON and STRING both mean JSON text, BSON a BSON document, matched
// exactly) and moves *i past it; it reports whether the input is BSON.
func jsonFormatArg(ctx *Context, i *int) (bool, error) {
	*i++
	if *i >= ctx.ArgCount() {
		return false, arityError(ctx.Command)
	}
	arg := ctx.Arg(*i)
	if !utf8.Valid(arg) {
		return false, errJSONNotUTF8
	}
	switch string(arg) {
	case "JSON", "STRING":
		return false, nil
	case "BSON":
		return true, nil
	}
	return false, errJSONWrongFormat
}

// parseJSONInput parses a JSON.SET or JSON.MERGE value: JSON text, or with
// FORMAT BSON the first value of a BSON document.
func parseJSONInput(b []byte, bson bool) (*store.JNode, error) {
	if bson {
		return decodeBSON(b)
	}
	return parseJSONArg(b, false)
}

// jsonRootText reports whether a path argument is the document root, the
// only place RedisJSON creates a document at ("$" or the legacy ".").
func jsonRootText(s string) bool { return s == "$" || s == "." }

// parseJSONWritePath parses the path of a write into an existing document,
// refusing a legacy path that could match more than one place.
func parseJSONWritePath(s string) (*store.JSONPath, error) {
	path, err := store.ParseJSONPathNoProjection(s)
	if err != nil {
		return nil, err
	}
	if path.Legacy && !path.Static() {
		return nil, errJSONStaticPath
	}
	return path, nil
}

// parseJSONGetOptions reads JSON.GET's formatting options; it returns the
// format (nil for compact output) and the index of the first path.
// jsonReplyFormat is RedisJSON's ReplyFormat: STRING (JSON text, the
// default), EXPAND1 (a RESP3 array of the matches, scalars native and
// strings, arrays and objects as JSON text) or EXPAND (everything native).
type jsonReplyFormat uint8

const (
	jsonReplyString jsonReplyFormat = iota
	jsonReplyStrings
	jsonReplyExpand1
	jsonReplyExpand
)

var errJSONReplyFormat = errors.New("ERR wrong reply format")
var errJSONFormatRESP2 = errors.New("ERR FORMAT argument is not supported on RESP2")

//nolint:staticcheck // RedisJSON's reply text
var errJSONLegacyFormat = errors.New("Legacy paths are supported only with FORMAT STRINGS")

func parseJSONReplyFormat(s string) (jsonReplyFormat, error) {
	// RedisJSON matches the FORMAT word in any case but its value exactly.
	switch s {
	case "STRING":
		return jsonReplyString, nil
	case "STRINGS":
		return jsonReplyStrings, nil
	case "EXPAND1":
		return jsonReplyExpand1, nil
	case "EXPAND":
		return jsonReplyExpand, nil
	}
	return 0, errJSONReplyFormat
}

// jsonGetMaxOption is the length of JSON.GET's longest option word
// (NOESCAPE): RedisJSON takes any longer argument for a path at once.
const jsonGetMaxOption = 8

// parseJSONGetArgs reads JSON.GET's arguments after the key as RedisJSON
// does: options and paths in any order, INDENT, NEWLINE and SPACE taking
// a value, FORMAT a reply format (refused on RESP2 before any path),
// NOESCAPE ignored, and anything else a path.
func parseJSONGetArgs(ctx *Context) (*store.JSONFormat, jsonReplyFormat, []string, error) {
	var format *store.JSONFormat
	reply := jsonReplyString
	var paths []string
	n := ctx.ArgCount()
	for i := 1; i < n; i++ {
		if !utf8.Valid(ctx.Arg(i)) {
			// RedisJSON stops reading arguments at the first one that is
			// not text.
			break
		}
		arg := ctx.ArgString(i)
		if len(arg) > jsonGetMaxOption {
			paths = append(paths, arg)
			continue
		}
		switch strings.ToUpper(arg) {
		case "FORMAT":
			if !ctx.Writer.IsRESP3() && len(paths) == 0 {
				return nil, 0, nil, errJSONFormatRESP2
			}
			if i+1 >= n {
				return nil, 0, nil, arityError(ctx.Command)
			}
			i++
			if !utf8.Valid(ctx.Arg(i)) {
				return nil, 0, nil, errJSONNotUTF8
			}
			if strings.EqualFold(ctx.ArgString(i), "STRINGS") {
				return nil, 0, nil, errJSONReplyFormat
			}
			f, err := parseJSONReplyFormat(ctx.ArgString(i))
			if err != nil {
				return nil, 0, nil, err
			}
			reply = f
		case "INDENT", "NEWLINE", "SPACE":
			if i+1 >= n {
				return nil, 0, nil, arityError(ctx.Command)
			}
			if format == nil {
				format = &store.JSONFormat{}
			}
			i++
			if !utf8.Valid(ctx.Arg(i)) {
				return nil, 0, nil, errJSONNotUTF8
			}
			switch strings.ToUpper(arg) {
			case "INDENT":
				format.Indent = ctx.ArgString(i)
			case "NEWLINE":
				format.Newline = ctx.ArgString(i)
			case "SPACE":
				format.Space = ctx.ArgString(i)
			}
		case "NOESCAPE":
		default:
			paths = append(paths, arg)
		}
	}
	if !ctx.Writer.IsRESP3() {
		reply = jsonReplyString
	}
	return format, reply, paths, nil
}

// jsonRESP3 is RedisJSON's value_to_resp3 for EXPAND1 and EXPAND.
func jsonRESP3(n *store.JNode, reply jsonReplyFormat, format *store.JSONFormat) *resp.Value {
	switch n.Kind {
	case store.JNull:
		return resp.NullValue()
	case store.JBool:
		return resp.BooleanValue(n.Bool())
	case store.JInt:
		return resp.IntegerValue(n.Int())
	case store.JUint:
		if n.Uint() > math.MaxInt64 {
			return resp.DoubleValue(formatZScore(float64(n.Uint())))
		}
		return resp.IntegerValue(int64(n.Uint()))
	case store.JFloat:
		return resp.DoubleValue(formatZScore(n.Float()))
	}
	if reply != jsonReplyExpand {
		return resp.BulkBytes(appendJSONOut(nil, n, format))
	}
	switch n.Kind {
	case store.JString:
		return resp.BulkString(n.Str())
	case store.JArray:
		out := make([]*resp.Value, len(n.Arr()))
		for i, e := range n.Arr() {
			out[i] = jsonRESP3(e, reply, format)
		}
		return resp.ArrayValue(out)
	}
	pairs := make([]*resp.Value, 0, 2*len(n.Keys()))
	for i, k := range n.Keys() {
		pairs = append(pairs, resp.BulkString(k), jsonRESP3(n.Vals()[i], reply, format))
	}
	return resp.PairsValue(pairs)
}

func appendJSONOut(dst []byte, n *store.JNode, format *store.JSONFormat) []byte {
	if format == nil {
		return store.AppendJSON(dst, n)
	}
	return store.AppendJSONFormatted(dst, n, format)
}

// jsonArrayOf is a JSON array of nodes, for a reply.
func jsonArrayOf(nodes []*store.JNode) *store.JNode {
	return store.NewJArray(append([]*store.JNode{}, nodes...))
}

// jsonMatchArray is the array of the values p selects in root, or of what
// it computes.
func jsonMatchArray(root *store.JNode, p *store.JSONPath) *store.JNode {
	if p.Projection {
		return jsonArrayOf(p.Compute(root))
	}
	arr := store.NewJArray([]*store.JNode{})
	for _, m := range p.Eval(root) {
		arr.SetArr(append(arr.Arr(), m.Node))
	}
	return arr
}

// jsonGet appends the paths of JSON.GET or JSON.MGET for root to dst as
// RedisJSON renders them: a single path answers with its matches (a legacy path with its
// first, errJSONPathMissing when there is none), a computed expression
// with the array of its values; several paths answer with an object of
// them, leaving out a path that does not parse.
func jsonGet(dst []byte, root *store.JNode, texts []string, format *store.JSONFormat) ([]byte, error) {
	if len(texts) == 1 {
		p, err := store.ParseJSONPath(texts[0])
		if err != nil {
			return nil, err
		}
		if !p.Legacy || p.Projection {
			return appendJSONOut(dst, jsonMatchArray(root, p), format), nil
		}
		matches := p.Eval(root)
		if len(matches) == 0 {
			return nil, errJSONPathMissing
		}
		return appendJSONOut(dst, matches[0].Node, format), nil
	}
	legacy := true
	for _, t := range texts {
		legacy = legacy && store.JSONPathLegacy(t)
	}
	obj := &store.JNode{Kind: store.JObject}
	for _, t := range texts {
		p, err := store.ParseJSONPath(t)
		if err != nil {
			continue
		}
		if !legacy || p.Projection {
			obj.Put(t, jsonMatchArray(root, p))
			continue
		}
		matches := p.Eval(root)
		if len(matches) == 0 {
			return nil, errJSONPathMissing
		}
		obj.Put(t, matches[0].Node)
	}
	return appendJSONOut(dst, obj, format), nil
}

// jsonReplies has buffers for the text of a reply, which is copied into the
// connection's. Growing a new one for each reply took longer than writing it.
var jsonReplies = sync.Pool{New: func() any { return new([]byte) }}

// jsonReplyKept is the largest buffer that goes back to jsonReplies.
const jsonReplyKept = 8 << 20

func cmdJSONGET(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	format, reply, texts, err := parseJSONGetArgs(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	if len(texts) == 0 {
		texts = []string{"."}
	}
	jv, err := getJSON(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	// RedisJSON reads the paths only once it has a document.
	if jv == nil {
		if reply >= jsonReplyExpand1 {
			return ctx.WriteValue(resp.NullValue())
		}
		return ctx.WriteNullBulkString()
	}
	jv.RLock()
	defer jv.RUnlock()
	if reply >= jsonReplyExpand1 {
		// An array for each path of its matches (a legacy path too).
		out := make([]*resp.Value, len(texts))
		for i, t := range texts {
			p, err := store.ParseJSONPath(t)
			if err != nil {
				return ctx.WriteError(err)
			}
			vals := jsonMatchArray(jv.Root, p).Arr()
			out[i] = resp.ArrayValue(make([]*resp.Value, len(vals)))
			for j, v := range vals {
				out[i].Array[j] = jsonRESP3(v, reply, format)
			}
		}
		return ctx.WriteArray(out)
	}
	buf := jsonReplies.Get().(*[]byte)
	out, err := jsonGet((*buf)[:0], jv.Root, texts, format)
	if err != nil {
		jsonReplies.Put(buf)
		return ctx.WriteError(err)
	}
	err = ctx.WriteBulkBytes(out)
	if cap(out) <= jsonReplyKept {
		*buf = out
		jsonReplies.Put(buf)
	}
	return err
}

func cmdJSONMGET(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	// A path that does not parse leaves every key nil.
	path := ctx.ArgString(ctx.ArgCount() - 1)
	replies := make([]*resp.Value, ctx.ArgCount()-1)
	for i := range replies {
		replies[i] = resp.NullBulkString()
		jv, err := getJSON(ctx, ctx.ArgString(i))
		if err != nil || jv == nil {
			continue
		}
		jv.RLock()
		out, err := jsonGet(nil, jv.Root, []string{path}, nil)
		jv.RUnlock()
		if err == nil {
			replies[i] = resp.BulkBytes(out)
		}
	}
	return ctx.WriteArray(replies)
}

func cmdJSONMSET(ctx *Context) error {
	if ctx.ArgCount() < 3 || ctx.ArgCount()%3 != 0 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if jsonAutoCreate.Load() {
		return cmdJSONMSETAutoCreate(ctx)
	}
	type triple struct {
		key   string
		path  *store.JSONPath
		value *store.JNode
		jv    *store.JSONValue
	}
	var triples []triple
	// Each triple is checked as RedisJSON does, the key's type first, then
	// the path, then the value, before anything is written.
	for i := 0; i < ctx.ArgCount(); i += 3 {
		key := ctx.ArgString(i)
		jv, err := getJSON(ctx, key)
		if err != nil {
			return ctx.WriteError(err)
		}
		var path *store.JSONPath
		pathText := ctx.ArgString(i + 1)
		switch {
		case jsonRootText(pathText):
			path = store.RootJSONPath()
		case jv == nil:
			return ctx.WriteError(errJSONRootOnly)
		default:
			if path, err = parseJSONWritePath(pathText); err != nil {
				return ctx.WriteError(err)
			}
			jv.RLock()
			_, err = path.UpdateTargets(jv.Root, false, false)
			jv.RUnlock()
			if err != nil {
				return ctx.WriteError(err)
			}
		}
		value, err := parseJSONArg(ctx.Arg(i+2), false)
		if err != nil {
			return ctx.WriteError(err)
		}
		triples = append(triples, triple{key, path, value, jv})
	}
	// Redis 8.10 replies nil unless every triple wrote something.
	allUpdated := true
	for _, t := range triples {
		jv, err := getJSON(ctx, t.key)
		if err != nil {
			return ctx.WriteError(err)
		}
		if jv == nil {
			if err := ctx.Store.Set(t.key, &store.JSONValue{Root: t.value}, store.SetOptions{}); err != nil {
				return ctx.WriteError(err)
			}
			jsonNotify(ctx, t.key)
			continue
		}
		updated := false
		jsonWrite(ctx, t.key, jv, func() bool {
			targets, err := t.path.UpdateTargets(jv.Root, false, false)
			if err != nil {
				return false
			}
			targets = store.TopLevel(targets)
			n := jsonApplyCount(jv, targets, jsonOnceThenClones(t.value))
			updated = n > 0 && n == len(targets)
			return n > 0
		})
		allUpdated = allUpdated && updated
	}
	if !allUpdated {
		return ctx.WriteNullBulkString()
	}
	return ctx.WriteOK()
}

// mergePatch applies an RFC 7386 merge patch to target.
func mergePatch(target, patch *store.JNode) *store.JNode {
	if patch.Kind != store.JObject {
		return patch.Clone()
	}
	if target == nil || target.Kind != store.JObject {
		target = &store.JNode{Kind: store.JObject}
	}
	for i, k := range patch.Keys() {
		v := patch.Vals()[i]
		if v.Kind == store.JNull {
			target.Remove(k)
			continue
		}
		target.Put(k, mergePatch(target.Get(k), v))
	}
	return target
}

func cmdJSONMERGE(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if !utf8.Valid(ctx.Arg(1)) {
		return ctx.WriteError(errJSONNotUTF8)
	}
	bson := false
	for i := 3; i < n; i++ {
		arg := ctx.Arg(i)
		if !utf8.Valid(arg) {
			return ctx.WriteError(errJSONNotUTF8)
		}
		if !strings.EqualFold(string(arg), "FORMAT") {
			return ctx.WriteError(ErrSyntaxError)
		}
		f, err := jsonFormatArg(ctx, &i)
		if err != nil {
			return ctx.WriteError(err)
		}
		bson = f
	}
	if !bson && !utf8.Valid(ctx.Arg(2)) {
		return ctx.WriteError(errJSONNotUTF8)
	}
	key := ctx.ArgString(0)
	jv, err := getJSON(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	patch, err := parseJSONInput(ctx.Arg(2), bson)
	if err != nil {
		return ctx.WriteError(err)
	}
	pathText := ctx.ArgString(1)
	if jv == nil {
		// A new document is the value as given: RedisJSON does not apply
		// it as a patch, so its nulls stay.
		return jsonSetNewDocument(ctx, key, pathText, patch)
	}
	path, err := store.ParseJSONPathNoProjection(pathText)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !path.IsRoot() && jsonAutoCreate.Load() {
		return jsonMergeAutoCreate(ctx, key, jv, path, patch)
	}
	var reply *resp.Value
	jsonWrite(ctx, key, jv, func() bool {
		targets, err := path.UpdateTargets(jv.Root, false, false)
		if err != nil {
			reply = resp.ErrorValue(err.Error())
			return false
		}
		tooDeep := false
		changed := jsonApplyChecked(jv, targets, func(old *store.JNode) *store.JNode {
			if old == nil {
				return patch.Clone()
			}
			return mergePatch(old, patch)
		}, func(m store.JSONMatch) bool {
			if tooDeep {
				return false
			}
			if m.Node == nil {
				// A new key that would nest too deep fails the command
				// (RedisJSON's dict_add), the targets merged before it
				// staying merged.
				tooDeep = !store.JSONWriteFits(m.Path, patch)
				return !tooDeep
			}
			return store.JSONCanMerge(m.Node, patch, len(m.Path))
		}) > 0
		reply = resp.NullBulkString()
		if changed {
			reply = resp.SimpleString("OK")
		}
		if tooDeep {
			reply = resp.ErrorValue(store.ErrJSONRecursionLimit.Error())
		}
		return changed
	})
	return ctx.WriteValue(reply)
}

func cmdJSONDEL(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	jv, err := getJSON(ctx, key)
	if err != nil {
		return ctx.WriteError(err)
	}
	if jv == nil {
		return ctx.WriteInteger(0)
	}
	path, err := parseJSONPathArg(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	// Only "$" and "." delete the document; another path to the root, such
	// as "($)", deletes nothing.
	if ctx.ArgCount() < 2 || !utf8.Valid(ctx.Arg(1)) || jsonRootText(ctx.ArgString(1)) {
		ctx.Store.Delete(key)
		jsonNotify(ctx, key)
		return ctx.WriteInteger(1)
	}
	deleted := 0
	jsonWrite(ctx, key, jv, func() bool {
		matches := store.TopLevel(path.EvalPaths(jv.Root))
		// Array elements go by identity, so removing one does not shift
		// the positions of the others; object keys go in RedisJSON's
		// mutation order (keys ascending), which decides the key order a
		// removal leaves behind.
		doomed := make(map[*store.JNode]bool)
		withParent := make([]store.JSONMatch, 0, len(matches))
		for _, i := range store.MutationOrder(matches) {
			if matches[i].Parent != nil {
				withParent = append(withParent, matches[i])
			}
		}
		matches = withParent
		for _, m := range matches {
			if m.Parent.Kind == store.JArray {
				doomed[m.Node] = true
			} else if m.Parent.Remove(m.Key) {
				deleted++
			}
		}
		for _, m := range matches {
			if m.Parent.Kind != store.JArray || !doomed[m.Node] {
				continue
			}
			kept := m.Parent.Arr()[:0]
			for _, c := range m.Parent.Arr() {
				if doomed[c] {
					deleted++
					delete(doomed, c)
					continue
				}
				kept = append(kept, c)
			}
			m.Parent.SetArr(kept)
		}
		return deleted > 0
	})
	if deleted > 0 {
		jv.RLock()
		root := jv.Root
		empty := (root.Kind == store.JArray && len(root.Arr()) == 0) || (root.Kind == store.JObject && len(root.Keys()) == 0)
		jv.RUnlock()
		if empty {
			// RedisJSON drops a document that a deletion left empty.
			ctx.Store.Delete(key)
		}
	}
	return ctx.WriteInteger(int64(deleted))
}

func cmdJSONTYPE(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if jsonLegacyProjection(ctx, 1) {
		return ctx.WriteError(store.ErrJSONProjection)
	}
	jv, err := getJSON(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	reply := resp.NullBulkString()
	if jv != nil {
		path, err := parseJSONPathArg(ctx, 1)
		switch {
		case err != nil && !jsonPathArgLegacy(ctx, 1):
			return ctx.WriteError(err)
		case err != nil:
			// A legacy path that does not parse has no type.
		case path.Legacy:
			jv.RLock()
			if matches := path.Eval(jv.Root); len(matches) > 0 {
				reply = resp.BulkString(matches[0].Node.TypeName())
			}
			jv.RUnlock()
		default:
			jv.RLock()
			matches := path.Eval(jv.Root)
			replies := make([]*resp.Value, len(matches))
			for i, m := range matches {
				replies[i] = resp.BulkString(m.Node.TypeName())
			}
			reply = resp.ArrayValue(replies)
			jv.RUnlock()
		}
	}
	if ctx.Writer.IsRESP3() {
		reply = resp.ArrayValue([]*resp.Value{reply})
	}
	return ctx.WriteValue(reply)
}

// jsonWriteTargets loads the document a write command on (key, path)
// changes; a missing key is errJSONNoKey.
func jsonWriteTargets(ctx *Context, pathArg int) (*store.JSONValue, *store.JSONPath, error) {
	jv, err := getJSON(ctx, ctx.ArgString(0))
	if err != nil {
		return nil, nil, err
	}
	if jv == nil {
		return nil, nil, errJSONNoKey
	}
	path, err := parseJSONPathArg(ctx, pathArg)
	if err != nil {
		return nil, nil, err
	}
	return jv, path, nil
}

func jsonNumOp(ctx *Context, op store.JSONNumOpKind) error {
	if ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	jv, path, err := jsonWriteTargets(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	var results []*store.JNode
	var opErr error
	// RedisJSON parses the number only on reaching a numeric target, so a
	// path with none replies without looking at it.
	var by *store.JNode
	parseBy := func() (*store.JNode, error) {
		n, err := parseJSONArg(ctx.Arg(2), true)
		if err == nil && !n.IsNumber() {
			err = errJSONBadNumber
		}
		return n, err
	}
	jsonWrite(ctx, key, jv, func() bool {
		changed := false
		var matches []store.JSONMatch
		// Only NUMINCRBY has a value to start a created number at: 0 * n
		// or 0 ^ n would make up an answer.
		if op == store.JSONIncr && jsonAutoCreate.Load() {
			seed := &jsonSeed{leaf: &store.JNode{Kind: store.JInt}, accepts: (*store.JNode).IsNumber, insertDepth: -1, increment: parseBy}
			seed.check = func() error { _, err := parseBy(); return err }
			var created bool
			matches, created, opErr = jsonSeedTargets(jv, path, seed)
			if created {
				changed = true
				defer func() { jsonPropagateDoc(ctx, key, jv.Root) }()
			}
			if opErr != nil {
				return changed
			}
		} else {
			matches = path.EvalPaths(jv.Root)
			// A number takes the place of another.
			jv.TrackSize()
		}
		for _, m := range matches {
			if !m.Node.IsNumber() {
				results = append(results, nil)
				continue
			}
			if by == nil {
				if by, opErr = parseBy(); opErr != nil {
					return changed
				}
			}
			cur, ok := m.Follow(jv.Root)
			if !ok {
				opErr = errJSONPathMissing
				return changed
			}
			if m = cur; !m.Node.IsNumber() {
				opErr = errJSONNotNumber
				return changed
			}
			inIntArray := m.Parent != nil && m.Parent.Kind == store.JArray && store.JSONIntArray(m.Parent.Arr())
			n, err := store.JSONNumOp(m.Node, by, op, inIntArray)
			if err != nil {
				opErr = errJSONNotFinite
				if errors.Is(err, store.ErrJSONIntOverflow) {
					opErr = err
				}
				return changed
			}
			jv.Root = replaceMatch(jv.Root, m, n)
			results = append(results, n)
			changed = true
		}
		return changed
	})
	if opErr != nil {
		return ctx.WriteError(opErr)
	}
	if resp3 := ctx.Writer.IsRESP3(); resp3 {
		out := make([]*resp.Value, len(results))
		for i, n := range results {
			if n == nil {
				out[i] = resp.NullBulkString()
			} else {
				out[i] = jsonNumber(resp3, n)
			}
		}
		return ctx.WriteArray(out)
	}
	if !path.Legacy {
		return ctx.WriteValue(jsonArrayBulk(results))
	}
	for i := len(results) - 1; i >= 0; i-- {
		if results[i] != nil {
			return ctx.WriteValue(jsonBulk(results[i]))
		}
	}
	return ctx.WriteError(errJSONNotNumber)
}

func cmdJSONNUMINCRBY(ctx *Context) error { return jsonNumOp(ctx, store.JSONIncr) }
func cmdJSONNUMMULTBY(ctx *Context) error { return jsonNumOp(ctx, store.JSONMult) }

// cmdJSONNUMPOWBY is RedisJSON's deprecated NUMPOWBY, still registered by
// Redis 8.2.
func cmdJSONNUMPOWBY(ctx *Context) error { return jsonNumOp(ctx, store.JSONPowOp) }

func cmdJSONSTRAPPEND(ctx *Context) error {
	if ctx.ArgCount() != 2 && ctx.ArgCount() != 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	pathArg, valueArg := 1, 2
	if ctx.ArgCount() == 2 {
		pathArg, valueArg = 2, 1
	}
	// RedisJSON parses the suffix only once a path matches a string.
	var suffix *store.JNode
	parseSuffix := func() (*store.JNode, error) {
		s, err := parseJSONArg(ctx.Arg(valueArg), true)
		if err == nil && s.Kind != store.JString {
			err = jsonWrongType(store.JString)
		}
		return s, err
	}
	seed := &jsonSeed{leaf: &store.JNode{Kind: store.JString}, accepts: jsonKindIs(store.JString), insertDepth: -1,
		check: func() error { _, err := parseSuffix(); return err }}
	return jsonModify(ctx, pathArg, errJSONNotString, store.JString, seed, func(_ *store.JSONValue, m store.JSONMatch) *resp.Value {
		if m.Node.Kind != store.JString {
			return nil
		}
		if suffix == nil {
			s, err := parseSuffix()
			if err != nil {
				return resp.ErrorValue(err.Error())
			}
			suffix = s
		}
		m.Node.SetStr(m.Node.Str() + suffix.Str())
		return resp.IntegerValue(int64(len(m.Node.Str())))
	})
}

// jsonMissingKeyErrors are RedisJSON's replies to a JSONPath query of a
// missing key, where a legacy path gets nil.
var jsonMissingKeyErrors = map[string]error{
	"JSON.STRLEN":  errJSONNoKey,
	"JSON.ARRLEN":  errJSONNoKey,
	"JSON.OBJKEYS": errJSONNoKey,
	"JSON.OBJLEN":  errJSONNotObject,
}

// jsonRead runs a read-only per-match command: missing keys reply nil, a
// legacy path that selects nothing replies missingLegacy (nil when it is
// nil), and fn answers each match (nil for a match of the wrong kind,
// which a legacy path reports as wrongLegacy).
func jsonRead(ctx *Context, pathArg int, missingLegacy, wrongLegacy error, fn func(n *store.JNode) *resp.Value) error {
	if ctx.Command == "JSON.OBJKEYS" && jsonLegacyProjection(ctx, pathArg) {
		return ctx.WriteError(store.ErrJSONProjection)
	}
	jv, err := getJSON(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if jv == nil {
		if e := jsonMissingKeyErrors[ctx.Command]; e != nil && !jsonPathArgLegacy(ctx, pathArg) {
			return ctx.WriteError(e)
		}
		return ctx.WriteNullBulkString()
	}
	path, err := parseJSONPathArg(ctx, pathArg)
	if err != nil {
		// JSON.OBJLEN and JSON.OBJKEYS answer a legacy path that does not
		// parse with nil.
		var syntax *store.JSONPathError
		if errors.As(err, &syntax) && jsonPathArgLegacy(ctx, pathArg) && (ctx.Command == "JSON.OBJLEN" || ctx.Command == "JSON.OBJKEYS") {
			return ctx.WriteNullBulkString()
		}
		return ctx.WriteError(err)
	}
	jv.RLock()
	defer jv.RUnlock()
	matches := path.Eval(jv.Root)
	if path.Legacy {
		if len(matches) == 0 {
			if missingLegacy == nil {
				return ctx.WriteNullBulkString()
			}
			return ctx.WriteError(missingLegacy)
		}
		reply := fn(matches[0].Node)
		if reply == nil {
			return ctx.WriteError(wrongLegacy)
		}
		return ctx.WriteValue(reply)
	}
	replies := make([]*resp.Value, len(matches))
	for i, m := range matches {
		if replies[i] = fn(m.Node); replies[i] == nil {
			replies[i] = resp.NullBulkString()
		}
	}
	return ctx.WriteArray(replies)
}

func cmdJSONSTRLEN(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	return jsonRead(ctx, 1, errJSONPathMissing, errJSONExpectString, func(n *store.JNode) *resp.Value {
		if n.Kind != store.JString {
			return nil
		}
		return resp.IntegerValue(int64(len(n.Str())))
	})
}

func cmdJSONARRLEN(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	return jsonRead(ctx, 1, errJSONPathMissing, errJSONNotArray, func(n *store.JNode) *resp.Value {
		if n.Kind != store.JArray {
			return nil
		}
		return resp.IntegerValue(int64(len(n.Arr())))
	})
}

func cmdJSONOBJLEN(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	return jsonRead(ctx, 1, nil, errJSONExpectObject, func(n *store.JNode) *resp.Value {
		if n.Kind != store.JObject {
			return nil
		}
		return resp.IntegerValue(int64(len(n.Keys())))
	})
}

func cmdJSONOBJKEYS(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	return jsonRead(ctx, 1, nil, errJSONNotObject, func(n *store.JNode) *resp.Value {
		if n.Kind != store.JObject {
			return nil
		}
		keys := make([]*resp.Value, len(n.Keys()))
		for i, k := range n.Keys() {
			keys[i] = resp.BulkString(k)
		}
		return resp.ArrayValue(keys)
	})
}

// jsonResp is JSON.RESP's form of n.
// jsonNumber is a number as RedisJSON replies with it: integers stay
// integers, anything else is a double.
func jsonNumber(resp3 bool, n *store.JNode) *resp.Value {
	if n.Kind == store.JInt {
		return resp.IntegerValue(n.Int())
	}
	f := n.Float()
	if n.Kind == store.JUint {
		f = float64(n.Uint())
	}
	if resp3 {
		return resp.DoubleValue(formatZScore(f))
	}
	return resp.BulkString(formatZScore(f))
}

func jsonResp(resp3 bool, n *store.JNode) *resp.Value {
	switch n.Kind {
	case store.JNull:
		return resp.NullBulkString()
	case store.JBool:
		return resp.SimpleString(strconv.FormatBool(n.Bool()))
	case store.JInt, store.JUint, store.JFloat:
		return jsonNumber(resp3, n)
	case store.JString:
		return resp.BulkString(n.Str())
	case store.JArray:
		out := []*resp.Value{resp.SimpleString("[")}
		for _, v := range n.Arr() {
			out = append(out, jsonResp(resp3, v))
		}
		return resp.ArrayValue(out)
	default:
		out := []*resp.Value{resp.SimpleString("{")}
		for i, k := range n.Keys() {
			out = append(out, resp.BulkString(k), jsonResp(resp3, n.Vals()[i]))
		}
		return resp.ArrayValue(out)
	}
}

func cmdJSONRESP(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	resp3 := ctx.Writer.IsRESP3()
	// JSON.RESP answers a computed expression with its values, once it
	// has a document.
	if ctx.ArgCount() == 2 && utf8.Valid(ctx.Arg(1)) {
		jv, err := getJSON(ctx, ctx.ArgString(0))
		if err != nil {
			return ctx.WriteError(err)
		}
		if jv == nil {
			return ctx.WriteNullBulkString()
		}
		p, err := store.ParseJSONPath(ctx.ArgString(1))
		if err != nil {
			return ctx.WriteError(err)
		}
		if p.Projection {
			jv.RLock()
			defer jv.RUnlock()
			vals := p.Compute(jv.Root)
			out := make([]*resp.Value, len(vals))
			for i, v := range vals {
				out[i] = jsonResp(resp3, v)
			}
			return ctx.WriteArray(out)
		}
	}
	return jsonRead(ctx, 1, errJSONPathMissing, errJSONPathMissing, func(n *store.JNode) *resp.Value {
		return jsonResp(resp3, n)
	})
}

func cmdJSONDEBUG(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	switch strings.ToUpper(ctx.ArgString(0)) {
	case "HELP":
		return ctx.WriteArray([]*resp.Value{
			resp.BulkString("MEMORY <key> [path] - reports memory usage"),
			resp.BulkString("HELP                - this message"),
		})
	case "MEMORY":
		if ctx.ArgCount() < 2 || ctx.ArgCount() > 3 {
			return ctx.WriteError(arityError(ctx.Command))
		}
		sub := NewContext(ctx.Command, ctx.Args[1:], ctx.Store, ctx.Writer)
		if jv, err := getJSON(sub, sub.ArgString(0)); err == nil && jv == nil {
			if !jsonPathArgLegacy(sub, 1) {
				return ctx.WriteArray(nil)
			}
			return ctx.WriteInteger(0)
		}
		return jsonRead(sub, 1, errJSONPathMissing, errJSONPathMissing, func(n *store.JNode) *resp.Value {
			return resp.IntegerValue(n.MemorySize())
		})
	}
	return ctx.WriteError(errJSONDebugSubcomand)
}

// jsonModify runs a per-match write command: fn changes one match and
// replies for it, nil for a match of the wrong kind.
//
// With auto-creation on, a command given a seed (jsonSeed) first creates
// its missing targets, each holding the seed.
func jsonModify(ctx *Context, pathArg int, legacyErr error, want store.JKind, seed *jsonSeed, fn func(jv *store.JSONValue, m store.JSONMatch) *resp.Value, pre ...func([]store.JSONMatch) error) error {
	key := ctx.ArgString(0)
	jv, path, err := jsonWriteTargets(ctx, pathArg)
	if err != nil {
		return ctx.WriteError(err)
	}
	var matches []store.JSONMatch
	var replies []*resp.Value
	var lastDone *resp.Value
	var opErr error
	jsonWrite(ctx, key, jv, func() bool {
		changed := false
		if seed != nil && jsonAutoCreate.Load() {
			var created bool
			matches, created, opErr = jsonSeedTargets(jv, path, seed)
			if created {
				changed = true
				defer func() { jsonPropagateDoc(ctx, key, jv.Root) }()
			}
			if opErr != nil {
				return changed
			}
		} else {
			matches = path.EvalPaths(jv.Root)
			for _, check := range pre {
				if opErr = check(matches); opErr != nil {
					return changed
				}
			}
		}
		replies = make([]*resp.Value, len(matches))
		order := jsonEditOrder(ctx, matches)
		for _, i := range order {
			m := matches[i]
			var r *resp.Value
			if m.Node.Kind == want {
				cur, ok := m.Follow(jv.Root)
				if !ok {
					opErr = errJSONPathMissing
					return changed
				}
				if cur.Node.Kind != want {
					opErr = jsonWrongType(want)
					return changed
				}
				if r = fn(jv, cur); r != nil && r.Type == resp.TypeError {
					opErr = errors.New(r.Err)
					return changed
				}
			}
			if r == nil {
				r = resp.NullBulkString()
			} else {
				changed = true
				lastDone = r
			}
			replies[i] = r
		}
		return changed
	})
	if opErr != nil {
		return ctx.WriteError(opErr)
	}
	if path.Legacy && jsonMutationOrdered[ctx.Command] {
		// A legacy path answers with the last edit made.
		if lastDone == nil {
			return ctx.WriteError(legacyErr)
		}
		return ctx.WriteValue(lastDone)
	}
	i := 0
	return perMatch(ctx, path, matches, func(store.JSONMatch) *resp.Value { i++; return replies[i-1] }, legacyErr)
}

// jsonMutationOrdered lists the commands RedisJSON (8.10) applies in
// store.MutationOrder, so that moving array elements leaves the other
// matched paths valid; the rest go in match order.
var jsonMutationOrdered = map[string]bool{"JSON.ARRINSERT": true, "JSON.ARRPOP": true, "JSON.ARRTRIM": true}

func jsonEditOrder(ctx *Context, matches []store.JSONMatch) []int {
	if jsonMutationOrdered[ctx.Command] {
		return store.MutationOrder(matches)
	}
	order := make([]int, len(matches))
	for i := range order {
		order[i] = i
	}
	return order
}

func parseJSONValues(ctx *Context, from int, prefixed bool) ([]*store.JNode, error) {
	values := make([]*store.JNode, 0, ctx.ArgCount()-from)
	for i := from; i < ctx.ArgCount(); i++ {
		v, err := parseJSONArg(ctx.Arg(i), prefixed)
		if err != nil {
			return nil, err
		}
		values = append(values, v)
	}
	return values, nil
}

func cmdJSONARRAPPEND(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	values, err := parseJSONValues(ctx, 2, false)
	if err != nil {
		return ctx.WriteError(err)
	}
	seed := &jsonSeed{leaf: jsonEmptyArray(), accepts: jsonKindIs(store.JArray), items: values, insertDepth: -1}
	return jsonModify(ctx, 1, errJSONNotArray, store.JArray, seed, func(jv *store.JSONValue, m store.JSONMatch) *resp.Value {
		if m.Node.Kind != store.JArray {
			return nil
		}
		// RedisJSON 8.12 refuses an item that would nest the document
		// JSONMaxDepth levels deep, before it appends any.
		for _, v := range values {
			if len(m.Path)+1+store.JSONValueDepth(v) >= store.JSONMaxDepth {
				return resp.ErrorValue(store.ErrJSONRecursionLimit.Error())
			}
		}
		if !jsonAutoCreate.Load() {
			jv.TrackSize()
		}
		before := m.Node.OwnSize()
		for _, v := range values {
			v = v.Clone()
			m.Node.SetArr(append(m.Node.Arr(), v))
			jv.Resized(v.HeapSize())
		}
		jv.Resized(m.Node.OwnSize() - before)
		return resp.IntegerValue(int64(len(m.Node.Arr())))
	})
}

func cmdJSONARRINSERT(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	index, err := strconv.Atoi(ctx.ArgString(2))
	if err != nil {
		return ctx.WriteError(errJSONParseInteger)
	}
	values, err := parseJSONValues(ctx, 3, false)
	if err != nil {
		return ctx.WriteError(err)
	}
	position := func(n *store.JNode) (int, bool) {
		at := index
		if at < 0 {
			at += len(n.Arr())
		}
		return at, at >= 0 && at <= len(n.Arr())
	}
	// Index 0 is valid in every array, a created one included.
	var seed *jsonSeed
	if index == 0 {
		depth := 0
		for _, v := range values {
			depth = max(depth, store.JSONValueDepth(v))
		}
		seed = &jsonSeed{leaf: jsonEmptyArray(), accepts: jsonKindIs(store.JArray), insertDepth: depth}
	}
	operandDepth := 0
	for _, v := range values {
		operandDepth = max(operandDepth, store.JSONValueDepth(v))
	}
	// RedisJSON 8.12 checks every target's index and depth before it
	// inserts anywhere.
	pre := func(matches []store.JSONMatch) error {
		for _, m := range matches {
			if m.Node.Kind != store.JArray {
				continue
			}
			if _, ok := position(m.Node); !ok {
				return errJSONIndexBounds
			}
			if len(m.Path)+1+operandDepth >= store.JSONMaxDepth {
				return store.ErrJSONRecursionLimit
			}
		}
		return nil
	}
	return jsonModify(ctx, 1, errJSONNotArray, store.JArray, seed, func(_ *store.JSONValue, m store.JSONMatch) *resp.Value {
		if m.Node.Kind != store.JArray {
			return nil
		}
		at, ok := position(m.Node)
		if !ok {
			return resp.ErrorValue(errJSONIndexBounds.Error())
		}
		inserted := make([]*store.JNode, 0, len(m.Node.Arr())+len(values))
		inserted = append(inserted, m.Node.Arr()[:at]...)
		for _, v := range values {
			inserted = append(inserted, v.Clone())
		}
		m.Node.SetArr(append(inserted, m.Node.Arr()[at:]...))
		return resp.IntegerValue(int64(len(m.Node.Arr())))
	}, pre)
}

func cmdJSONARRINDEX(ctx *Context) error {
	if ctx.ArgCount() < 3 || ctx.ArgCount() > 5 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	value, err := parseJSONArg(ctx.Arg(2), true)
	if err != nil {
		return ctx.WriteError(err)
	}
	bounds := []int{0, 0}
	for i := 3; i < ctx.ArgCount(); i++ {
		if bounds[i-3], err = strconv.Atoi(ctx.ArgString(i)); err != nil {
			return ctx.WriteError(errJSONParseInteger)
		}
	}
	jv, err := getJSON(ctx, ctx.ArgString(0))
	if err != nil {
		return ctx.WriteError(err)
	}
	if jv == nil {
		return ctx.WriteError(errJSONPathMissing)
	}
	return jsonRead(ctx, 1, errJSONPathMissing, errJSONExpectArray, func(n *store.JNode) *resp.Value {
		if n.Kind != store.JArray {
			return nil
		}
		size := len(n.Arr())
		start, stop := bounds[0], bounds[1]
		if start < 0 {
			start = max(start+size, 0)
		}
		if stop <= 0 {
			stop += size
		}
		stop = min(stop, size)
		for i := start; i < stop; i++ {
			if jsonStrictEqual(n.Arr()[i], value) {
				return resp.IntegerValue(int64(i))
			}
		}
		return resp.IntegerValue(-1)
	})
}

// jsonStrictEqual compares as JSON.ARRINDEX does: an integer never equals
// a float.
func jsonStrictEqual(a, b *store.JNode) bool {
	if (a.Kind == store.JFloat) != (b.Kind == store.JFloat) && a.IsNumber() && b.IsNumber() {
		return false
	}
	return a.Equal(b)
}

// cmdJSONARRPOP is JSON.ARRPOP key [FORMAT STRINGS|EXPAND1|EXPAND] [path
// [index]]. FORMAT alone is taken for the path, as RedisJSON takes it.
func cmdJSONARRPOP(ctx *Context) error {
	n := ctx.ArgCount()
	if n < 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	reply := jsonReplyStrings
	pathAt := 1
	if n >= 2 && !utf8.Valid(ctx.Arg(1)) {
		return ctx.WriteError(errJSONNotUTF8)
	}
	if n >= 3 && strings.EqualFold(ctx.ArgString(1), "FORMAT") && !utf8.Valid(ctx.Arg(2)) {
		// The FORMAT value is not text: FORMAT is the path and the index
		// follows the skipped argument.
		index := -1
		if n > 3 {
			if v, err := strconv.Atoi(ctx.ArgString(3)); err == nil {
				index = v
			}
		}
		return jsonArrPopAt(ctx, reply, 1, index)
	}
	if n >= 3 && strings.EqualFold(ctx.ArgString(1), "FORMAT") {
		f, err := parseJSONReplyFormat(ctx.ArgString(2))
		if err == nil && f == jsonReplyString {
			err = errJSONReplyFormat
		}
		if err != nil {
			return ctx.WriteError(err)
		}
		if !ctx.Writer.IsRESP3() {
			return ctx.WriteError(errJSONFormatRESP2)
		}
		reply, pathAt = f, 3
	}
	index := -1
	if pathAt+1 < n {
		if v, err := strconv.Atoi(ctx.ArgString(pathAt + 1)); err == nil {
			index = v
		}
	}
	return jsonArrPopAt(ctx, reply, pathAt, index)
}

// jsonArrPopAt runs JSON.ARRPOP with the path at argument pathAt.
func jsonArrPopAt(ctx *Context, reply jsonReplyFormat, pathAt, index int) error {
	if pathAt < ctx.ArgCount() && !utf8.Valid(ctx.Arg(pathAt)) {
		return ctx.WriteError(errJSONNotUTF8)
	}
	key := ctx.ArgString(0)
	if reply != jsonReplyStrings {
		// RedisJSON refuses a legacy path before it reads the key.
		if jsonPathArgLegacy(ctx, pathAt) {
			return ctx.WriteError(errJSONLegacyFormat)
		}
	}
	jv, path, err := jsonWriteTargets(ctx, pathAt)
	if err != nil {
		return ctx.WriteError(err)
	}
	popped := func(n *store.JNode) *resp.Value {
		if reply == jsonReplyStrings {
			return jsonBulk(n)
		}
		return jsonRESP3(n, reply, nil)
	}
	var replies []*resp.Value
	// last is the reply of the last array matched, which a legacy path
	// answers with, as RedisJSON does.
	var last *resp.Value
	var opErr error
	jsonWrite(ctx, key, jv, func() bool {
		changed := false
		matches := path.EvalPaths(jv.Root)
		replies = make([]*resp.Value, len(matches))
		for i := range replies {
			replies[i] = resp.NullBulkString()
		}
		for _, i := range jsonEditOrder(ctx, matches) {
			m := matches[i]
			if m.Node.Kind != store.JArray {
				continue
			}
			cur, ok := m.Follow(jv.Root)
			if !ok {
				opErr = errJSONPathMissing
				return changed
			}
			if m = cur; m.Node.Kind != store.JArray {
				continue
			}
			// A legacy path announces the pop of any array it finds,
			// an empty one too.
			if path.Legacy {
				ctx.jsonMatched = true
			}
			arr := m.Node.Arr()
			if len(arr) == 0 {
				last = resp.NullBulkString()
				continue
			}
			at := index
			if at < 0 {
				at += len(arr)
			}
			at = min(max(at, 0), len(arr)-1)
			last = popped(arr[at])
			replies[i] = last
			copy(arr[at:], arr[at+1:])
			m.Node.SetArr(arr[:len(arr)-1])
			changed = true
		}
		return changed
	})
	if opErr != nil {
		return ctx.WriteError(opErr)
	}
	if !path.Legacy {
		return ctx.WriteArray(replies)
	}
	if last == nil {
		return ctx.WriteError(errJSONNotArray)
	}
	return ctx.WriteValue(last)
}

func cmdJSONARRTRIM(ctx *Context) error {
	if ctx.ArgCount() != 4 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	start, err1 := strconv.Atoi(ctx.ArgString(2))
	stop, err2 := strconv.Atoi(ctx.ArgString(3))
	if err1 != nil || err2 != nil {
		return ctx.WriteError(errJSONParseInteger)
	}
	return jsonModify(ctx, 1, errJSONNotArray, store.JArray, nil, func(_ *store.JSONValue, m store.JSONMatch) *resp.Value {
		if m.Node.Kind != store.JArray {
			return nil
		}
		size := len(m.Node.Arr())
		from, to := start, stop
		if from < 0 {
			from = max(from+size, 0)
		}
		if to < 0 {
			to += size
		}
		to = min(to, size-1)
		if from >= size || from > to {
			m.Node.SetArr([]*store.JNode{})
		} else {
			m.Node.SetArr(append([]*store.JNode(nil), m.Node.Arr()[from:to+1]...))
		}
		return resp.IntegerValue(int64(len(m.Node.Arr())))
	})
}

func cmdJSONTOGGLE(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	jv, path, err := jsonWriteTargets(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	var replies []*resp.Value
	var last *store.JNode
	var opErr error
	jsonWrite(ctx, key, jv, func() bool {
		jv.TrackSize()
		for _, m := range path.EvalPaths(jv.Root) {
			if m.Node.Kind != store.JBool {
				replies = append(replies, resp.NullBulkString())
				continue
			}
			cur, ok := m.Follow(jv.Root)
			if !ok {
				opErr = errJSONPathMissing
				break
			}
			if m = cur; m.Node.Kind != store.JBool {
				opErr = jsonWrongType(store.JBool)
				break
			}
			m.Node.SetBool(!m.Node.Bool())
			last = m.Node
			replies = append(replies, resp.IntegerValue(boolInt64(m.Node.Bool())))
		}
		return last != nil
	})
	if opErr != nil {
		return ctx.WriteError(opErr)
	}
	if !path.Legacy {
		return ctx.WriteArray(replies)
	}
	if last == nil {
		return ctx.WriteError(errJSONNotBool)
	}
	return ctx.WriteBulkString(strconv.FormatBool(last.Bool()))
}

func cmdJSONCLEAR(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	key := ctx.ArgString(0)
	jv, path, err := jsonWriteTargets(ctx, 1)
	if err != nil {
		return ctx.WriteError(err)
	}
	cleared := 0
	var opErr error
	jsonWrite(ctx, key, jv, func() bool {
		// RedisJSON picks the values to clear before clearing any, so a
		// path a union names twice counts twice.
		matches := path.EvalPaths(jv.Root)
		clear := matches[:0]
		for _, m := range matches {
			if jsonClearable(m.Node) {
				clear = append(clear, m)
			}
		}
		for _, m := range clear {
			cur, ok := m.Follow(jv.Root)
			if !ok {
				opErr = errJSONPathMissing
				break
			}
			m = cur
			switch m.Node.Kind {
			case store.JArray:
				m.Node.SetArr([]*store.JNode{})
			case store.JObject:
				m.Node.ClearMembers()
			case store.JInt, store.JUint, store.JFloat:
				*m.Node = store.JNode{Kind: store.JInt}
			default:
				continue
			}
			cleared++
		}
		return cleared > 0
	})
	if opErr != nil {
		return ctx.WriteError(opErr)
	}
	return ctx.WriteInteger(int64(cleared))
}

// jsonClearable is what JSON.CLEAR counts: a non-empty array or object, or
// a number other than zero.
func jsonClearable(n *store.JNode) bool {
	switch n.Kind {
	case store.JArray:
		return len(n.Arr()) > 0
	case store.JObject:
		return len(n.Keys()) > 0
	case store.JInt:
		return n.Int() != 0
	case store.JUint:
		return n.Uint() != 0
	case store.JFloat:
		return n.Float() != 0
	}
	return false
}
