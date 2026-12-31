package command

import (
	"errors"
	"net"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/cachestorm/cachestorm/internal/acl"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

var (
	ErrUnknownCommand  = errors.New("ERR unknown command")
	ErrWrongArgCount   = errors.New("ERR wrong number of arguments")
	ErrInvalidArg      = errors.New("ERR invalid argument")
	ErrSyntaxError     = errors.New("ERR syntax error")
	ErrNotInteger      = errors.New("ERR value is not an integer or out of range")
	ErrNotFloat        = errors.New("ERR value is not a valid float")
	ErrOverflow        = errors.New("ERR increment or decrement would overflow")
	ErrFloatOverflow   = errors.New("ERR increment would produce NaN or Infinity")
	ErrIndexOutOfRange = errors.New("ERR index out of range")
)

var subscriberID atomic.Int64

type Context struct {
	perCall

	Command       string
	Args          [][]byte
	Store         *store.Store
	Writer        *resp.Writer
	StartTime     time.Time
	Authenticated bool
	ClientID      int64
	Namespace     string
	Transaction   *Transaction
	Subscriber    *store.Subscriber
	Username      string
	RemoteAddr    string
	// ACLUser is the ACL user this command runs as, resolved from AUTH by the
	// connection. nil means the connection is running as the permissive default
	// user, which is how Redis treats unauthenticated clients.
	ACLUser *acl.User

	// ClientName is set by CLIENT SETNAME. A fresh Context is built per command,
	// so the connection carries it back (see internal/server/connection.go).
	ClientName string
	// ClientLibName and ClientLibVer are set by CLIENT SETINFO and, like
	// ClientName, carried back to the connection after the command.
	ClientLibName string
	ClientLibVer  string
	// ClientNoEvict and ClientNoTouch are set by CLIENT NO-EVICT and CLIENT
	// NO-TOUCH: 1 turns the flag on, -1 off, 0 leaves it as it was.
	ClientNoEvict int8
	ClientNoTouch int8
	// ReplyMode is set by CLIENT REPLY: "on", "off" or "skip"; empty when
	// the command did not change it.
	ReplyMode string
	// Monitor is set by MONITOR: the connection then receives every command.
	Monitor bool
	// CloseConnection asks the connection to close once the command ran,
	// without a reply of its own (SHUTDOWN).
	CloseConnection bool
	// ResetConnection is set by RESET: the connection drops its tracking,
	// MONITOR, cluster flags and CLIENT REPLY mode.
	ResetConnection bool
	// InScript is set for the commands a script runs (InExec is also set).
	InScript bool
	// scriptRESP3 is set on a script's context by redis.setresp(3): the
	// commands it runs reply in RESP3.
	scriptRESP3 bool

	FromMaster   bool
	Replaying    bool
	LegacyReplay bool
	// InExec is set while EXEC runs a queued command. A blocking command
	// must not wait inside a transaction: Redis answers it as if the timeout
	// had already expired.
	InExec bool

	// Done, when non-nil, is closed once the client is known to have gone
	// away, so a blocking command can stop waiting for it.
	Done <-chan struct{}

	// router is the router dispatching this command, recorded by
	// Router.Execute so EXEC runs its queue through the same handlers.
	router *Router

	// Dispatch, when set, is the connection's memory of its last command.
	Dispatch *Dispatch

	// CanDefer is set by a connection that runs AfterGate: once the
	// command's effects are recorded and its write ordering locks released,
	// it calls AfterGate, which writes the reply. A cluster-wide tag
	// command does its local part under the locks and asks the other
	// masters in AfterGate, as waiting on the network while holding them
	// would stall every writer (and two nodes asking each other at once
	// would wait on each other).
	CanDefer bool
	// Refuses tells which commands this caller may not run, not from a
	// script either. nil refuses none.
	Refuses func(cmd string) bool

	// ReplConf holds what REPLCONF told this connection; it belongs to the
	// connection and outlives the per-command Context.
	ReplConf *ReplicaConf

	// Handoff is set by PSYNC/SYNC: once the command returns, the connection
	// hands its socket to it and passes every later command to the handler it
	// returns instead of the router.
	Handoff func(conn net.Conn) ConnHandler

	// DB is the index of the selected database, the one Store is.
	DB int
	// DBs holds every database, so SELECT, MOVE, COPY ... DB, SWAPDB and
	// FLUSHALL can reach the others. nil means Store is the only database.
	DBs *store.Databases

	// ClusterConn is the connection's cluster state (READONLY, ASKING and
	// the routing of the running command); nil without a connection.
	ClusterConn *ClusterConn
}

// perCall is the part of a Context that belongs to one call of a command;
// the rest a connection may keep for its next one, see Follow.
type perCall struct {
	// AtOnce is set when the command runs without having waited for others
	// since StartTime was read.
	AtOnce bool
	// timeSnapshot is the unix millisecond the commands of a transaction or
	// script all see, set when the first of
	// them runs.
	timeSnapshot int64
	// profiled, when FT.PROFILE sets it, is given FT.AGGREGATE's flow.
	profiled *profiledFlow

	// jsonEvents are the keys a JSON command announces when it ends
	// without an error, and jsonMatched marks a write RedisJSON announces
	// although it changed nothing (see jsonWrite).
	jsonEvents  []string
	jsonMatched bool
	// DeferSync is set when more pipelined commands of the connection
	// follow: under appendfsync always the fsync before their replies go
	// out covers this command's writes too, instead of one of its own.
	DeferSync bool

	// passKey and passReady record the key a blocking pop was woken for,
	// so the wakeup can be passed to the next waiter (see passWakeup).
	passKey   string
	passReady func(string) bool
	passToken store.WakeToken
	// passing is set while passKey holds a key; the empty key is a key.
	passing bool

	// BeforeWait and AfterWait, when set, bracket the time a blocking
	// command waits for data, so the connection can release the write
	// ordering locks it holds while nothing is being written.
	BeforeWait func()
	AfterWait  func()

	// KeyHeld, when set, reports whether the write ordering locks the
	// command holds cover key, and Escalate trades them for the whole gate.
	// INVALIDATE locks the keys its tag had when the hold was planned and
	// escalates when the tag has gained a key since.
	KeyHeld  func(key string) bool
	Escalate func()

	// admitted is the command Router.Admit found and let through; Execute
	// then skips the checks Admit made.
	admitted  *CommandDef
	AfterGate func() error

	// setTags are the tags SET's TAGS option gives the key.
	setTags []string

	// waited is how long the running command blocked waiting for data,
	// which its command statistics leave out as Redis does.
	waited time.Duration
	// compatSlot is the slot the command's keys are in for the cluster
	// compatibility statistic (see checkClusterCompat).
	compatSlot int
	// lastError is the last error reply written through WriteError.
	lastError error
	// EndTime is when the handler returned, read once for the command's
	// stats and the connection's bookkeeping; zero when it never ran.
	EndTime time.Time

	// ReplicaReadOnly is set when the command runs on a read-only replica:
	// a script may run, but every write it attempts is refused.
	ReplicaReadOnly bool

	// propagate replaces what the command records in the AOF and the
	// replication stream when propagateSet is true; an empty list records
	// nothing.
	propagate           []ExecutedCommand
	propagateSet        bool
	writeEffectsHandled bool
	// Tally counts the command's call for the pipeline it is part of; nil
	// when it is counted directly.
	Tally *CallTally
	// hashEvents are the hash events the command published, kept for the
	// search indexes when there are any: RediSearch 8.12 reindexes a key
	// by the fields its events named.
	hashEvents []searchHashEvent

	// wakeAfter, while EXEC runs its queue, collects the wakeups of blocked
	// clients its commands trigger, delivered once the queue has run.
	wakeAfter *[]func()

	// keys caches CommandKeys for keysCmd and keysArgs, which the gate, the
	// memory accounting and client tracking each need once per command.
	keys     []string
	keysCmd  string
	keysArgs [][]byte
	keysSet  bool
}

// CommandKeys returns the keys the command names, computed once per command
// and arguments.
func (ctx *Context) CommandKeys() []string {
	if ctx.keysSet && ctx.keysCmd == ctx.Command && sameArgs(ctx.keysArgs, ctx.Args) {
		return ctx.keys
	}
	ctx.keys = CommandKeys(ctx.Command, ctx.Args)
	ctx.keysCmd, ctx.keysArgs, ctx.keysSet = ctx.Command, ctx.Args, true
	return ctx.keys
}

// sameArgs reports whether a and b are the same argument slice.
func sameArgs(a, b [][]byte) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// ReplicaConf is the replica information a connection announced with
// REPLCONF before PSYNC.
type ReplicaConf struct {
	ListeningPort int
	IP            string
	Capa          []string
}

// ConnHandler serves a connection that was handed off by a command.
type ConnHandler interface {
	// Command handles one command read from the connection; it writes any
	// reply itself.
	Command(cmd string, args [][]byte)
	// Closed is called once the connection is closed.
	Closed()
}

// PropagateAs makes the command record cmds, instead of itself, in the AOF
// and the replication stream. With no cmds nothing is recorded.
func (ctx *Context) PropagateAs(cmds ...ExecutedCommand) {
	ctx.propagate = append(ctx.propagate[:0:0], cmds...)
	ctx.propagateSet = true
}

// Propagation returns what the command records, and whether it overrode its
// own name and arguments.
func (ctx *Context) Propagation() ([]ExecutedCommand, bool) {
	return ctx.propagate, ctx.propagateSet
}

func NewContext(cmd string, args [][]byte, s *store.Store, w *resp.Writer) *Context {
	return &Context{
		Command:     cmd,
		Args:        args,
		Store:       s,
		Writer:      w,
		StartTime:   time.Now(),
		Transaction: NewTransaction(),
	}
}

func NewContextWithClient(cmd string, args [][]byte, s *store.Store, w *resp.Writer, clientID int64, remoteAddr string) *Context {
	return &Context{
		Command:     cmd,
		Args:        args,
		Store:       s,
		Writer:      w,
		StartTime:   time.Now(),
		Transaction: NewTransaction(),
		ClientID:    clientID,
		RemoteAddr:  remoteAddr,
	}
}

// NewConnectionContext builds the context of one command on a connection
// that keeps its own transaction state, so none is allocated per command.
func NewConnectionContext(cmd string, args [][]byte, s *store.Store, w *resp.Writer, clientID int64, remoteAddr string, tx *Transaction) *Context {
	return &Context{
		Command:     cmd,
		Args:        args,
		Store:       s,
		Writer:      w,
		StartTime:   time.Now(),
		Transaction: tx,
		ClientID:    clientID,
		RemoteAddr:  remoteAddr,
	}
}

// ResetConnectionContext makes ctx the context of a new command on a
// connection, as NewConnectionContext does, so a connection can reuse one
// Context for all its commands. Nothing may keep ctx once its command ran.
// Dispatch remembers what the last command of a connection looked up by
// its name, as a pipeline mostly repeats one command.
type Dispatch struct {
	hot  *routerHot
	name string
	def  *CommandDef
	// TraitName and Traits are the server's traits of the last name it
	// asked about.
	TraitName string
	Traits    uint8
}

// SoleFirstKey is the function SoleFirstKey for the command of ctx.
func (ctx *Context) SoleFirstKey() (key []byte, ok bool) {
	return ctx.SoleFirstKeyOf(ctx.Command, ctx.Args)
}

// SoleFirstKeyOf is the function SoleFirstKey, quicker when cmd is the
// command of ctx.
func (ctx *Context) SoleFirstKeyOf(cmd string, args [][]byte) (key []byte, ok bool) {
	if d := ctx.admitted; d != nil && d.traits != nil && d.traits.name == cmd {
		return d.traits.soleFirstKey(args)
	}
	return SoleFirstKey(cmd, args)
}

func ResetConnectionContext(ctx *Context, cmd string, args [][]byte, s *store.Store, w *resp.Writer, clientID int64, remoteAddr string, tx *Transaction, now time.Time) {
	*ctx = Context{
		Command:     cmd,
		Args:        args,
		Store:       s,
		Writer:      w,
		StartTime:   now,
		Transaction: tx,
		ClientID:    clientID,
		RemoteAddr:  remoteAddr,
	}
}

// Follow makes ctx, the context a connection ran a command with that changed
// nothing about the connection, the context of its next command.
func (ctx *Context) Follow(cmd string, args [][]byte, s *store.Store, now time.Time) {
	ctx.perCall = perCall{}
	ctx.Command, ctx.Args, ctx.StartTime = cmd, args, now
	if ctx.Store != s {
		ctx.Store = s
	}
}

// SetCommandTime fixes the command's time at ms (unix milliseconds), as
// for the commands of a transaction: the server does it for a command that
// holds the whole write gate, while it stands every key's expiry still.
func (ctx *Context) SetCommandTime(ms int64) { ctx.timeSnapshot = ms }

// commandNow fixes the command's time at the clock's, unless a transaction
// or script fixed it, and returns it, for a
// command that computes an expiry from the time and then checks whether it
// has passed. Read twice, the clock could tick between, and a PX 1 would
// count as already expired. The Context is the command's own, so the time
// is fixed for this command only.
func (ctx *Context) commandNow() int64 {
	if ctx.timeSnapshot == 0 {
		ctx.timeSnapshot = clockMS()
	}
	return ctx.timeSnapshot
}

// clockMS reads the clock in unix milliseconds; tests stand a clock in
// that ticks on every read.
var clockMS = func() int64 { return time.Now().UnixMilli() }

// nowMS is the command's time in unix milliseconds: the snapshot of the
// transaction or script it runs in, or the clock.
func (ctx *Context) nowMS() int64 {
	if ctx.timeSnapshot != 0 {
		return ctx.timeSnapshot
	}
	return clockMS()
}

// userName is the ACL user the connection runs as.
func (ctx *Context) userName() string {
	if ctx.ACLUser != nil {
		return ctx.ACLUser.Name
	}
	if ctx.Username != "" {
		return ctx.Username
	}
	return "default"
}

// dispatcher returns the router running this command, falling back to the
// process router for contexts built outside Router.Execute.
func (ctx *Context) dispatcher() *Router {
	if ctx.router != nil {
		return ctx.router
	}
	return globalRouter
}

// waitForKeys blocks until one of the list keys is written to, the timeout
// expires or the client disconnects. Inside EXEC it reports an immediate
// timeout. A key that already holds a list counts as notified, which closes
// the window between the caller's failed pop and its registration as a waiter.
func (ctx *Context) waitForKeys(keys []string, timeout time.Duration) (string, bool) {
	return ctx.waitForKeysReady(keys, timeout, ctx.holdsType(func(v store.Value) bool {
		l, ok := v.(*store.ListValue)
		if !ok {
			return false
		}
		l.RLock()
		defer l.RUnlock()
		return l.Len() > 0
	}))
}

// waitForKey is the single-key form of waitForKeys.
func (ctx *Context) waitForKey(key string, timeout time.Duration) bool {
	_, ok := ctx.waitForKeys([]string{key}, timeout)
	return ok
}

// waitForZSetKeys is waitForKeys for sorted-set keys.
func (ctx *Context) waitForZSetKeys(keys []string, timeout time.Duration) (string, bool) {
	return ctx.waitForKeysReady(keys, timeout, ctx.holdsType(func(v store.Value) bool {
		z, ok := v.(*store.SortedSetValue)
		if !ok {
			return false
		}
		z.RLock()
		defer z.RUnlock()
		return z.Card() > 0
	}))
}

// holdsType builds a readiness check that a key holds data the caller can
// pop: a value of the right type that is not empty. A key of another type, or
// a collection created empty a moment before its first element is added, is
// never ready, so neither can turn the caller's retry loop into a busy spin.
func (ctx *Context) holdsType(match func(store.Value) bool) func(string) bool {
	return func(key string) bool {
		entry, ok := ctx.Store.Get(key)
		return ok && match(entry.Value())
	}
}

// Waited is how long the command has waited for data, blocked.
func (ctx *Context) Waited() time.Duration { return ctx.waited }

func (ctx *Context) waitForKeysReady(keys []string, timeout time.Duration, ready func(string) bool) (string, bool) {
	if ctx.InExec {
		return "", false
	}
	defer func(start time.Time) { ctx.waited += time.Since(start) }(time.Now())
	if ctx.BeforeWait != nil {
		ctx.BeforeWait()
		defer func() {
			ctx.AfterWait()
			ctx.followSwap()
		}()
	}
	key, ok := ctx.Store.KeyNotifier().WaitForKeysOpts(keys, timeout, store.WaitOptions{
		Token:   &ctx.passToken,
		Cancel:  ctx.Done,
		Ready:   ready,
		Consume: true,
		// A command that waits again after a wakeup found nothing to take
		// keeps its place at the head of the queue.
		Front: ctx.passing,
	})
	if ok {
		// Only the oldest blocked consumer is woken by a write; once this
		// command has taken its share, Router.Execute hands the key on to
		// the next one if data is left.
		ctx.passKey, ctx.passReady, ctx.passing = key, ready, true
	}
	return key, ok
}

// waitForStreamKeys blocks like waitForKeysReady but as an observer: a stream
// entry is not consumed by reading it, so every blocked reader is woken by
// a write instead of only the oldest one.
func (ctx *Context) waitForStreamKeys(keys []string, timeout time.Duration, ready func(string) bool) (string, bool) {
	if ctx.InExec {
		return "", false
	}
	defer func(start time.Time) { ctx.waited += time.Since(start) }(time.Now())
	if ctx.BeforeWait != nil {
		ctx.BeforeWait()
		defer func() {
			ctx.AfterWait()
			ctx.followSwap()
		}()
	}
	return ctx.Store.KeyNotifier().WaitForKeysOpts(keys, timeout, store.WaitOptions{
		Cancel: ctx.Done,
		Ready:  ready,
	})
}

// passWakeup hands a consumed key's wakeup to the next blocked client.
func (ctx *Context) passWakeup() {
	if !ctx.passing {
		return
	}
	ctx.Store.KeyNotifier().PassToken(ctx.passKey, ctx.passReady, ctx.passToken)
	ctx.passToken = store.WakeToken{}
	ctx.passKey, ctx.passReady, ctx.passing = "", nil, false
}

func (ctx *Context) IsAuthenticated() bool {
	return ctx.Authenticated
}

func (ctx *Context) SetAuthenticated(auth bool) {
	ctx.Authenticated = auth
}

func (ctx *Context) GetTransaction() *Transaction {
	if ctx.Transaction == nil {
		ctx.Transaction = NewTransaction()
	}
	return ctx.Transaction
}

func (ctx *Context) GetSubscriber() *store.Subscriber {
	if ctx.Subscriber == nil {
		ctx.Subscriber = store.NewSubscriber(subscriberID.Add(1))
		ctx.Subscriber.ClientID = ctx.ClientID
	}
	return ctx.Subscriber
}

func (ctx *Context) Arg(n int) []byte {
	if n < 0 || n >= len(ctx.Args) {
		return nil
	}
	return ctx.Args[n]
}

func (ctx *Context) ArgString(n int) string {
	return string(ctx.Arg(n))
}

// keyView is the command's key, its first argument, without a copy: a view
// of the argument, good while the command runs (see LendsArgs). It is for
// commands that only look the key up and store under it: an entry holds a
// copy of its key.
func (ctx *Context) keyView() string { return viewString(ctx.Arg(0)) }

// viewString is b as a string without a copy, good while b does not change.
func viewString(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }

func (ctx *Context) ArgCount() int {
	return len(ctx.Args)
}

func (ctx *Context) WriteOK() error {
	return ctx.Writer.WriteOK()
}

func (ctx *Context) WriteError(err error) error {
	ctx.lastError = err
	return ctx.Writer.WriteError(ctx.errorReply(err))
}

// errorReply is the text an error is replied with: a search command's
// carries its code.
func (ctx *Context) errorReply(err error) string {
	if isSearchCommandName(ctx.Command) {
		return search.ReplyText(err)
	}
	return err.Error()
}

func isSearchCommandName(name string) bool {
	return len(name) > 3 && (name[:3] == "FT." || name[:3] == "ft." || len(name) > 4 && (name[:4] == "_FT." || name[:4] == "_ft."))
}

func (ctx *Context) WriteValue(v *resp.Value) error {
	return ctx.Writer.WriteValue(v)
}

func (ctx *Context) WriteSimpleString(s string) error {
	return ctx.Writer.WriteSimpleString(s)
}

func (ctx *Context) WriteBulkString(s string) error {
	return ctx.Writer.WriteBulkString(s)
}

func (ctx *Context) WriteBulkBytes(b []byte) error {
	return ctx.Writer.WriteBulkBytes(b)
}

func (ctx *Context) WriteInteger(n int64) error {
	return ctx.Writer.WriteInteger(n)
}

func (ctx *Context) WriteNull() error {
	return ctx.Writer.WriteNull()
}

func (ctx *Context) WriteNullArray() error {
	return ctx.Writer.WriteNullArray()
}

func (ctx *Context) WriteNullBulkString() error {
	return ctx.Writer.WriteNullBulkString()
}

func (ctx *Context) WriteArray(items []*resp.Value) error {
	return ctx.Writer.WriteArray(items)
}

// WriteVerbatim writes text as a RESP3 verbatim "txt" string, a bulk string
// for a RESP2 client.
func (ctx *Context) WriteVerbatim(text string) error {
	return ctx.Writer.WriteVerbatim("txt", text)
}

// WriteSet writes items as a RESP3 set, an array for a RESP2 client.
func (ctx *Context) WriteSet(items []*resp.Value) error {
	return ctx.Writer.WriteValue(resp.SetValue(items))
}

// Safe map accessors to prevent panics from type assertions
func mapInt64(m map[string]interface{}, key string) int64 {
	v, _ := m[key].(int64)
	return v
}

func mapInt(m map[string]interface{}, key string) int {
	v, _ := m[key].(int)
	return v
}

func mapString(m map[string]interface{}, key string) string {
	v, _ := m[key].(string)
	return v
}

func mapUint(m map[string]interface{}, key string) uint {
	v, _ := m[key].(uint)
	return v
}

// notify publishes a keyspace notification for key in the command's
// database (see store.Store.Notify).
func (ctx *Context) notify(class int, event, key string) {
	if ctx.Store != nil {
		ctx.Store.Notify(class, event, key)
		if class == store.NotifyHash && searchIndexesFor(ctx).Any() {
			ctx.hashEvents = append(ctx.hashEvents, searchHashEvent{key, search.HashEvent{Event: event}})
		}
	}
}

// searchHashEvent is a hash event a command published on key.
type searchHashEvent struct {
	key string
	ev  search.HashEvent
}

// notifyFields publishes a hash event naming the fields it touched, which
// Redis 8.10's subkey channels carry.
func (ctx *Context) notifyFields(event, key string, fields []string) {
	if ctx.Store != nil {
		ctx.Store.NotifySubkeys(store.NotifyHash, event, key, fields)
		if searchIndexesFor(ctx).Any() {
			ctx.hashEvents = append(ctx.hashEvents, searchHashEvent{key, search.HashEvent{Event: event, Fields: fields, Known: true}})
		}
	}
}

// notifyArgField is notifyFields for a command whose first two arguments are
// the key and its field.
func (ctx *Context) notifyArgField(event string) {
	if ctx.Store.Notifying(store.NotifyHash) || ctx.wantsSubkeys() {
		ctx.notifyFields(event, ctx.ArgString(0), []string{ctx.ArgString(1)})
	}
}

// notifyExpire publishes hexpire for the fields given an expiry; gained
// are those that had none, which RediSearch 8.12 reindexes a document for.
func (ctx *Context) notifyExpire(key string, updated, gained []string) {
	if ctx.Store != nil {
		ctx.Store.NotifySubkeys(store.NotifyHash, "hexpire", key, updated)
		if searchIndexesFor(ctx).Any() {
			ctx.hashEvents = append(ctx.hashEvents, searchHashEvent{key, search.HashEvent{Event: "hexpire", Fields: updated, Gained: gained, Known: true}})
		}
	}
}

// wantsSubkeys reports whether the fields of a hash event are wanted: by a
// subkey channel or by the search indexes.
func (ctx *Context) wantsSubkeys() bool {
	return ctx.Store != nil && (ctx.Store.NotifyingSubkeys(store.NotifyHash) || searchIndexesFor(ctx).Any())
}

// pairFields returns the fields of field/value pairs when a subkey channel
// would receive them, and nil otherwise.
func (ctx *Context) pairFields(pairs [][]byte) []string {
	if !ctx.wantsSubkeys() {
		return nil
	}
	fields := make([]string, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		fields = append(fields, string(pairs[i]))
	}
	return fields
}

// replaceKey stores value at key: replacing a live key
// announces "overwritten", and "type_changed" when the type differs.
func (ctx *Context) replaceKey(key string, value store.Value, opts store.SetOptions) error {
	return ctx.replaceWith(key, value.Type(), opts, func(opts store.SetOptions) error { return ctx.Store.Set(key, value, opts) })
}

func (ctx *Context) replaceWith(key string, kind store.DataType, opts store.SetOptions, set func(store.SetOptions) error) error {
	if !ctx.Store.Notifying(store.NotifyOverwritten | store.NotifyTypeChanged) {
		return set(opts)
	}
	var old store.DataType
	opts.Replaced = &old
	if err := set(opts); err != nil {
		return err
	}
	ctx.Store.NotifyOverwrite(key, old, kind)
	return nil
}
