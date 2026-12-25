package command

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	lua "github.com/cachestorm/cachestorm/third_party/gopherlua"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// Chunk names Redis 7 gives EVAL scripts and function libraries. They show up
// in Lua error messages ("user_script:1: ...") and, prefixed with '@', in the
// "script: <name>, on @user_script:1." suffix of a script error reply.
const (
	luaChunkScript   = "user_script"
	luaChunkFunction = "user_function"
	luaMaxReplyDepth = 1000
)

// scriptRun is the state of one script invocation on behalf of a client.
// redis.call and redis.pcall dispatch through the router's registered
// handlers with ctx, a copy of the caller's context: state a command changes
// inside the script stays inside the script.
type scriptRun struct {
	ctx      *Context
	router   *Router
	engine   *ScriptEngine
	guard    ScriptCallGuard
	readOnly bool
	// name identifies the script in error replies: the SHA1 for EVAL, the
	// function name for FCALL.
	name  string
	chunk string
	// aclErr records an ACL refusal. It aborts the script with that error
	// even when the script caught the Lua error with pcall.
	aclErr error
	// wrote records that the script ran a write. Like Redis, a script is
	// refused for memory only before its first write, so it is never left
	// half applied.
	wrote bool
	// parent is the context of the EVAL/FCALL itself. The writes the script
	// performs are recorded on it, so the AOF and the replicas receive the
	// script's effects rather than the script.
	parent *Context
	// slot is the slot of the keys the script used, plus one; crossSlot
	// lifts the single-slot rule (allow-cross-slot-keys).
	slot      int
	crossSlot bool
	// compatSlot carries the cluster compatibility check of the EVAL or
	// FCALL into the commands the script runs.
	compatSlot int

	// The script as running (see script_busy.go): when it started, how to
	// stop it, whether it is an EVAL, sent by a master, the command that
	// runs it, killed by SCRIPT/FUNCTION KILL, and whether it has called
	// a write, after which it cannot be killed.
	started    time.Time
	cancel     context.CancelFunc
	eval       bool
	fromMaster bool
	command    []string
	killed     atomic.Bool
	dirty      atomic.Bool
	// thaw ends the expiry freeze the script runs under.
	thaw func()
}

func newScriptRun(ctx *Context, e *ScriptEngine, name, chunk string, readOnly bool) *scriptRun {
	sc := *ctx
	sc.InExec = true
	sc.propagate = nil
	sc.propagateSet = false
	ctx.PropagateAs()
	return &scriptRun{
		parent:   ctx,
		ctx:      &sc,
		router:   ctx.router,
		engine:   e,
		guard:    scriptGuard(ctx),
		readOnly: readOnly,
		name:     name,
		chunk:    chunk,
		slot:     ctx.commandSlot(),

		compatSlot: ctx.compatSlot,
	}
}

const errWriterAsReadOnly = replyError("ERR Can not execute a script with write flag using *_ro command.")

const errNoClusterScript = "ERR Can not run script on cluster, 'no-cluster' flag is set."

// replyError is an error whose text is sent to the client verbatim; Redis'
// texts are capitalised and some end with a period.
type replyError string

func (e replyError) Error() string { return string(e) }

// luaErrTable builds the {err=msg} table Redis uses for error replies.
func luaErrTable(L *lua.LState, msg string) *lua.LTable {
	tbl := L.NewTable()
	tbl.RawSetString("err", lua.LString(msg))
	return tbl
}

// raiseLuaErr raises a Redis-style error table, which a script error handler
// turns into "<msg> script: <name>, on @user_script:<line>.".
func raiseLuaErr(L *lua.LState, msg string) {
	L.Error(luaErrTable(L, msg), 0)
}

// luaErrorText formats msg the way Redis' luaPushErrorBuff does: "-CODE msg"
// keeps its code, anything else gets the generic ERR code.
func luaErrorText(msg string) string {
	if strings.HasPrefix(msg, "-") {
		if sp := strings.IndexByte(msg, ' '); sp >= 0 {
			return msg[1:sp] + " " + strings.Trim(msg[sp+1:], "\r\n")
		}
		return "ERR " + strings.Trim(msg[1:], "\r\n")
	}
	return "ERR " + strings.Trim(msg, "\r\n")
}

// formatLuaNumber renders a redis.call number argument the way Redis 7.4
// does (fpconv_dtoa): the shortest round-trip form, integers in plain digits.
func formatLuaNumber(n float64) string {
	if n == math.Trunc(n) && math.Abs(n) < 1e21 {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return strconv.FormatFloat(n, 'g', -1, 64)
}

// luaCallArgs converts the redis.call arguments to command arguments.
// Booleans are accepted as "1"/"0" for backward compatibility; Redis refuses
// them along with every other non-string, non-number value.
func luaCallArgs(L *lua.LState) ([]string, string) {
	n := L.GetTop()
	if n == 0 {
		return nil, "ERR Please specify at least one argument for this redis lib call"
	}
	argv := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		switch v := L.Get(i).(type) {
		case lua.LString:
			argv = append(argv, string(v))
		case lua.LNumber:
			argv = append(argv, formatLuaNumber(float64(v)))
		case lua.LBool:
			if bool(v) {
				argv = append(argv, "1")
			} else {
				argv = append(argv, "0")
			}
		default:
			return nil, "ERR Lua redis lib command arguments must be strings or integers"
		}
	}
	return argv, ""
}

// luaCallFunc returns the redis.call (raise=true) or redis.pcall binding.
func (r *scriptRun) luaCallFunc(raise bool) lua.LGFunction {
	return func(L *lua.LState) int {
		v, isErr := r.call(L)
		if isErr && raise {
			L.Error(v, 0)
			return 0
		}
		L.Push(v)
		return 1
	}
}

// luaSetResp implements redis.setresp: the protocol the commands the script
// runs reply in.
func (r *scriptRun) luaSetResp(L *lua.LState) int {
	if L.GetTop() != 1 {
		raiseLuaErr(L, "ERR redis.setresp() requires one argument.")
	}
	v := L.ToInt(1)
	if v != 2 && v != 3 {
		raiseLuaErr(L, "ERR RESP version must be 2 or 3.")
	}
	r.ctx.scriptRESP3 = v == 3
	return 0
}

// luaACLCheckCmd implements redis.acl_check_cmd: whether the script's user
// may run the command with these arguments.
func (r *scriptRun) luaACLCheckCmd(L *lua.LState) int {
	argv, argErr := luaCallArgs(L)
	if argErr != "" {
		raiseLuaErr(L, argErr)
	}
	if r.router != nil {
		name := CanonicalName(argv[0])
		if _, ok := r.router.Get(name); !ok {
			raiseLuaErr(L, "ERR Invalid command passed to redis.acl_check_cmd()")
		}
		if !checkArity(name, len(argv)-1) {
			raiseLuaErr(L, "ERR Wrong number of args for redis.acl_check_cmd()")
		}
	}
	L.Push(lua.LBool(r.guard == nil || r.guard(argv[0], argv[1:]) == nil))
	return 1
}

// call runs one redis.call / redis.pcall and returns its reply converted to
// Lua, and whether the reply is an error.
func (r *scriptRun) call(L *lua.LState) (lua.LValue, bool) {
	argv, argErr := luaCallArgs(L)
	if argErr != "" {
		return luaErrTable(L, argErr), true
	}
	if r.aclErr != nil {
		return luaErrTable(L, r.aclErr.Error()), true
	}
	if r.guard != nil {
		if err := r.guard(argv[0], argv[1:]); err != nil {
			r.aclErr = err
			return r.rejectCall(L, CanonicalName(argv[0]), argv[1:], err.Error()), true
		}
	}
	if r.router == nil {
		return r.legacyCall(L, argv)
	}

	name := CanonicalName(argv[0])
	if _, ok := r.router.Get(name); !ok {
		return luaErrTable(L, "ERR Unknown Redis command called from script"), true
	}
	if !checkArity(name, len(argv)-1) {
		return r.rejectCall(L, name, argv[1:], "ERR Wrong number of args calling Redis command from script"), true
	}
	if scriptForbidden(name) {
		return r.rejectCall(L, name, argv[1:], "ERR This Redis command is not allowed from script"), true
	}
	if r.readOnly && (commandHasFlag(name, "write") || replicatedReads[name]) {
		return r.rejectCall(L, name, argv[1:], "ERR Write commands are not allowed from read-only scripts."), true
	}

	if !r.wrote && overMemoryFor(r.ctx, name) {
		return r.rejectCall(L, name, argv[1:], errOOM.Error()), true
	}

	args := make([][]byte, len(argv)-1)
	for i, a := range argv[1:] {
		args[i] = []byte(a)
	}
	if r.ctx.ReplicaReadOnly && name != "PFCOUNT" && (commandHasFlag(name, "write") || r.router.Persisted(name, args)) {
		return r.rejectCall(L, name, argv[1:], "READONLY You can't write against a read only replica."), true
	}
	if msg := r.routingError(name, args); msg != "" {
		return r.rejectCall(L, name, argv[1:], msg), true
	}
	r.compatCheck(name, args)
	if commandHasFlag(name, "write") {
		r.dirty.Store(true)
	}
	r.monitorScriptCall(argv[0], name, args)
	reply, recorded := runQueuedCommand(r.ctx, queuedCommand{cmd: name, args: args})
	if len(recorded) > 0 {
		r.parent.propagate = append(r.parent.propagate, recorded...)
	}
	if reply.Type != resp.TypeError && commandHasFlag(name, "write") {
		r.wrote = true
	}
	if reply.Type == resp.TypeError {
		return countedErrTable(L, reply.Err), true
	}
	return respToLua(L, reply, r.ctx.scriptRESP3), false
}

// replicatedReads are the commands that write nothing a client sees but can
// reach the replicas, so a read-only script may not call them.
var replicatedReads = map[string]bool{"PFCOUNT": true, "PUBLISH": true, "SPUBLISH": true}

// rejectCall refuses a redis.call before the command runs: the error is
// counted now, and the command's rejected calls, as Redis' scriptCall does.
func (r *scriptRun) rejectCall(L *lua.LState, name string, argv []string, msg string) *lua.LTable {
	args := make([][]byte, len(argv))
	for i, a := range argv {
		args[i] = []byte(a)
	}
	recordRejected(name, args)
	countErrorReply(msg)
	return countedErrTable(L, msg)
}

// countedErrTable is the error table of a redis.call error already counted
// in the error statistics; the flag keeps the script's reply from counting it
// again.
func countedErrTable(L *lua.LState, msg string) *lua.LTable {
	tbl := luaErrTable(L, msg)
	tbl.RawSetString("ignore_errors_stats_update", lua.LTrue)
	return tbl
}

// legacyCall serves redis.call for a script run without a router (a handler
// invoked directly rather than through Router.Execute): it uses the engine's
// built-in command subset, which reports errors as plain strings.
func (r *scriptRun) legacyCall(L *lua.LState, argv []string) (v lua.LValue, isErr bool) {
	defer func() {
		if rec := recover(); rec != nil {
			v, isErr = luaErrTable(L, fmt.Sprintf("ERR %v", rec)), true
		}
	}()
	return r.engine.executeCommand(nil, L, argv[0], argv[1:]), false
}

// scriptForbidden reports whether Redis refuses cmd inside a script. The
// container commands carry no flags of their own, but every one of their
// subcommands is flagged noscript.
func scriptForbidden(cmd string) bool {
	switch cmd {
	case "SCRIPT", "FUNCTION", "CONFIG", "CLIENT", "ACL", "LATENCY", "MODULE":
		return true
	}
	return commandHasFlag(cmd, "noscript")
}

func commandHasFlag(cmd, flag string) bool {
	spec, ok := redisCommandSpecs[cmd]
	if !ok {
		return false
	}
	for _, f := range spec.Flags {
		if f == flag {
			return true
		}
	}
	return false
}

// respToLua converts a command reply to Lua the way Redis does for RESP2:
// integers become numbers, bulk strings strings, a null bulk or array false,
// arrays tables, a status {ok=...} and an error {err=...}.
func respToLua(L *lua.LState, v *resp.Value, resp3 bool) lua.LValue {
	if v == nil {
		return lua.LFalse
	}
	switch v.Type {
	case resp.TypeInteger:
		return lua.LNumber(v.Int)
	case resp.TypeBulkString:
		if v.IsNull {
			return lua.LFalse
		}
		return lua.LString(v.Bulk)
	case resp.TypeSimpleString:
		tbl := L.NewTable()
		tbl.RawSetString("ok", lua.LString(v.Str))
		return tbl
	case resp.TypeError:
		return luaErrTable(L, v.Err)
	case resp.TypeNull:
		if resp3 {
			return lua.LNil
		}
		return lua.LFalse
	case resp.TypeArray, resp.TypeSet:
		if v.IsNull {
			if resp3 {
				return lua.LNil
			}
			return lua.LFalse
		}
		if resp3 && v.Type == resp.TypeSet {
			// Redis' RESP3 set: {set={member=true, ...}}.
			members := L.CreateTable(0, len(v.Array))
			for _, item := range v.Array {
				members.RawSet(respToLua(L, item, resp3), lua.LTrue)
			}
			tbl := L.CreateTable(0, 1)
			tbl.RawSetString("set", members)
			return tbl
		}
		tbl := L.CreateTable(len(v.Array), 0)
		for _, item := range v.Array {
			tbl.Append(respToLua(L, item, resp3))
		}
		return tbl
	case resp.TypeMap:
		pairs := v.Array
		if v.Map != nil {
			keys := make([]string, 0, len(v.Map))
			for k := range v.Map {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			pairs = make([]*resp.Value, 0, 2*len(keys))
			for _, k := range keys {
				pairs = append(pairs, resp.BulkString(k), v.Map[k])
			}
		}
		if resp3 {
			// Redis' RESP3 map: {map={key=value, ...}}.
			fields := L.CreateTable(0, len(pairs)/2)
			for i := 0; i+1 < len(pairs); i += 2 {
				fields.RawSet(respToLua(L, pairs[i], resp3), respToLua(L, pairs[i+1], resp3))
			}
			tbl := L.CreateTable(0, 1)
			tbl.RawSetString("map", fields)
			return tbl
		}
		tbl := L.CreateTable(len(pairs), 0)
		for _, item := range pairs {
			tbl.Append(respToLua(L, item, resp3))
		}
		return tbl
	case resp.TypeDouble:
		f, err := strconv.ParseFloat(v.Str, 64)
		if err != nil {
			f = math.NaN()
		}
		if !resp3 {
			return lua.LString(v.Str)
		}
		tbl := L.CreateTable(0, 1)
		tbl.RawSetString("double", lua.LNumber(f))
		return tbl
	case resp.TypeBoolean:
		return lua.LBool(v.Int != 0)
	case resp.TypeBigNumber:
		if !resp3 {
			return lua.LString(v.Str)
		}
		tbl := L.CreateTable(0, 1)
		tbl.RawSetString("big_number", lua.LString(v.Str))
		return tbl
	case resp.TypeVerbatim:
		if !resp3 {
			return lua.LString(v.Bulk)
		}
		inner := L.CreateTable(0, 2)
		inner.RawSetString("format", lua.LString(v.Str))
		inner.RawSetString("string", lua.LString(v.Bulk))
		tbl := L.CreateTable(0, 1)
		tbl.RawSetString("verbatim_string", inner)
		return tbl
	default:
		return lua.LFalse
	}
}

// luaToResp converts a script's return value to a reply the way Redis does:
// a number becomes an integer (truncated), a string a bulk string, true 1,
// false and nil a null, {ok=...} a status, {err=...} an error, and any other
// table an array that stops at the first nil.
func luaToResp(v lua.LValue, name string, depth int, resp3 bool) *resp.Value {
	switch val := v.(type) {
	case lua.LString:
		return resp.BulkString(string(val))
	case lua.LBool:
		if resp3 {
			// After redis.setresp(3) a Lua boolean is a RESP3 boolean.
			return resp.BooleanValue(bool(val))
		}
		if bool(val) {
			return resp.IntegerValue(1)
		}
		return resp.NullValue()
	case lua.LNumber:
		return resp.IntegerValue(luaNumberToInt(float64(val)))
	case *lua.LTable:
		if depth >= luaMaxReplyDepth {
			return resp.ErrorValue("ERR reached lua stack limit")
		}
		if _, ok := val.RawGetString("err").(lua.LString); ok {
			return luaErrReply(val, name)
		}
		if ok, isStr := val.RawGetString("ok").(lua.LString); isStr {
			return resp.SimpleString(string(ok))
		}
		if d, isNum := val.RawGetString("double").(lua.LNumber); isNum {
			return resp.DoubleValue(formatReplyDouble(float64(d)))
		}
		if n, isStr := val.RawGetString("big_number").(lua.LString); isStr {
			return resp.BigNumberValue(string(n))
		}
		if m, isTbl := val.RawGetString("map").(*lua.LTable); isTbl {
			var pairs []*resp.Value
			m.ForEach(func(k, v lua.LValue) {
				pairs = append(pairs, luaToResp(k, name, depth+1, resp3), luaToResp(v, name, depth+1, resp3))
			})
			return resp.PairsValue(append([]*resp.Value{}, pairs...))
		}
		if set, isTbl := val.RawGetString("set").(*lua.LTable); isTbl {
			members := []*resp.Value{}
			set.ForEach(func(k, _ lua.LValue) {
				members = append(members, luaToResp(k, name, depth+1, resp3))
			})
			return resp.SetValue(members)
		}
		if vs, isTbl := val.RawGetString("verbatim_string").(*lua.LTable); isTbl {
			format, okF := vs.RawGetString("format").(lua.LString)
			text, okS := vs.RawGetString("string").(lua.LString)
			if okF && okS {
				return resp.VerbatimValue(string(format), string(text))
			}
		}
		items := make([]*resp.Value, 0, val.Len())
		for i := 1; ; i++ {
			item := val.RawGetInt(i)
			if item == lua.LNil {
				break
			}
			items = append(items, luaToResp(item, name, depth+1, resp3))
		}
		return resp.ArrayValue(items)
	default:
		return resp.NullValue()
	}
}

// formatReplyDouble formats a double reply as Redis' addReplyDouble does: the
// shortest text that reads back as the same value, and inf, -inf or nan.
func formatReplyDouble(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsNaN(f):
		return "nan"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// luaNumberToInt truncates like Redis' (long long) cast; a value out of range
// (or NaN) gives what that cast yields on x86-64, the minimum int64.
func luaNumberToInt(f float64) int64 {
	if math.IsNaN(f) || f >= math.MaxInt64 || f < math.MinInt64 {
		return math.MinInt64
	}
	return int64(f)
}

// luaErrReply turns an {err=msg[, source=, line=]} table into an error reply;
// the location suffix is present when the error was raised.
func luaErrReply(tbl *lua.LTable, name string) *resp.Value {
	msg := "ERR unknown error"
	if s, ok := tbl.RawGetString("err").(lua.LString); ok {
		msg = string(s)
	}
	src, hasSrc := tbl.RawGetString("source").(lua.LString)
	line, hasLine := tbl.RawGetString("line").(lua.LNumber)
	if hasSrc && hasLine {
		msg = fmt.Sprintf("%s script: %s, on %s:%d.", msg, name, string(src), int64(line))
	}
	v := resp.ErrorValue(msg)
	v.Counted = tbl.RawGetString("ignore_errors_stats_update") == lua.LTrue
	return v
}

// errHandler is the message handler for the script's protected call. Like
// Redis' __redis__err__handler it turns a plain error into {err='ERR ...'}
// and records the script line the error was raised on.
func (r *scriptRun) errHandler(L *lua.LState) *lua.LFunction {
	return L.NewFunction(func(L *lua.LState) int {
		obj := L.Get(1)
		tbl, ok := obj.(*lua.LTable)
		if !ok {
			tbl = luaErrTable(L, "ERR "+obj.String())
		}
		for lvl := 0; ; lvl++ {
			dbg, ok := L.GetStack(lvl)
			if !ok {
				break
			}
			if _, err := L.GetInfo("Sl", dbg, lua.LNil); err == nil && dbg.Source == r.chunk {
				tbl.RawSetString("source", lua.LString("@"+r.chunk))
				tbl.RawSetString("line", lua.LNumber(dbg.CurrentLine))
				break
			}
		}
		L.Push(tbl)
		return 1
	})
}

// finish converts the outcome of the script's protected call to a reply.
func (r *scriptRun) finish(L *lua.LState, tctx context.Context, err error) *resp.Value {
	if r.aclErr != nil {
		v := resp.ErrorValue(r.aclErr.Error())
		v.Counted = true
		return v
	}
	if err != nil {
		if r.killed.Load() {
			return r.killedReply(err)
		}
		if tctx.Err() != nil {
			return resp.ErrorValue(fmt.Sprintf("ERR script timeout exceeded %.0f seconds", luaScriptTimeout.Seconds()))
		}
		if apiErr, ok := err.(*lua.ApiError); ok {
			if tbl, ok := apiErr.Object.(*lua.LTable); ok {
				return luaErrReply(tbl, r.name)
			}
			return resp.ErrorValue("ERR " + apiErr.Object.String())
		}
		return resp.ErrorValue("ERR " + err.Error())
	}
	ret := L.Get(-1)
	L.Pop(1)
	return luaToResp(ret, r.name, 0, r.ctx.scriptRESP3)
}

// luaCompileError renders a gopher-lua syntax error close to Redis'
// "user_script:1: <message>" shape.
func luaCompileError(err error) string {
	msg := err.Error()
	if apiErr, ok := err.(*lua.ApiError); ok && apiErr.Object != nil {
		msg = apiErr.Object.String()
	}
	msg = strings.Join(strings.Fields(msg), " ")
	for _, chunk := range []string{luaChunkScript, luaChunkFunction} {
		prefix := chunk + " line:"
		if strings.HasPrefix(msg, prefix) {
			rest := msg[len(prefix):]
			end := strings.IndexByte(rest, '(')
			if end > 0 {
				lineNo := rest[:end]
				if close := strings.Index(rest, ") "); close >= 0 {
					rest = rest[close+2:]
				}
				return chunk + ":" + lineNo + ": " + rest
			}
		}
		if strings.HasPrefix(msg, chunk+" at EOF:") {
			return chunk + ": " + strings.TrimSpace(msg[len(chunk)+1:])
		}
	}
	return msg
}

// scriptShebang holds what a "#!lua" first line declares.
type scriptShebang struct {
	noWrites  bool
	noCluster bool
	crossSlot bool
}

// parseScriptShebang strips a Redis 7 "#!lua [flags=...]" first line from an
// EVAL script, keeping the line count so error lines stay right.
func parseScriptShebang(script string) (string, scriptShebang, string) {
	var sb scriptShebang
	if !strings.HasPrefix(script, "#!") {
		// A script without a shebang runs in Redis' compatibility mode,
		// where it may use keys of any slot the node serves.
		sb.crossSlot = true
		return script, sb, ""
	}
	line := script
	rest := ""
	if nl := strings.IndexByte(script, '\n'); nl >= 0 {
		line, rest = script[:nl], script[nl:]
	}
	parts := strings.Fields(line[2:])
	if len(parts) == 0 || parts[0] != "lua" {
		engine := ""
		if len(parts) > 0 {
			engine = parts[0]
		}
		return "", sb, "ERR Unexpected engine in script shebang: #!" + engine
	}
	for _, p := range parts[1:] {
		if !strings.HasPrefix(p, "flags=") {
			return "", sb, "ERR Unknown lua shebang option: " + p
		}
		for _, f := range strings.Split(strings.TrimPrefix(p, "flags="), ",") {
			switch f {
			case "no-writes":
				sb.noWrites = true
			case "no-cluster":
				sb.noCluster = true
			case "allow-cross-slot-keys":
				sb.crossSlot = true
			case "", "allow-oom", "allow-stale":
			default:
				return "", sb, "ERR Unexpected flag in script shebang: " + f
			}
		}
	}
	return rest, sb, ""
}

// compileScript reports the Redis-style compile error for script, or "".
func (e *ScriptEngine) compileScript(script string) string {
	body, _, errMsg := parseScriptShebang(script)
	if errMsg != "" {
		return errMsg
	}
	L := lua.NewState(lua.Options{SkipOpenLibs: true})
	defer L.Close()
	if _, err := L.Load(strings.NewReader(body), luaChunkScript); err != nil {
		return "ERR Error compiling script (new function): " + luaCompileError(err)
	}
	return ""
}

// lookupScript returns the cached script for sha (case-insensitive).
func (e *ScriptEngine) lookupScript(sha string) (string, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	script, ok := e.scripts[strings.ToLower(sha)]
	return script, ok
}

// runScript runs an EVAL/EVALSHA script for the client in ctx and returns
// its reply. A script that compiles is added to the script cache, as Redis
// does for EVAL.
func (e *ScriptEngine) runScript(ctx *Context, script string, keys, args []string, readOnly bool) *resp.Value {
	body, sb, errMsg := parseScriptShebang(script)
	if errMsg != "" {
		return resp.ErrorValue(errMsg)
	}
	if sb.noCluster && ctx.clusterState() != nil {
		return resp.ErrorValue(errNoClusterScript)
	}
	if readOnly && strings.HasPrefix(script, "#!") && !sb.noWrites {
		return resp.ErrorValue(errWriterAsReadOnly.Error())
	}
	if sb.noCluster {
		noteClusterIncompatible()
	}
	run := newScriptRun(ctx, e, ScriptSHA(script), luaChunkScript, readOnly || sb.noWrites)
	run.crossSlot = sb.crossSlot
	L := e.newState(keys, args, run.guard, run)
	defer L.Close()

	fn, err := L.Load(strings.NewReader(body), luaChunkScript)
	if err != nil {
		return resp.ErrorValue("ERR Error compiling script (new function): " + luaCompileError(err))
	}
	e.cacheEvalScript(script)
	protectGlobals(L)

	// No time limit, as in Redis: SCRIPT KILL stops the script.
	tctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	L.SetContext(tctx)
	run.begin(cancel, true)
	defer run.end()

	L.Push(fn)
	err = L.PCall(0, 1, run.errHandler(L))
	return run.finish(L, tctx, err)
}
