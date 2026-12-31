package command

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cachestorm/cachestorm/internal/acl"
	"github.com/cachestorm/cachestorm/internal/cluster"
	"github.com/cachestorm/cachestorm/internal/logger"
	"github.com/cachestorm/cachestorm/internal/names"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

type CommandDef struct { //nolint:revive // Command prefix is intentional for clarity
	Name    string
	Handler func(ctx *Context) error
	Arity   int
	Flags   []string
	// traits is what dispatch looks up by name on every call, resolved
	// once when the command is registered.
	traits *commandTraits
}

type Router struct {
	mu sync.RWMutex
	// scripts are the EVALs and FCALLs running (see script_busy.go), and
	// scriptMonitor shows MONITOR the commands they run.
	scripts       runningScripts
	scriptMonitor atomic.Pointer[func(db int, raw, cmd string, args [][]byte)]
	// hot is what dispatch reads on every command, published as one value
	// so a command takes no lock on the router: an RLock is an atomic add
	// on a cache line every core shares, and several per command made
	// throughput fall as clients ran on more cores. Every change of a field
	// it copies stores nil under mu; the next reader rebuilds it.
	hot              atomic.Pointer[routerHot]
	commands         map[string]*CommandDef
	functionRegistry *FunctionRegistry
	searchIndexes    *search.IndexManager
	tagFanout        TagFanout
	migrateTLS       *tls.Config
	// duplicates records command names registered more than once. Register is
	// last-write-wins, so a second registration silently replaced the first;
	// six names were registered in two files at once and nothing said so.
	duplicates map[string]struct{}
	// disabled holds the commands Unregister took out of service: clients
	// no longer reach them, but an AOF, a snapshot or a replication stream
	// written while they were served still replays through ExecuteSilent.
	disabled    map[string]*CommandDef
	requirePass string
	postExecute func(ctx *Context, db int, cmd string, args [][]byte) error
	// postExec receives the commands an EXEC ran, so the transaction is
	// persisted as one unit instead of command by command.
	postExec   func(ctx *Context, cmds []ExecutedCommand) error
	writeCheck func(string, [][]byte) error
	// persisted reports whether a command is recorded in the AOF and the
	// replication stream; script effects are filtered through it.
	persisted func(cmd string, args [][]byte) bool
	// port is the TCP port the server listens on, for INFO.
	port int
	// replInfo renders the INFO replication section.
	replInfo         func() string
	snapshotSave     func(bool) error
	snapshotLastSave func() int64
	snapshotInfo     func() string
	aofRewrite       func() error
	backup           BackupController
	slotMigration    SlotMigrationController
	configHooks      *ConfigHooks
	serverStatus     func() ServerStatus
	trackingHooks    *TrackingHooks
	clientHooks      *ClientHooks
	shutdown         func(ShutdownOptions) error
	waitAOF          func(int64, int64, time.Duration, <-chan struct{}) (int64, int64, error)
	// cluster is the cluster state; nil when cluster mode is off.
	cluster *cluster.Cluster
}

// commandSpec is the arity, flags and key positions Redis reports for one of
// its commands (see redis_command_specs.go).
type commandSpec struct {
	Arity      int
	Flags      []string
	FirstKey   int
	LastKey    int
	KeyStep    int
	Categories []string
}

// arityError is the Redis reply for a call with the wrong number of
// arguments.
// arityError tells of a wrong number of arguments. As in Redis, a module
// command is named as its module registered it (VCARD, FT.SEARCH, json.set), a core one in
// lower case.
func arityError(cmd string) error {
	name := strings.ToLower(cmd)
	if m := moduleCommand(cmd); m != nil {
		name = m.name
	}
	return errors.New("ERR wrong number of arguments for '" + name + "' command")
}

// extensionSubcommands are subcommands CacheStorm adds to a Redis container
// command; they are left to the handler.
var extensionSubcommands = map[string]bool{"FUNCTION|CREATE": true}

var (
	containerMetaOnce sync.Once
	containerMeta     map[string]*commandMeta
)

// SubcommandError returns the error Redis gives a container command (CLIENT,
// XGROUP, ...) before running or queueing it: the subcommand is unknown, or
// the argument count does not fit it. It is nil for any other call.
func SubcommandError(cmd string, args [][]byte) error {
	if len(args) == 0 {
		return nil
	}
	return subcommandError(loadContainerMeta()[cmd], cmd, args)
}

func loadContainerMeta() map[string]*commandMeta {
	containerMetaOnce.Do(func() {
		containerMeta = make(map[string]*commandMeta)
		commandMetaOnce.Do(loadCommandMeta)
		for name, m := range commandMetaTable {
			if len(m.subs) > 0 {
				containerMeta[strings.ToUpper(name)] = m
			}
		}
		// Module commands with subcommands (FT.CONFIG, FT.CURSOR) are
		// containers too, checked as Redis checks them.
		for key := range redisModuleCommands {
			if mm := moduleCommand(key); mm != nil && len(mm.subs) > 0 {
				containerMeta[strings.ToUpper(key)] = mm.commandMeta
			}
		}
	})
	return containerMeta
}

func subcommandError(m *commandMeta, cmd string, args [][]byte) error {
	if m == nil || len(args) == 0 {
		return nil
	}
	sub := string(args[0])
	sm := m.subs[strings.ToLower(sub)]
	if sm == nil {
		if extensionSubcommands[cmd+"|"+strings.ToUpper(sub)] {
			return nil
		}
		return errUnknownSubcommand(sub, cmd)
	}
	if !arityFits(sm.arity, len(args)+1) {
		if moduleCommand(cmd) != nil {
			// A module's subcommand keeps the name it registered.
			return errors.New("ERR wrong number of arguments for '" + sm.name + "' command")
		}
		return arityError(sm.name)
	}
	return nil
}

// ArgumentError returns the error Redis gives a call whose argument count
// does not fit the command, or that names a subcommand it lacks or whose
// count does not fit; Redis checks these before anything else.
func ArgumentError(cmd string, args [][]byte) error {
	if CanonicalName(cmd) == "HOTKEYS" && legacyHotkeysCall(args) {
		return nil
	}
	if !checkArity(cmd, len(args)) {
		return arityError(cmd)
	}
	return SubcommandError(cmd, args)
}

// FullName is the name Redis gives a call in its errors: "container|sub"
// for a subcommand it knows, the command name otherwise, lower case.
func FullName(cmd string, args [][]byte) string {
	if len(args) > 0 && SubcommandError(cmd, args) == nil {
		if m := containerMeta[cmd]; m != nil {
			if sm := m.subs[strings.ToLower(string(args[0]))]; sm != nil {
				return sm.name
			}
		}
	}
	return strings.ToLower(cmd)
}

// checkArity reports whether args fits the Redis arity of cmd. The arity
// counts the command name; a negative arity is a minimum. Commands Redis does
// not have are not checked here.
func checkArity(cmd string, args int) bool {
	arity := 0
	if spec, ok := redisCommandSpecs[cmd]; ok {
		arity = spec.Arity
	} else if a, ok := moduleArities()[cmd]; ok {
		// Redis checks a module command against the arity its module
		// registered, before running or queuing it.
		arity = a
	} else {
		return true
	}
	n := args + 1
	if arity >= 0 {
		return n == arity
	}
	return n >= -arity
}

var (
	moduleArityOnce sync.Once
	moduleArityMap  map[string]int
)

// moduleArities maps the upper-case names of the module commands to the
// arity their COMMAND INFO gives.
func moduleArities() map[string]int {
	moduleArityOnce.Do(func() {
		moduleArityMap = make(map[string]int, len(redisModuleCommands))
		for key := range redisModuleCommands {
			if m := moduleCommand(key); m != nil {
				moduleArityMap[strings.ToUpper(key)] = m.arity
			}
		}
	})
	return moduleArityMap
}

// ExecutedCommand is one command an EXEC ran without an error reply, with
// the database it ran in.
type ExecutedCommand struct {
	Name string
	Args [][]byte
	DB   int
}

// routerHot is the router state every command reads; see Router.hot.
type routerHot struct {
	commands map[string]*CommandDef
	// byName finds the commands by the shared strings of their names.
	byName      *names.Table[*CommandDef]
	indexes     *search.IndexManager
	requirePass string
	postExecute func(ctx *Context, db int, cmd string, args [][]byte) error
	postExec    func(ctx *Context, cmds []ExecutedCommand) error
	writeCheck  func(string, [][]byte) error
	persisted   func(cmd string, args [][]byte) bool
}

// hotState returns the published state, building it when a change
// invalidated it. It is built under mu, so it never mixes the state from
// before a change with the state after.
func (r *Router) hotState() *routerHot {
	if h := r.hot.Load(); h != nil {
		return h
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.hot.Load(); h != nil {
		return h
	}
	h := &routerHot{
		commands:    maps.Clone(r.commands),
		requirePass: r.requirePass,
		postExecute: r.postExecute,
		postExec:    r.postExec,
		writeCheck:  r.writeCheck,
		persisted:   r.persisted,
		indexes:     r.searchIndexes,
		byName:      names.New(r.commands),
	}
	r.hot.Store(h)
	return h
}

// globalRouter is set during NewRouter() for access from command handlers (e.g. AUTH)
var globalRouter *Router

func NewRouter() *Router {
	r := &Router{
		commands:   make(map[string]*CommandDef),
		duplicates: make(map[string]struct{}),
	}
	globalRouter = r
	return r
}

// DuplicateRegistrations returns the command names that were registered more
// than once on this router. Production wiring should return an empty set.
func (r *Router) DuplicateRegistrations() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	names := make([]string, 0, len(r.duplicates))
	for name := range r.duplicates {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r *Router) ForkForReplay(s *store.Store, allowed []string) *Router {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n := &Router{commands: make(map[string]*CommandDef), duplicates: make(map[string]struct{}), functionRegistry: NewFunctionRegistry(s), searchIndexes: search.NewIndexManager()}
	for _, name := range allowed {
		def := r.commands[name]
		if def == nil {
			def = r.disabled[name]
		}
		if def != nil {
			copyDef := *def
			n.commands[name] = &copyDef
		}
	}
	return n
}

func (r *Router) FunctionRegistry() *FunctionRegistry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.functionRegistry
}

func (r *Router) SetFunctionRegistry(registry *FunctionRegistry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.functionRegistry = registry
}

// SearchIndexes returns the router's search indexes; nil means the
// process-wide manager.
// TagFanout sends a tag command to the other masters of a cluster: the
// cluster-wide INVALIDATE, TAGKEYS, TAGCOUNT, TAGLINK and TAGUNLINK run
// their part on this node and the rest through it.
type TagFanout interface {
	// Send sends cmd with args to every master but this node, at once, and
	// returns their replies; a master that could not be asked has Err set.
	Send(cmd string, args [][]byte) []FanoutReply
	// Ask sends cmd with args to the node id and returns its reply.
	Ask(node, cmd string, args [][]byte) FanoutReply
}

// FanoutReply is one master's answer to a fanned-out command.
type FanoutReply struct {
	Node  string
	Reply *resp.Value
	Err   error
}

// SetTagFanout installs the cluster's tag fan-out.
func (r *Router) SetTagFanout(f TagFanout) {
	r.mu.Lock()
	r.tagFanout = f
	r.mu.Unlock()
}

func (r *Router) fanout() TagFanout {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.tagFanout
}

func (r *Router) SearchIndexes() *search.IndexManager {
	return r.hotState().indexes
}

func (r *Router) SetSearchIndexes(m *search.IndexManager) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.searchIndexes = m
	r.hot.Store(nil)
}

func (r *Router) SetSnapshotHooks(save func(bool) error, lastSave func() int64, info func() string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshotSave, r.snapshotLastSave, r.snapshotInfo = save, lastSave, info
}

func (r *Router) snapshotHooks() (func(bool) error, func() int64, func() string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.snapshotSave, r.snapshotLastSave, r.snapshotInfo
}

// SetBackupController installs what BACKUP drives.
func (r *Router) SetBackupController(b BackupController) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backup = b
}

func (r *Router) backupController() BackupController {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.backup
}

// SetAOFRewriteHook installs the function BGREWRITEAOF starts a rewrite with.
func (r *Router) SetAOFRewriteHook(rewrite func() error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aofRewrite = rewrite
}

func (r *Router) aofRewriteHook() func() error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.aofRewrite
}

func (r *Router) SetRequirePass(password string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requirePass = password
	r.hot.Store(nil)
}

func (r *Router) RequirePass() string {
	return r.hotState().requirePass
}

func (r *Router) ValidatePassword(password string) bool {
	rp := r.hotState().requirePass

	if rp == "" {
		return true
	}

	// Constant-time comparison to prevent timing attacks
	expected := sha256.Sum256([]byte(rp))
	actual := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(expected[:], actual[:]) == 1
}

// PasswordHash returns the SHA256 hash of the configured password (for ACL integration)
func (r *Router) PasswordHash() string {
	rp := r.hotState().requirePass
	if rp == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(rp))
	return hex.EncodeToString(hash[:])
}

// Register adds a command to the router.
//
// Registration is REFUSED for a name that is already registered: the first
// handler wins and the later one is discarded. Register used to be plain
// last-write-wins with no diagnostic, and six command names ended up registered
// in two files at once. For REPLICAOF/SLAVEOF the two handlers were not
// equivalent — the stub cmdSLAVEOF discards both arguments and replies +OK — so
// which one answered depended entirely on the order of the Register*Commands
// calls in internal/server/server.go. Keeping the first handler removes that
// dependency: a later duplicate can no longer shadow an earlier one.
//
// A refused duplicate is still recorded (see DuplicateRegistrations) and logged,
// so the collision is reported rather than merely prevented. Logging happens
// after the lock is released so a log write never blocks dispatch.
func (r *Router) Register(def *CommandDef) {
	def.Name = CanonicalName(def.Name)
	r.mu.Lock()
	if _, exists := r.commands[def.Name]; exists {
		if r.duplicates == nil {
			r.duplicates = make(map[string]struct{})
		}
		r.duplicates[def.Name] = struct{}{}
		r.mu.Unlock()

		logger.Warn().
			Str("command", def.Name).
			Msg("duplicate command registration refused: the first handler is kept; " +
				"each command name must have exactly one registration site")
		return
	}
	def.traits = traitsOf(def.Name)
	r.commands[def.Name] = def
	r.hot.Store(nil)
	r.mu.Unlock()
}

// Unregister takes a command out of service: clients get the unknown command
// error, as from a server that does not have it, while replay keeps it.
func (r *Router) Unregister(name string) {
	name = CanonicalName(name)
	r.mu.Lock()
	if def, ok := r.commands[name]; ok {
		if r.disabled == nil {
			r.disabled = make(map[string]*CommandDef)
		}
		r.disabled[name] = def
	}
	delete(r.commands, name)
	r.hot.Store(nil)
	r.mu.Unlock()
}

// lookup is Get for the command of ctx, whose name is canonical.
func (r *Router) lookup(ctx *Context) (*CommandDef, bool) {
	hot := r.hotState()
	if cmd, ok := hot.byName.Get(ctx.Command); ok {
		return cmd, true
	}
	cmd, ok := hot.commands[CanonicalName(ctx.Command)]
	return cmd, ok
}

func (r *Router) Get(name string) (*CommandDef, bool) {
	cmd, ok := r.hotState().commands[CanonicalName(name)]
	return cmd, ok
}

// CanonicalName upper-cases an ASCII command name. Redis command names are
// case-insensitive and many clients send them in lower case. A name that is
// already upper case is returned as is, without allocating.
func CanonicalName(name string) string {
	for i := 0; i < len(name); i++ {
		if c := name[i]; c >= 'a' && c <= 'z' {
			return strings.ToUpper(name)
		}
	}
	return name
}

// Commands that are allowed before authentication: the ones Redis flags
// no_auth. PING and COMMAND used to be exempt as well, so a client with no
// password could probe a requirepass server.
var noAuthCommands = map[string]bool{
	"AUTH":  true,
	"HELLO": true,
	"QUIT":  true,
	"RESET": true,
}

func (r *Router) SetPostExecute(fn func(cmd string, args [][]byte)) {
	if fn == nil {
		r.SetPostExecuteDB(nil)
		return
	}
	r.SetPostExecuteDB(func(_ int, cmd string, args [][]byte) { fn(cmd, args) })
}

// SetPostExecuteDB installs the per-command hook with the index of the
// database the command ran in, which the AOF needs to record SELECTs.
func (r *Router) SetPostExecuteDB(fn func(db int, cmd string, args [][]byte)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hot.Store(nil)
	if fn == nil {
		r.postExecute = nil
		return
	}
	r.postExecute = func(ctx *Context, db int, cmd string, args [][]byte) error { fn(db, cmd, args); return nil }
}

// SetPostExec installs the hook that receives the commands a successful EXEC
// ran. The router's per-command hook never sees them, so without this hook a
// transaction's writes are not persisted.
func (r *Router) SetPostExec(fn func(cmds []ExecutedCommand)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hot.Store(nil)
	if fn == nil {
		r.postExec = nil
		return
	}
	r.postExec = func(ctx *Context, cmds []ExecutedCommand) error { fn(cmds); return nil }
}

// SetPersistFilter installs the predicate that decides which commands are
// recorded in the AOF and the replication stream.
func (r *Router) SetPersistFilter(fn func(cmd string, args [][]byte) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.persisted = fn
	r.hot.Store(nil)
}

// Persisted reports whether cmd is recorded in the AOF and the replication
// stream. Without a filter every command counts as recorded.
func (r *Router) Persisted(cmd string, args [][]byte) bool {
	fn := r.hotState().persisted
	if fn == nil {
		return true
	}
	return fn(cmd, args)
}

// SetPort records the TCP port the server listens on, reported by INFO.
func (r *Router) SetPort(port int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.port = port
}

// Port returns the port recorded by SetPort.
func (r *Router) Port() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.port
}

// SetReplicationInfo installs the renderer of the INFO replication section.
func (r *Router) SetReplicationInfo(fn func() string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replInfo = fn
}

func (r *Router) replicationInfo() func() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.replInfo
}

func (r *Router) postExecuteHook() func(ctx *Context, db int, cmd string, args [][]byte) error {
	return r.hotState().postExecute
}

// record hands what a command executed to the persistence hooks: its
// override when the handler set one, nothing when it answered with an error,
// itself otherwise.
func (r *Router) record(ctx *Context, db int, errsBefore int64) error {
	if cmds, ok := ctx.Propagation(); ok {
		switch len(cmds) {
		case 0:
		case 1:
			if hook := r.postExecuteHook(); hook != nil {
				return hook(ctx, cmds[0].DB, cmds[0].Name, cmds[0].Args)
			}
		default:
			if hook := r.postExecHook(); hook != nil {
				return hook(ctx, cmds)
			}
		}
		return nil
	}
	if ctx.Writer != nil && ctx.Writer.Errors() > errsBefore {
		return nil
	}
	if hook := r.postExecuteHook(); hook != nil {
		return hook(ctx, db, ctx.Command, ctx.Args)
	}
	return nil
}

// recordNow hands cmds to the persistence hooks at once instead of when the
// command ends. A blocking command records what it changed before it lets
// the write gate go to wait, so that writes other clients make meanwhile
// (a SWAPDB among them) follow it in the AOF and the replication stream as
// they followed it on the master.
func (ctx *Context) recordNow(cmds []ExecutedCommand) error {
	r := ctx.dispatcher()
	if r == nil || len(cmds) == 0 {
		return nil
	}
	saved, set := ctx.propagate, ctx.propagateSet
	ctx.propagate, ctx.propagateSet = cmds, true
	err := r.record(ctx, ctx.DB, 0)
	ctx.propagate, ctx.propagateSet = saved, set
	return err
}

func (r *Router) SetCommitHooks(check func(string, [][]byte) error, single func(*Context, int, string, [][]byte) error, batch func(*Context, []ExecutedCommand) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writeCheck, r.postExecute, r.postExec = check, single, batch
	r.hot.Store(nil)
}

func (r *Router) checkWrite(ctx *Context) (bool, error) {
	check := r.hotState().writeCheck
	if check == nil || (ctx.Command != "EXEC" && !r.Persisted(ctx.Command, ctx.Args)) {
		return false, nil
	}
	if ctx.Command == "PFCOUNT" {
		return true, nil
	}
	return true, check(ctx.Command, ctx.Args)
}

// captureBuffer holds a reply while the write that produced it is
// persisted, so a failed AOF append can answer with an error instead. Every
// write takes one when the AOF is on; allocating it per command (a 4 KiB
// bufio buffer each) left the collector most of the server's CPU.
type captureBuffer struct {
	out bytes.Buffer
	bw  *bufio.Writer
}

// maxPooledCapture is the largest reply buffer kept for reuse; one that held
// a bigger reply is left to the collector.
const maxPooledCapture = 64 << 10

var captureBuffers = sync.Pool{New: func() any {
	cb := &captureBuffer{}
	cb.bw = bufio.NewWriterSize(&cb.out, 512)
	return cb
}}

func (cb *captureBuffer) release() {
	if cb.out.Cap() > maxPooledCapture {
		return
	}
	cb.out.Reset()
	cb.bw.Reset(&cb.out)
	captureBuffers.Put(cb)
}

func (r *Router) executeHandler(ctx *Context, cmd *CommandDef, capture bool) (err error) {
	original := ctx.Writer
	if capture {
		cb := captureBuffers.Get().(*captureBuffer)
		ctx.Writer = resp.NewWriter(cb.bw)
		ctx.Writer.SetRESP3(original.IsRESP3())
		defer func() {
			captured := ctx.Writer
			ctx.Writer = original
			// Items a handler wrote without flushing count too, as they
			// would on the connection's own writer.
			if ferr := cb.bw.Flush(); err == nil {
				err = ferr
			}
			if err == nil {
				err = original.WriteCaptured(cb.out.Bytes(), captured.Errors())
			}
			cb.release()
		}()
	}
	db := ctx.DB
	errsBefore := ctx.Writer.Errors()
	ctx.writeEffectsHandled = false
	ctx.hashEvents = nil
	if ctx.Store != nil && ctx.Store.Notifying(store.NotifyKeyMiss) {
		notifyKeyMisses(ctx)
	}
	before := watchedKeysBefore(ctx)
	ctx.waited = 0
	err = cmd.Handler(ctx)
	ctx.EndTime = clockAfter(ctx.StartTime)
	t := cmd.traitsFor(ctx.Command)
	t.recordCall(ctx, ctx.EndTime.Sub(ctx.StartTime)-ctx.waited, err != nil || ctx.Writer.Errors() > errsBefore)
	if auditEnabled() {
		recordAudit(ctx, err == nil && ctx.Writer.Errors() == errsBefore)
	}
	ctx.passWakeup()
	t.reaccountWrittenKeys(ctx, err != nil || ctx.Writer.Errors() > errsBefore)
	touchWrittenKeys(ctx, before, err != nil || ctx.Writer.Errors() > errsBefore)
	signalWrittenKeys(ctx)
	if err == nil {
		err = r.record(ctx, db, errsBefore)
	}
	return err
}

func (r *Router) postExecHook() func(ctx *Context, cmds []ExecutedCommand) error {
	return r.hotState().postExec
}

// Admit makes the checks a command passes before it runs that do not need
// the write gate: that it exists, its arity, authentication and the ACL. A
// connection calls it before taking the gate, so the holder of a busy stripe
// does not spend its time on them, and Execute then skips them. It reports
// whether the command was refused; the reply is then written, or err is to
// be reported. In cluster mode it does nothing: Redis checks the slot
// before some of these, and the slot is only settled under the gate.
func (r *Router) Admit(ctx *Context) (refused bool, err error) {
	if r.cluster != nil {
		return false, nil
	}
	ctx.router = r
	ctx.Command = CanonicalName(ctx.Command)
	cmd, refused, err := r.admit(ctx)
	if !refused {
		ctx.admitted = cmd
	}
	return refused, err
}

func (r *Router) admit(ctx *Context) (*CommandDef, bool, error) {
	cmd, ok := r.lookup(ctx)
	if !ok {
		// Redis refuses to run a transaction once a command failed to queue.
		if ctx.Transaction != nil && ctx.Transaction.IsActive() {
			ctx.Transaction.Abort()
		}
		return nil, true, ErrUnknownCommand
	}

	// Redis rejects a call with the wrong number of arguments before running
	// or queueing it, and a transaction that queued one is discarded at EXEC.
	if err := cmd.traitsFor(ctx.Command).argumentError(ctx.Args); err != nil {
		recordRejected(ctx.Command, ctx.Args)
		return nil, true, reject(ctx, err.Error())
	}

	// Enforce authentication if requirepass is set
	upperCmd := CanonicalName(ctx.Command)
	if r.RequirePass() != "" && !ctx.IsAuthenticated() && !noAuthCommands[upperCmd] {
		recordRejected(ctx.Command, ctx.Args)
		return nil, true, reject(ctx, "NOAUTH Authentication required.")
	}

	// Enforce the per-connection ACL user's command and key permissions. A
	// connection that never ran ACL AUTH has no ACLUser and keeps the
	// permissive default-user behaviour. enforceACL writes its own NOPERM
	// reply, so the router must stop on the bool and return nil — returning
	// the error would make the caller write a second reply.
	if enforceACL(ctx, upperCmd) {
		recordRejected(ctx.Command, ctx.Args)
		return nil, true, nil
	}
	return cmd, false, nil
}

func (r *Router) Execute(ctx *Context) error {
	ctx.router = r
	ctx.followSwap()
	if ctx.admitted == nil {
		ctx.Command = CanonicalName(ctx.Command)
	}
	if r.cluster != nil {
		// A command refused before routing counts towards no slot.
		if ctx.ClusterConn != nil {
			inMulti := ctx.Transaction != nil && ctx.Transaction.IsActive()
			ctx.ClusterConn.beginRouting(ctx.Command, inMulti)
		}
	}
	cmd := ctx.admitted
	ctx.admitted = nil
	if cmd == nil {
		var refused bool
		var err error
		if cmd, refused, err = r.admit(ctx); refused {
			return err
		}
	}
	t := cmd.traitsFor(ctx.Command)

	// Cluster mode: a command whose keys this node does not serve is
	// answered with a redirection instead of running or being queued.
	if r.cluster != nil && r.refusedByRouting(ctx) {
		recordRejected(ctx.Command, ctx.Args)
		return nil
	}
	ctx.compatSlot = compatOff
	if r.cluster == nil && clusterCompatRatio.Load() != 0 {
		checkClusterCompat(ctx)
	}

	// maxmemory: Redis refuses a command that may grow memory while used
	// memory is over the limit, before running or queueing it; a refused
	// command discards the transaction it was sent in, and an EXEC whose
	// transaction queued one is refused as a whole.
	if t.overMemory(ctx) {
		recordRejected(ctx.Command, ctx.Args)
		if ctx.Transaction != nil && ctx.Transaction.IsActive() {
			ctx.Transaction.Abort()
		}
		return ctx.Writer.WriteError(errOOM.Error())
	}
	if ctx.Command == "EXEC" && ctx.Transaction != nil && ctx.Transaction.IsActive() && execDeniedForMemory(ctx) {
		recordRejected(ctx.Command, ctx.Args)
		ctx.Transaction.Clear()
		ctx.Transaction.ClearWatch()
		return ctx.Writer.WriteError(errExecAbortOOM.Error())
	}

	capture, checkErr := r.checkWrite(ctx)
	if checkErr != nil {
		recordRejected(ctx.Command, ctx.Args)
		if ctx.Transaction != nil && ctx.Transaction.IsActive() {
			ctx.Transaction.Abort()
		}
		return checkErr
	}

	// MULTI queues commands for atomic execution at EXEC.
	if ctx.Transaction != nil && ctx.Transaction.IsActive() && !isTransactionControl(ctx.Command) {
		ctx.Transaction.Queue(ctx.Command, ctx.Args)
		return ctx.Writer.WriteSimpleString("QUEUED")
	}

	if !ctx.AtOnce {
		ctx.StartTime = clockAfter(ctx.StartTime)
	}
	return r.executeHandler(ctx, cmd, capture)
}

// clockAfter reads the clock as t plus the monotonic time since t. That is
// one read of the monotonic clock where time.Now reads the wall clock too,
// and it runs twice per command on the holder of a busy key's stripe.
func clockAfter(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now()
	}
	return t.Add(time.Since(t))
}

// RejectedReply is the error a command refused before it runs gets: EXEC
// reports it as the reason its transaction was discarded, as Redis'
// rejectCommand does.
func RejectedReply(cmd, msg string) string {
	if cmd == "EXEC" {
		return "EXECABORT Transaction discarded because of: " + strings.TrimPrefix(msg, "ERR ")
	}
	return msg
}

// reject answers a command refused before it runs.
func reject(ctx *Context, msg string) error {
	failTransaction(ctx)
	return ctx.Writer.WriteError(RejectedReply(ctx.Command, msg))
}

// failTransaction makes the transaction a refused command was sent in fail
// at EXEC, or discards it when the refused command is EXEC.
func failTransaction(ctx *Context) {
	if ctx.Transaction == nil || !ctx.Transaction.IsActive() {
		return
	}
	if ctx.Command == "EXEC" {
		ctx.Transaction.Clear()
		ctx.Transaction.ClearWatch()
	} else {
		ctx.Transaction.Abort()
	}
}

// isTransactionControl reports whether cmd runs immediately even inside
// MULTI. UNWATCH is queued, as in Redis.
func isTransactionControl(cmd string) bool {
	switch strings.ToUpper(cmd) {
	case "MULTI", "EXEC", "DISCARD", "WATCH", "RESET":
		return true
	}
	return false
}

// ExecuteSilent runs a command without auth checks or post-execute hooks.
// Used for AOF replay where Writer may be nil — creates a discard writer.
func (r *Router) ExecuteSilent(ctx *Context) error {
	ctx.router = r
	ctx.Command = CanonicalName(ctx.Command)
	cmd, ok := r.Get(ctx.Command)
	if !ok {
		r.mu.RLock()
		cmd, ok = r.disabled[ctx.Command]
		r.mu.RUnlock()
	}
	if !ok {
		return ErrUnknownCommand
	}

	if ctx.Writer == nil {
		ctx.Writer = resp.NewWriter(io.Discard)
	}
	if !checkArity(ctx.Command, len(ctx.Args)) {
		return ctx.Writer.WriteError(arityError(ctx.Command).Error())
	}
	ctx.Authenticated = true
	ctx.StartTime = time.Now()
	err := cmd.Handler(ctx)
	reaccountWrittenKeys(ctx)
	return err
}

// ExecuteHTTP runs a command from the HTTP API with auth enforcement and post-execute hooks.
// Returns the result as an interface{} suitable for JSON serialization.
func (r *Router) ExecuteHTTP(ctx *Context) (interface{}, error) {
	ctx.router = r
	ctx.Command = CanonicalName(ctx.Command)
	cmd, ok := r.Get(ctx.Command)
	if !ok {
		return nil, ErrUnknownCommand
	}

	// Create a capture writer to collect the response
	if ctx.Writer == nil {
		ctx.Writer = resp.NewWriter(io.Discard)
	}
	ctx.StartTime = time.Now()

	// requirepass: the HTTP path enforces the same authentication gate as
	// the TCP path. The HTTP middleware records whether a request actually
	// authenticated (shared password, ACL identity, or session); when HTTP
	// auth is disabled the request is anonymous, so with requirepass set
	// only auth-exempt commands may run — the API can no longer sit wide
	// open behind a requirepass deployment. requirepass unset: gate off.
	upperCmd := strings.ToUpper(ctx.Command)
	if r.RequirePass() != "" && !ctx.IsAuthenticated() && !noAuthCommands[upperCmd] {
		ctx.Writer.WriteError("NOAUTH Authentication required")
		return nil, errors.New("NOAUTH Authentication required")
	}

	// ACL: the HTTP path runs with the same per-user command and key rules
	// as the TCP path. A caller that authenticates via ACL and sets
	// ctx.ACLUser must not lose those restrictions here; requests without an
	// ACL user keep the permissive default behaviour. The refusal reply is
	// written to ctx.Writer and the error is returned so HTTP callers can
	// surface it.
	if enforceACL(ctx, upperCmd) {
		return nil, acl.ErrPermissionDenied
	}
	if r.cluster != nil && r.refusedByRouting(ctx) {
		return nil, errors.New("cluster redirection")
	}

	if overMemoryFor(ctx, ctx.Command) {
		ctx.Writer.WriteError(errOOM.Error())
		return nil, errOOM
	}

	capture, err := r.checkWrite(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.executeHandler(ctx, cmd, capture); err != nil {
		return nil, err
	}

	// Return a simple acknowledgement - the actual response was written to the RESP writer
	return "OK", nil
}

func (r *Router) Commands() map[string]*CommandDef {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make(map[string]*CommandDef, len(r.commands))
	for k, v := range r.commands {
		result[k] = v
	}
	return result
}
