package command

import (
	"crypto/tls"
	"strconv"
	"strings"
	"sync"

	"github.com/cachestorm/cachestorm/internal/cluster"
	"github.com/cachestorm/cachestorm/internal/hashslot"
)

// Routing decides, before a command runs or is queued, whether this node of
// a cluster serves the slot of its keys, and what to tell the client if not.

// ClusterConn is what a connection to a cluster node keeps.
type ClusterConn struct {
	// ReadOnly is set by READONLY; Asking by ASKING, for one command.
	ReadOnly bool
	Asking   bool
	// Internal marks a connection of another node, which proved to know the
	// cluster's secret with AUTH and may use CLUSTER SYNCSLOTS. NodeID is
	// the node it said it is.
	Internal bool
	NodeID   string
	// RestoreTags: the node at the other end takes RESTORE ... TAGS.
	RestoreTags bool

	// About the command running: the slot of its keys plus one, 0 without
	// keys, whether it came after ASKING, and the bytes this node sent for
	// it beside the reply.
	slot     int
	asked    bool
	extraOut uint64
}

// SetCluster turns cluster mode on, before the server takes connections.
func (r *Router) SetCluster(c *cluster.Cluster) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cluster = c
}

// Cluster returns the cluster state, nil outside cluster mode.
func (r *Router) Cluster() *cluster.Cluster { return r.cluster }

// SetMigrateTLS sets the TLS configuration for connections to the other
// nodes' client ports.
func (r *Router) SetMigrateTLS(cfg *tls.Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.migrateTLS = cfg
}

// MigrateTLSConfig returns what SetMigrateTLS set, nil for plain TCP.
func (r *Router) MigrateTLSConfig() *tls.Config {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.migrateTLS
}

func (ctx *Context) clusterState() *cluster.Cluster {
	if r := ctx.dispatcher(); r != nil {
		return r.cluster
	}
	return nil
}

// commandSlot is the slot of the running command's keys plus one, 0 when it
// has none or this is no cluster.
func (ctx *Context) commandSlot() int {
	if ctx.ClusterConn == nil {
		return 0
	}
	return ctx.ClusterConn.slot
}

// beginRouting starts a command on the connection. It uses up an ASKING,
// except on MULTI and commands queued inside a transaction (EXEC/DISCARD/RESET
// consume it).
func (c *ClusterConn) beginRouting(cmd string, inMulti bool) {
	c.slot, c.extraOut = 0, 0
	c.asked = c.Asking
	if cmd == "MULTI" || (inMulti && cmd != "EXEC" && cmd != "DISCARD" && cmd != "RESET") {
		return
	}
	c.Asking = false
}

// keyPlan is how a command's keys are found in its arguments.
type keyPlan struct {
	kind keyPlanKind
	// For keysInRange, as indexes of the arguments; a negative last counts
	// from the end.
	first, last, step int
}

type keyPlanKind int8

const (
	keysNone    keyPlanKind = iota // the command never names a key
	keysInRange                    // at fixed places
	keysBySearch
)

// keyPlans caches keyPlanOf, whose tables never change.
var keyPlans sync.Map

func keyPlanFor(cmd string) keyPlan {
	if p, ok := keyPlans.Load(cmd); ok {
		return p.(keyPlan)
	}
	p := keyPlanOf(cmd)
	keyPlans.Store(cmd, p)
	return p
}

func keyPlanOf(cmd string) keyPlan {
	search := keyPlan{kind: keysBySearch}
	meta := redisCommandMeta(cmd)
	if meta == nil {
		if keyShapeOf(cmd) == keyShapeNone {
			return keyPlan{}
		}
		return search
	}
	if len(meta.subs) > 0 {
		for _, sub := range meta.subs {
			if commandHasKeys(sub) {
				return search
			}
		}
		return keyPlan{}
	}
	if len(meta.keySpecs) == 0 {
		if strings.Contains(cmd, ".") {
			return search // a module command, whose table lists no keys
		}
		return keyPlan{}
	}
	if len(meta.keySpecs) > 1 {
		return search
	}
	s := &meta.keySpecs[0]
	if s.bsType != "index" || s.fkType != "range" || s.limit != 0 || s.hasFlag("incomplete") {
		return search
	}
	// A channel is not a key, but it has a slot like one.
	p := keyPlan{kind: keysInRange, first: s.bsIndex - 1, last: s.lastKey, step: max(s.keyStep, 1)}
	if p.last >= 0 {
		p.last += p.first
	}
	return p
}

// routedKeys calls visit with each key or shard channel that cmd names in
// args, until visit returns false.
func routedKeys(cmd string, args [][]byte, visit func(key string) bool) {
	var keys []string
	switch p := keyPlanFor(cmd); p.kind {
	case keysNone:
		return
	case keysInRange:
		last := p.last
		if last < 0 {
			last += len(args)
		}
		for i := p.first; i <= last && i < len(args); i += p.step {
			if !visit(string(args[i])) {
				return
			}
		}
		return
	}
	if meta := redisCommandMeta(cmd); meta == nil || len(meta.keySpecs) == 0 && len(meta.subs) == 0 {
		keys = CommandKeys(cmd, args)
	} else if found, ok := keysBySpecs(cmd, args); ok {
		keys = found
	} else {
		switch cmd {
		case "SORT", "SORT_RO", "GEORADIUS", "GEORADIUSBYMEMBER":
			if len(args) > 0 {
				keys = []string{string(args[0])}
				// The last STORE is the one that counts.
				if to := storeKeyAfter(args[1:]); len(to) > 0 {
					keys = append(keys, to[len(to)-1])
				}
			}
		default:
			if !hasSubcommands(cmd) {
				keys = CommandKeys(cmd, args)
			}
		}
	}
	for _, k := range keys {
		if !visit(k) {
			return
		}
	}
}

// slotOfKeys returns the slot of all keys that cmds name, -1 when they name
// none. same is false when the keys are in more than one slot.
func slotOfKeys(cmds []queuedCommand) (slot int, same bool) {
	slot, same = -1, true
	for _, c := range cmds {
		routedKeys(c.cmd, c.args, func(key string) bool {
			s := hashslot.Key(key)
			if slot >= 0 && s != slot {
				same = false
			}
			slot = s
			return same
		})
		if !same {
			return -1, false
		}
	}
	return slot, true
}

// CommandSlot is the slot of the keys that cmd names in args: -1 when it
// names none, -2 when they are in more than one slot.
func CommandSlot(cmd string, args [][]byte) int {
	slot, same := slotOfKeys([]queuedCommand{{cmd: CanonicalName(cmd), args: args}})
	if !same {
		return -2
	}
	return slot
}

// onShardChannels reports whether cmd names shard channels, not keys.
func onShardChannels(cmd string) bool {
	return cmd == "SPUBLISH" || cmd == "SSUBSCRIBE" || cmd == "SUNSUBSCRIBE"
}

// mayWrite reports whether cmd counts as a write before it runs: a write
// command, or a script that does not declare to write nothing. A script in
// the old style, without a #! line, declares nothing either way and is held
// to what it calls.
func mayWrite(ctx *Context, cmd string, args [][]byte) bool {
	if runsScript(cmd) {
		return declaredWriter(ctx, cmd, args)
	}
	if hasSubcommands(cmd) && redisCommandMeta(cmd) != nil && len(args) > 0 {
		sub := lookupRedisCommandMeta([]string{cmd, string(args[0])})
		return sub != nil && sub.hasFlag("write")
	}
	return isWriteCommand(cmd) || commandHasFlag(cmd, "write")
}

// ScriptMayWrite reports whether a command that runs a script counts as a
// write, which a read-only replica refuses.
func ScriptMayWrite(ctx *Context) bool {
	return runsScript(ctx.Command) && declaredWriter(ctx, ctx.Command, ctx.Args)
}

func runsScript(cmd string) bool {
	switch cmd {
	case "EVAL", "EVAL_RO", "EVALSHA", "EVALSHA_RO", "FCALL", "FCALL_RO":
		return true
	}
	return false
}

func declaredWriter(ctx *Context, cmd string, args [][]byte) bool {
	if len(args) == 0 {
		return false
	}
	name := string(args[0])
	switch cmd {
	case "FCALL", "FCALL_RO":
		_, fn, ok := functionRegistryFor(ctx).resolveFunction(name)
		return ok && !hasFlag(fn.Flags, "no-writes")
	case "EVALSHA", "EVALSHA_RO":
		script, ok := getScriptEngine(ctx.Store).lookupScript(name)
		if !ok {
			return false
		}
		name = script
	}
	if !strings.HasPrefix(name, "#!") {
		return false
	}
	_, declared, problem := parseScriptShebang(name)
	return problem == "" && !declared.noWrites
}

// IsContainerWrite reports whether cmd is one of Redis' commands with
// subcommands, and if so whether the subcommand in args writes.
func IsContainerWrite(cmd string, args [][]byte) (writes, container bool) {
	if !hasSubcommands(cmd) || redisCommandMeta(cmd) == nil || len(args) == 0 {
		return false, false
	}
	return mayWrite(nil, cmd, args), true
}

// verdict is what routing says of a command.
type verdict int8

const (
	served        verdict = iota
	crossesSlots          // the keys are in several slots
	slotUnserved          // no node has the slot
	clusterDown           // the cluster does not work
	clusterDownRO         // the cluster only takes reads
	moved                 // another node has the slot
	ask                   // the slot is moving away and the key went ahead
	partlyMoved           // the slot is moving and only some keys are here
)

// routing is a verdict with the slot it is about, -1 for none, and the node
// to turn to for moved and ask.
type routing struct {
	verdict verdict
	slot    int
	node    cluster.Addr
}

// reply is the error a client gets.
func (r routing) reply() string {
	switch r.verdict {
	case crossesSlots:
		return "CROSSSLOT Keys in request don't hash to the same slot"
	case slotUnserved:
		return "CLUSTERDOWN Hash slot not served"
	case clusterDown:
		return "CLUSTERDOWN The cluster is down"
	case clusterDownRO:
		return "CLUSTERDOWN The cluster is down and only accepts read commands"
	case partlyMoved:
		return "TRYAGAIN Multiple keys request during rehashing of slot"
	}
	word := "MOVED "
	if r.verdict == ask {
		word = "ASK "
	}
	return word + strconv.Itoa(r.slot) + " " + r.node.Endpoint()
}

// route decides on cmds: a command, or all that an EXEC is to run. asked
// tells that the client sent ASKING first.
func (r *Router) route(ctx *Context, cmds []queuedCommand, asked bool) routing {
	slot, same := slotOfKeys(cmds)
	if !same {
		// No node serves this now or later, so it goes before what may pass.
		return routing{verdict: crossesSlots, slot: -1}
	}
	if slot < 0 {
		return routing{slot: -1}
	}
	at := func(v verdict) routing { return routing{verdict: v, slot: slot} }
	st := r.cluster.Slot(slot)
	if !st.Assigned {
		return at(slotUnserved)
	}

	writes, channelsOnly, migrates := false, true, false
	needWrites := !st.Healthy || !st.Mine
	for _, c := range cmds {
		if keyPlanFor(c.cmd).kind == keysNone {
			// Beside keyed commands, as in a transaction, it still counts.
			writes = writes || needWrites && mayWrite(ctx, c.cmd, c.args)
			continue
		}
		channelsOnly = channelsOnly && onShardChannels(c.cmd)
		migrates = migrates || c.cmd == "MIGRATE"
		asked = asked || c.cmd == "RESTORE-ASKING"
		writes = writes || needWrites && mayWrite(ctx, c.cmd, c.args)
	}
	if !st.Healthy && !channelsOnly {
		if !st.AllowReadsWhenDown {
			return at(clusterDown)
		}
		if writes {
			return at(clusterDownRO)
		}
	}

	if (st.MigratingSet || st.Importing) && !channelsOnly {
		if migrates {
			return at(served) // MIGRATE is what moves the keys
		}
		several, here, gone := presence(ctx, cmds)
		if st.MigratingSet && gone {
			if here {
				return at(partlyMoved)
			}
			return routing{verdict: ask, slot: slot, node: st.Migrating}
		}
		if st.Importing && asked {
			if several && gone {
				return at(partlyMoved)
			}
			return at(served)
		}
	}
	if st.Mine || channelsOnly && st.Importing && asked {
		return at(served)
	}
	if st.OwnerIsMyMaster && !writes && (channelsOnly || ctx.ClusterConn != nil && ctx.ClusterConn.ReadOnly) {
		return at(served)
	}
	return routing{verdict: moved, slot: slot, node: st.Owner}
}

// presence looks at the keys of cmds: whether they are several different
// ones, whether any is here, and whether any is not.
func presence(ctx *Context, cmds []queuedCommand) (several, here, gone bool) {
	first, any := "", false
	for _, c := range cmds {
		if onShardChannels(c.cmd) {
			continue
		}
		routedKeys(c.cmd, c.args, func(key string) bool {
			if !any {
				first, any = key, true
			} else if key != first {
				several = true
			}
			// Peek leaves the key's access time and an expired key alone.
			if _, ok := ctx.Store.Peek(key); ok {
				here = true
			} else {
				gone = true
			}
			return true
		})
	}
	return several, here, gone
}

// routable returns what routing has to look at for the command in ctx: the
// command, or what EXEC would run. ok is false for a command that runs here
// in any case.
func (r *Router) routable(ctx *Context) (cmds []queuedCommand, ok bool) {
	if r == nil || r.cluster == nil || ctx.FromMaster || ctx.Replaying {
		return nil, false
	}
	return commandsToRun(ctx)
}

// commandsToRun returns the command in ctx, or what it would run as an EXEC.
// ok is false when no key can be among them.
func commandsToRun(ctx *Context) (cmds []queuedCommand, ok bool) {
	if ctx.Command == "EXEC" {
		if ctx.Transaction == nil || !ctx.Transaction.IsActive() || ctx.Transaction.IsAborted() {
			return nil, false
		}
		cmds = ctx.Transaction.GetQueued()
		return cmds, len(cmds) > 0
	}
	if keyPlanFor(ctx.Command).kind == keysNone {
		return nil, false
	}
	return []queuedCommand{{cmd: ctx.Command, args: ctx.Args}}, true
}

// ClusterRedirects reports whether routing would refuse the command in ctx.
// It changes nothing.
func (r *Router) ClusterRedirects(ctx *Context) bool {
	cmds, ok := r.routable(ctx)
	return ok && r.route(ctx, cmds, ctx.ClusterConn != nil && ctx.ClusterConn.Asking).verdict != served
}

// refusedByRouting answers the command in ctx if this node does not serve
// it, and reports whether it did. The transaction it belongs to is then lost.
func (r *Router) refusedByRouting(ctx *Context) bool {
	cmds, ok := r.routable(ctx)
	if !ok {
		return false
	}
	to := r.route(ctx, cmds, ctx.ClusterConn != nil && ctx.ClusterConn.asked)
	if ctx.ClusterConn != nil {
		ctx.ClusterConn.slot = to.slot + 1
	}
	if to.verdict == served {
		return false
	}
	if tx := ctx.Transaction; tx != nil && tx.IsActive() {
		if ctx.Command == "EXEC" {
			tx.Clear()
			tx.ClearWatch()
		} else {
			tx.Abort()
		}
	}
	_ = ctx.Writer.WriteError(to.reply())
	return true
}

// scriptRefusals are the errors a script gets where a client gets a reply it
// could follow.
var scriptRefusals = map[verdict]string{
	slotUnserved:  "ERR Script attempted to access a slot not served",
	clusterDown:   "ERR Script attempted to execute a command while the cluster is down",
	clusterDownRO: "ERR Script attempted to execute a write command while the cluster is down and readonly",
	moved:         "ERR Script attempted to access a non local key in a cluster node",
	ask:           "ERR Script attempted to access a non local key in a cluster node",
	partlyMoved:   "ERR Script attempted to access a non local key in a cluster node",
}

// routingError returns the error for a command that the script may not run:
// this node must serve its keys, and unless the script allows cross-slot
// keys, all its commands must stay in one slot. It is "" for the others.
func (s *scriptRun) routingError(name string, args [][]byte) string {
	r := s.router
	if r == nil || r.cluster == nil || s.ctx.FromMaster || s.ctx.Replaying || keyPlanFor(name).kind == keysNone {
		return ""
	}
	to := r.route(s.ctx, []queuedCommand{{cmd: name, args: args}}, s.ctx.ClusterConn != nil && s.ctx.ClusterConn.asked)
	if to.verdict == crossesSlots {
		return "ERR Command '" + strings.ToLower(name) + "' in script attempted to access keys that don't hash to the same slot"
	}
	if to.verdict != served {
		return scriptRefusals[to.verdict]
	}
	if to.slot >= 0 && !s.crossSlot {
		if s.slot != 0 && s.slot != to.slot+1 {
			return "ERR Script attempted to access keys that do not hash to the same slot"
		}
		s.slot = to.slot + 1
	}
	return ""
}
