package server

import (
	"crypto/tls"
	"errors"
	"fmt"
	"math/bits"
	"net"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/config"
	"github.com/cachestorm/cachestorm/internal/logger"
	"github.com/cachestorm/cachestorm/internal/persistence"
	"github.com/cachestorm/cachestorm/internal/replication"
	"github.com/cachestorm/cachestorm/internal/store"
)

// readOnlyReplicaError is the reply of a read-only replica to a write.
const readOnlyReplicaError = "READONLY You can't write against a read only replica."

// replicationStateFile holds a replica's stream position next to its AOF, so
// a restarted replica can continue from its master's backlog.
const replicationStateFile = "replication.state"

// gateStripes is the number of key stripes of the write gate.
const gateStripes = 256

// writeGate orders writes with their propagation. A write holds the stripes
// of the keys it names (shared with every other write) from before it runs
// until it has been handed to the AOF and the replication stream, so two
// writes to the same key reach the stream in the order they were applied.
// Writes whose keys are unknown, and the full-resync snapshot, take the gate
// exclusively.
type writeGate struct {
	global  sync.RWMutex
	stripes [gateStripes]sync.RWMutex
	// queues hold the writes waiting on each stripe (see combine).
	queues [gateStripes]combineQueue
	// whole is set while a command holds the whole gate: nothing else runs
	// then, so a write that sees it is that command's (see evictGuard).
	whole atomic.Bool
}

// gateHold is one acquisition of the gate.
type gateHold struct {
	g         *writeGate
	exclusive bool
	read      bool
	stripes   []int
	// inline backs stripes for the common case of a command with few keys,
	// so acquiring the gate does not allocate; spill backs them for more
	// keys and is kept from one command to the next. There are at most
	// gateStripes stripes, so it stays small.
	inline [4]int
	spill  []int
}

// reset starts planning a new hold in h, keeping its spill buffer.
func (h *gateHold) reset(g *writeGate, read, exclusive bool) {
	*h = gateHold{g: g, read: read, exclusive: exclusive, spill: h.spill}
}

// keyStripes sets the hold's stripes to those of keys, read through key.
func keyStripes[T any](h *gateHold, keys []T, key func(T) int) {
	h.stripes = h.inline[:0]
	if len(keys) > len(h.inline) {
		h.stripes = h.spill[:0]
	}
	for _, k := range keys {
		h.stripes = appendStripe(h.stripes, key(k))
	}
	if cap(h.stripes) > len(h.inline) {
		h.spill = h.stripes[:0]
	}
}

func argStripe(a []byte) int { return stripeOf(a) }
func keyStripe(k string) int { return stripeOf(k) }

// exclusiveWrites are writes that reach keys they do not name, or several
// databases, so they take the whole gate.
var exclusiveWrites = map[string]bool{
	"SAVE": true, "BGSAVE": true, "SHUTDOWN": true,
	"EXEC": true, "EVAL": true, "EVALSHA": true, "FCALL": true,
	"FLUSHALL": true, "FLUSHDB": true, "SWAPDB": true, "MOVE": true,
	"RENAME": true, "RENAMENX": true, "COPY": true, "SMOVE": true,
	"KEY.RENAME": true, "KEY.RENAMENX": true, "KEY.MOVE": true,
	"SCRIPT": true, "FUNCTION": true, "MIGRATE": true, "TRIMSLOTS": true,
	// Read-only scripts take the gate exclusively too: a script is atomic in
	// Redis, so it must not see a write land between two of its reads.
	"EVAL_RO": true, "EVALSHA_RO": true, "FCALL_RO": true,
	// INVALIDATE deletes the keys of a tag, and the hierarchy TAGLINK and
	// TAGUNLINK change decides which tags INVALIDATE ... CASCADE reaches.
	// A small INVALIDATE takes its keys' stripes (see planInvalidate); TAGLINK
	// and TAGUNLINK holding the whole gate keeps the hierarchy still for it.
	// SETTAG, ADDTAG and REMTAG change one key's tags; the tag index has
	// locks of its own, so the key's stripe orders them.
	"INVALIDATE": true, "TAGLINK": true, "TAGUNLINK": true,
	// They delete the keys matching a pattern.
	"CACHE.BULKDEL": true, "CACHE.CLEAR": true, "COUNTER.RESETALL": true,
	// The search indexes are shared by every database and an index is
	// reachable through its aliases, so the index name does not order writes.
	"FT.CREATE": true, "FT.DROPINDEX": true, "FT.ADD": true, "FT.SAFEADD": true, "FT.DEL": true, "FT.ALTER": true, "FT.SUGADD": true, "FT.SUGDEL": true, "FT.SYNUPDATE": true, "FT.DICTADD": true, "FT.DICTDEL": true, "FT.DROP": true, "FT._CREATEIFNX": true, "FT._ALTERIFNX": true, "FT._DROPIFX": true,
	"FT._DROPINDEXIFX": true, "FT._ALIASADDIFNX": true, "FT._ALIASDELIFX": true,
	"FT.ALIASADD": true, "FT.ALIASDEL": true, "FT.ALIASUPDATE": true,
}

// stripeOf hashes key with FNV-1a without allocating a hasher.
// ungatedCommands run without the gate. They do not read the keyspace, and
// they either wait (WAIT for replica acks) or take the gate themselves
// (PSYNC/SYNC snapshot the data with it held exclusively; REPLICAOF loads a
// snapshot the same way), so holding it shared around them would deadlock or
// stall every transaction behind them.
var ungatedCommands = map[string]bool{
	"PSYNC": true, "SYNC": true, "REPLCONF": true, "REPLICAOF": true,
	"SLAVEOF": true, "WAIT": true, "WAITAOF": true, "ROLE": true,
	"QUIT": true, "RESET": true, "AUTH": true, "HELLO": true,
	// MULTI, DISCARD and UNWATCH change only the connection's transaction
	// (the watch lists have their own locks); like Redis, they run while a
	// busy script holds the gate.
	"MULTI": true, "DISCARD": true, "UNWATCH": true,
	// These look at nothing.
	"PING": true, "ECHO": true,
}

func stripeOf[K string | []byte](key K) int { return store.KeyStripe(key, gateStripes) }

// planWrite works out the hold a write of cmd needs, without locking.
func (g *writeGate) planWrite(h *gateHold, ctx *command.Context, t nameTraits) *gateHold {
	cmd, args := ctx.Command, ctx.Args
	h.reset(g, false, false)
	if cmd == "INVALIDATE" && g.planInvalidate(h, ctx) {
		return h
	}
	if t.has(ntExclusive) || globalRead(cmd, args) {
		h.exclusive = true
	} else if key, ok := ctx.SoleFirstKey(); ok {
		h.stripes = append(h.inline[:0], stripeOf(key))
	} else if len(args) > 0 && command.AllArgsAreKeys(cmd, args) {
		keyStripes(h, args, argStripe)
	} else {
		keys := ctx.CommandKeys()
		if len(keys) == 0 {
			h.exclusive = true
		} else {
			keyStripes(h, keys, keyStripe)
		}
	}
	return h
}

// maxInvalidateStripes bounds the keys (and the tags) INVALIDATE locks the
// stripes of one by one; a larger invalidation takes the whole gate.
// maxInvalidateStripes bounds the tags a striped INVALIDATE may name,
// maxInvalidateKeys the keys they may have, and maxInvalidateHeld the
// stripes it may hold: covering most of the gate stripe by stripe costs
// more than taking the whole gate.
const (
	maxInvalidateStripes = 32
	maxInvalidateKeys    = 256
	maxInvalidateHeld    = gateStripes * 3 / 4
)

// planInvalidate plans INVALIDATE tag [tag ...] [CASCADE] on the stripes of
// the keys its tags (and with CASCADE the tags below them) have now, so
// invalidating small tags does not stop every other write. A key that joins
// one of the tags before the hold is taken is not covered: the command then
// escalates to the whole gate (see Context.Escalate).
func (g *writeGate) planInvalidate(h *gateHold, ctx *command.Context) bool {
	if ctx.Store == nil || len(ctx.Args) == 0 || len(ctx.Args) > maxInvalidateStripes+1 {
		return false
	}
	ti := ctx.Store.GetTagIndex()
	tags := command.InvalidateTags(ti, ctx.Args)
	if len(tags) > maxInvalidateStripes {
		return false
	}
	var held stripeSet
	budget := maxInvalidateKeys
	for _, tag := range tags {
		held.add(stripeOf(tag))
		ok := ti.KeysUpTo(tag, budget, func(k string) {
			held.add(stripeOf(k))
			budget--
		})
		if !ok {
			return false
		}
	}
	if held.count() > maxInvalidateHeld {
		return false
	}
	h.stripes = h.inline[:0]
	if held.count() > len(h.inline) {
		h.stripes = h.spill[:0]
	}
	h.stripes = held.appendTo(h.stripes)
	if cap(h.stripes) > len(h.inline) {
		h.spill = h.stripes[:0]
	}
	ctx.KeyHeld = held.hasKey
	return true
}

// stripeSet is a set of gate stripes.
type stripeSet [gateStripes / 64]uint64

func (s *stripeSet) add(stripe int) { s[stripe/64] |= 1 << (stripe % 64) }

func (s stripeSet) hasKey(key string) bool {
	stripe := stripeOf(key)
	return s[stripe/64]&(1<<(stripe%64)) != 0
}

func (s *stripeSet) count() int {
	n := 0
	for _, w := range s {
		n += bits.OnesCount64(w)
	}
	return n
}

// appendTo appends the stripes in ascending order, the order they are locked in.
func (s *stripeSet) appendTo(stripes []int) []int {
	for i, w := range s {
		for w != 0 {
			stripes = append(stripes, i*64+bits.TrailingZeros64(w))
			w &= w - 1
		}
	}
	return stripes
}

func globalRead(cmd string, args [][]byte) bool {
	switch cmd {
	case "KEYS", "SCAN", "DBSIZE", "RANDOMKEY":
		return true
	case "SORT", "SORT_RO":
		for i := 1; i+1 < len(args); i++ {
			if strings.EqualFold(string(args[i]), "BY") && !strings.EqualFold(string(args[i+1]), "nosort") {
				return true
			}
			if strings.EqualFold(string(args[i]), "GET") && string(args[i+1]) != "#" {
				return true
			}
		}
	}
	return false
}

// planRead works out the hold a read of cmd needs, without locking.
func (g *writeGate) planRead(h *gateHold, ctx *command.Context) *gateHold {
	h.reset(g, true, globalRead(ctx.Command, ctx.Args))
	if h.exclusive {
		return h
	}
	if key, ok := ctx.SoleFirstKey(); ok {
		h.stripes = append(h.inline[:0], stripeOf(key))
	} else if command.AllArgsAreKeys(ctx.Command, ctx.Args) {
		keyStripes(h, ctx.Args, argStripe)
	} else {
		keyStripes(h, ctx.CommandKeys(), keyStripe)
	}
	return h
}

// covers reports whether holding h already gives what want needs: the same
// mode and the same stripes. Exclusive holds are never shared, so a pipeline
// cannot keep the whole server waiting.
func (h *gateHold) covers(want *gateHold) bool {
	if h == nil || want == nil || h.exclusive || want.exclusive || h.read != want.read || len(h.stripes) != len(want.stripes) {
		return false
	}
	for i := range h.stripes {
		if h.stripes[i] != want.stripes[i] {
			return false
		}
	}
	return true
}

// appendStripe inserts stripe into the sorted, duplicate-free list. Locking
// the stripes in ascending order keeps two multi-key writes from deadlocking.
func appendStripe(stripes []int, stripe int) []int {
	i := sort.SearchInts(stripes, stripe)
	if i < len(stripes) && stripes[i] == stripe {
		return stripes
	}
	stripes = append(stripes, 0)
	copy(stripes[i+1:], stripes[i:])
	stripes[i] = stripe
	return stripes
}

// acquireKey takes the gate for a write of key alone.
// evictGuard lets a write evict victim only when the eviction's DEL is
// recorded where it happened, as Redis evicts before a command runs. A
// write records its effects after the store applied them, so evicting a key
// another command had just written recorded the DEL before that write, and
// evicting a key the evicting command itself had used recorded it before
// the command; either way the replicas and the AOF kept a key the master
// had evicted. So a victim is, before the command ran, any key of the
// stripes the command holds (a command holding the
// whole gate evicts only then), or a key of a free stripe, taken until the
// eviction is recorded. Halfway through a command its own keys are never
// victims, not even the one it writes: it may have read that key already
// (PFMERGE reads its destination as a source), and the write is refused as
// when there is nothing to evict. Taking it never waits: the evicting command holds
// stripes of its own, and the store picks another victim.
func (g *writeGate) evictGuard(victim, writing string, before bool) (func(), bool) {
	if g.whole.Load() {
		return func() {}, before
	}
	s := stripeOf(victim)
	if before && writing != "" && stripeOf(writing) == s {
		return func() {}, true
	}
	mu := &g.stripes[s]
	if !mu.TryLock() {
		return nil, false
	}
	return func() {
		mu.Unlock()
		if g.queues[s].waiting.Load() != 0 {
			g.passTurn(s)
		}
	}, true
}

// tryKey takes the gate for key alone if nothing is in the way, and otherwise
// reports whether that is the whole gate.
func (g *writeGate) tryKey(key string) (release func(), ok, whole bool) {
	if !g.global.TryRLock() {
		return nil, false, true
	}
	s := stripeOf(key)
	if !g.stripes[s].TryLock() {
		g.global.RUnlock()
		return nil, false, false
	}
	return func() {
		g.stripes[s].Unlock()
		if g.queues[s].waiting.Load() != 0 {
			g.passTurn(s)
		}
		g.global.RUnlock()
	}, true, false
}

func (g *writeGate) acquireKey(key string) *gateHold {
	h := &gateHold{g: g}
	h.stripes = append(h.inline[:0], stripeOf(key))
	h.lock()
	return h
}

// tryLock takes a hold of one stripe if nothing has to be waited for.
func (h *gateHold) tryLock() bool {
	if h.exclusive || len(h.stripes) != 1 || !h.g.global.TryRLock() {
		return false
	}
	stripe := &h.g.stripes[h.stripes[0]]
	if h.read && stripe.TryRLock() || !h.read && stripe.TryLock() {
		return true
	}
	h.g.global.RUnlock()
	return false
}

func (h *gateHold) lock() {
	if h.exclusive {
		h.g.global.Lock()
		h.g.whole.Store(true)
		return
	}
	h.g.global.RLock()
	for _, s := range h.stripes {
		switch {
		case h.read:
			h.g.stripes[s].RLock()
		case len(h.stripes) == 1:
			lockStripe(&h.g.stripes[s])
		default:
			// A multi-key write waits without spinning: yielding on
			// several stripes at once kept the scheduler's run queue lock
			// busy and slowed every client.
			h.g.stripes[s].Lock()
		}
	}
}

// stripeSpins bounds how often lockStripe retries before it parks.
const stripeSpins = 64

// lockStripe write-locks mu, retrying briefly before blocking. Pipelined
// writes to one hot key hand a stripe between connections every few
// microseconds; once waiters have queued for a millisecond sync.Mutex hands
// it over in FIFO order to parked goroutines, and the wakeup then costs more
// than the commands the hold covers.
func lockStripe(mu *sync.RWMutex) {
	for i := 0; i < stripeSpins; i++ {
		if mu.TryLock() {
			return
		}
		runtime.Gosched()
	}
	mu.Lock()
}

func (h *gateHold) unlock() {
	if h.exclusive {
		h.g.whole.Store(false)
		h.g.global.Unlock()
		return
	}
	for i := len(h.stripes) - 1; i >= 0; i-- {
		s := h.stripes[i]
		if h.read {
			h.g.stripes[s].RUnlock()
		} else {
			h.g.stripes[s].Unlock()
		}
		if h.g.queues[s].waiting.Load() != 0 {
			h.g.passTurn(s)
		}
	}
	h.g.global.RUnlock()
}

// replicaRefuses reports whether a read-only replica refuses cmd from a
// client. Scripts run, but in read-only mode (see Context.ReplicaReadOnly).
func replicaRefuses(cmd string, args [][]byte) bool {
	switch cmd {
	case "PFCOUNT":
		return false
	case "EVAL", "EVALSHA", "FCALL", "SCRIPT":
		return false
	case "BATCH.EXEC", "PIPELINE.EXEC":
		return command.BatchWrites(args)
	}
	if writes, container := command.IsContainerWrite(cmd, args); container {
		return writes
	}
	return persistedCommand(cmd, args) || command.IsWriteCommand(cmd)
}

// PauseWrites implements replication.WritePauser for FAILOVER: client
// writes pause until the given time, and the writes already running finish
// first.
func (s *Server) PauseWrites(until time.Time) { s.pauseWritesForFailover(until) }

// UnpauseWrites implements replication.WritePauser.
func (s *Server) UnpauseWrites() { s.unpauseClients() }

// LockWrites implements replication.Host.
func (s *Server) LockWrites() {
	s.gate.global.Lock()
	s.gate.whole.Store(true)
}

// UnlockWrites implements replication.Host.
func (s *Server) UnlockWrites() {
	s.gate.whole.Store(false)
	s.gate.global.Unlock()
}

func (s *Server) CommitFullSync(dbs *store.Databases, replay *command.Router) error {
	if dbs.Count() != s.dbs.Count() {
		return errors.New("replication database count mismatch")
	}
	functions := replay.FunctionRegistry().CloneForStore(s.Store())
	searchIndexes := replay.SearchIndexes()
	if aof := s.aof(); aof != nil {
		if err := aof.Rewrite(replication.DBSource{DBs: dbs, Functions: functions.DumpPayload(), Search: slices.Concat(searchIndexes.Commands(), tagLinkCommands(dbs))}); err != nil {
			return err
		}
	}
	if err := s.dbs.ReplaceFrom(dbs); err != nil {
		return err
	}
	s.router.SetFunctionRegistry(functions)
	s.router.SetSearchIndexes(searchIndexes)
	return nil
}

func (s *Server) FunctionPayload() ([]byte, error) {
	return s.snapshotFunctionCommand([][]byte{[]byte("DUMP")})
}

// SearchCommands implements replication.Host: the commands a snapshot
// starts with to rebuild what lives outside the keys, the search indexes and
// the tag hierarchy.
func (s *Server) SearchCommands() [][]string {
	return slices.Concat(s.router.SearchIndexes().Commands(), tagLinkCommands(s.dbs))
}

// tagLinkCommands returns the TAGLINK commands that rebuild the tag
// hierarchy of every database of dbs, each database's after a SELECT, ending
// in database 0 as the keys that follow them in a snapshot expect.
func tagLinkCommands(dbs *store.Databases) [][]string {
	var cmds [][]string
	selected := 0
	dbs.ForEach(func(db int, st *store.Store) {
		edges := st.GetTagIndex().Edges()
		if len(edges) == 0 {
			return
		}
		if db != selected {
			cmds = append(cmds, []string{"SELECT", strconv.Itoa(db)})
			selected = db
		}
		for _, e := range edges {
			cmds = append(cmds, command.TagEdgeCommand(e))
		}
	})
	if selected != 0 {
		cmds = append(cmds, []string{"SELECT", "0"})
	}
	return cmds
}

// persistenceSource is dbs with the state an AOF rewrite or a snapshot
// carries besides the keys: the function libraries and the search indexes.
func (s *Server) persistenceSource(dbs *store.Databases) (replication.DBSource, error) {
	functions, err := s.FunctionPayload()
	if err != nil {
		return replication.DBSource{}, err
	}
	return replication.DBSource{DBs: dbs, Functions: functions, Search: s.SearchCommands()}, nil
}

// ListeningPort implements replication.Host.
func (s *Server) ListeningPort() int {
	if s.listener != nil {
		if addr, ok := s.listener.Addr().(*net.TCPAddr); ok {
			return addr.Port
		}
	}
	return s.cfg.Server.Port
}

// Replication returns the server's replication manager.
func (s *Server) Replication() *replication.Manager {
	return s.repl
}

// newReplication builds the replication manager and connects it to the
// router, the store hooks and the persistence hooks.
func (s *Server) newReplication(cfg *config.Config) error {
	rc := cfg.Replication
	var replTLS *tls.Config
	// In cluster mode a node's client port is the one replicas sync from, so
	// when it speaks TLS the replicas dial it with TLS too.
	if rc.TLS || (cfg.Cluster.Enabled && cfg.Server.TLSCertFile != "") {
		var err error
		if replTLS, err = peerTLSConfig(&cfg.Server); err != nil {
			return fmt.Errorf("replication TLS: %w", err)
		}
	}
	s.repl = replication.New(replication.Config{
		TLS:                replTLS,
		MasterAuth:         rc.MasterAuth,
		ReadOnly:           rc.ReadOnly,
		Timeout:            time.Duration(rc.ReplTimeout) * time.Second,
		BacklogSize:        rc.BacklogSize,
		ReplicaBufferLimit: rc.ReplicaBufferLimit,
		AnnounceIP:         rc.ReplicaAnnounceIP,
		AnnouncePort:       rc.ReplicaAnnouncePort,
	}, s, s.router, s.dbs)
	s.repl.RegisterCommands(s.router)
	s.router.SetPersistFilter(persistedCommand)
	return nil
}

// recordWrites hands writes that ran outside the router (the REST API) to the
// AOF and the replication stream, as one transaction.
func (s *Server) recordWrites(cmds []command.ExecutedCommand) error {
	if len(cmds) == 0 {
		return nil
	}
	if hasLogicalWrites(cmds) {
		s.repl.MarkLocalWrite()
	}
	if aof := s.aof(); aof != nil {
		writes := make([]persistence.Command, len(cmds))
		for i, c := range cmds {
			writes[i] = persistence.Command{Name: c.Name, Args: c.Args, DB: c.DB}
		}
		if err := aof.AppendTransaction(writes); err != nil {
			logger.Error().Err(err).Msg("AOF append failed")
			return errAOFUnavailable
		}
		if err := s.commitAOF(aof, false); err != nil {
			return err
		}
	}
	s.repl.FeedTransaction(cmds)
	return nil
}

// storeHooks returns the store hooks: the plugin dispatchers, and the
// replication of expirations and evictions as DEL.
func (s *Server) storeHooks() store.StoreHooks {
	return store.StoreHooks{
		OnEvict:         s.pluginMgr.RunEvictHooks,
		OnExpire:        s.pluginMgr.RunExpireHooks,
		OnTagInvalidate: s.pluginMgr.RunTagInvalidateHooks,
		OnExpireLocked: func(st *store.Store, key string) {
			s.recordRemoval(st, key)
			s.router.TouchSearchKey(st, key)
		},
		OnEvictLocked: func(st *store.Store, key string) {
			s.recordRemoval(st, key)
			s.router.TouchSearchKey(st, key)
		},
		ExpiryGuard: func(_ *store.Store, key string) func() {
			return s.gate.acquireKey(key).unlock
		},
		EvictGuard: func(_ *store.Store, victim, writing string, before bool) (func(), bool) {
			return s.gate.evictGuard(victim, writing, before)
		},
		ColdGuard: func(st *store.Store, key string) (func(), bool, bool) {
			if s.router.SearchCovers(key) {
				return nil, false, false
			}
			return s.gate.tryKey(key)
		},
	}
}

// refuseOnReplica answers a client's write on a read-only replica with the
// READONLY error, and reports whether it did. Inside MULTI the transaction is
// aborted, as Redis does for a command that fails to queue.
func (s *Server) refuseOnReplica(ctx *command.Context) bool {
	if s == nil || s.repl == nil || !s.repl.ReadOnly() {
		return false
	}
	ctx.ReplicaReadOnly = true
	if !replicaRefuses(ctx.Command, ctx.Args) && !command.ScriptMayWrite(ctx) {
		return false
	}
	if s.router.ClusterRedirects(ctx) {
		// In cluster mode the redirection comes first, as in Redis.
		return false
	}
	if s.router.RequirePass() != "" && !ctx.IsAuthenticated() {
		// The router answers NOAUTH first.
		return false
	}
	if ctx.Transaction != nil && ctx.Transaction.IsActive() {
		ctx.Transaction.Abort()
	}
	command.RecordRejected(ctx.Command, ctx.Args)
	_ = ctx.Writer.WriteError(readOnlyReplicaError)
	return true
}

func (s *Server) holdGate(ctx *command.Context) func() {
	h := s.planGate(ctx, traitsOfName(ctx.Command), &gateHold{})
	if h == nil {
		return func() {}
	}
	h.lock()
	if h.exclusive && !traitsOfName(ctx.Command).has(ntBlocking) {
		thaw := s.freezeCommandTime(ctx)
		return func() { thaw(); h.unlock() }
	}
	ctx.BeforeWait = h.unlock
	ctx.AfterWait = h.lock
	ctx.Escalate = func() {
		h.unlock()
		h.exclusive, h.stripes = true, nil
		h.lock()
	}
	return h.unlock
}

// freezeCommandTime stands every key's expiry still at the present
// millisecond for a command holding the whole write gate, as Redis runs a
// command at one time (its commandTimeSnapshot), and returns what lets the
// clock go on. Without it a key could expire between two lookups of the
// same command: RENAME a b of a key about to expire, looking at b after
// moving it there, found b expired and recorded its DEL before the RENAME,
// so the AOF and the replicas kept b where the master had none.
func (s *Server) freezeCommandTime(ctx *command.Context) func() {
	if s.dbs == nil {
		return func() {}
	}
	ms := time.Now().UnixMilli()
	ctx.SetCommandTime(ms)
	return s.dbs.FreezeExpiry(ms)
}

// planGate fills h with the hold ctx's command, whose traits are t, needs and returns it,
// unlocked, or returns nil when the command runs without the gate.
func (s *Server) planGate(ctx *command.Context, t nameTraits, h *gateHold) *gateHold {
	if s == nil {
		return nil
	}
	if ctx.Command != "EXEC" && ctx.Transaction != nil && ctx.Transaction.IsActive() {
		// Inside MULTI the command is only queued; EXEC runs it.
		return nil
	}
	// The write gate is taken by every command recorded in the AOF and the
	// replication stream, by EXEC, which runs them, and by the exclusive
	// writes.
	if t.has(ntUngated) || command.ScriptControl(ctx.Command, ctx.Args) || s.router.ShutdownBesideScript(ctx.Command, ctx.Args) {
		return nil
	}
	if t.has(ntWrite|ntExclusive) || ctx.Command == "EXEC" || scriptPersisted(ctx.Command, ctx.Args) {
		return s.gate.planWrite(h, ctx, t)
	}
	return s.gate.planRead(h, ctx)
}

func hasLogicalWrites(cmds []command.ExecutedCommand) bool {
	for _, cmd := range cmds {
		if cmd.Name != "PFCOUNT" && cmd.Name != "SELECT" {
			return true
		}
	}
	return false
}
