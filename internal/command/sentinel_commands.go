package command

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/sentinel"
)

// ServeSentinel listens on the configured sentinel port for peer traffic. It
// blocks until ctx is cancelled, at which point Serve closes its listener and
// returns, so callers should run it on its own goroutine and cancel ctx during
// shutdown.
func ServeSentinel(ctx context.Context) error {
	s := EnsureSentinel()
	port := SentinelConfigTemplate().Port
	if port <= 0 {
		return fmt.Errorf("sentinel port not configured")
	}
	return s.Serve(ctx, port)
}

// sentinelMu guards globalSentinel and sentinelConfig: the server configures
// them at startup while connection goroutines may already run SENTINEL.
var (
	sentinelMu     sync.Mutex
	globalSentinel *sentinel.Sentinel
)

func InitSentinel(cfg sentinel.Config) {
	sentinelMu.Lock()
	defer sentinelMu.Unlock()
	globalSentinel = sentinel.New(cfg)
}

// sentinelConfig is the configuration EnsureSentinel builds the singleton
// from. server.New overwrites it from the `sentinel` section of the loaded
// config (see ConfigureSentinel) so deployments can set ID, Addr, Port, Quorum,
// DownAfter and FailoverTime. The value below is the fallback used when nothing
// configured one — it mirrors config.Default().Sentinel.
var sentinelConfig = sentinel.Config{
	ID:   "sentinel-1",
	Addr: "127.0.0.1",
	Port: 26379,
}

// ConfigureSentinel installs the configuration EnsureSentinel will use for any
// sentinel constructed from now on. It does not replace an already-constructed
// singleton; call it during startup, before the first SENTINEL command.
func ConfigureSentinel(cfg sentinel.Config) {
	sentinelMu.Lock()
	defer sentinelMu.Unlock()
	sentinelConfig = cfg
}

// SentinelConfigTemplate returns a copy of the configuration EnsureSentinel
// currently holds, so callers can inspect what would be built.
func SentinelConfigTemplate() sentinel.Config {
	sentinelMu.Lock()
	defer sentinelMu.Unlock()
	return sentinelConfig
}

// EnsureSentinel constructs the singleton on first use so SENTINEL commands
// answer instead of reporting "sentinel not initialized". Nothing in production
// ever called InitSentinel, so globalSentinel stayed nil for the whole life of
// the server and every SENTINEL subcommand was dead at runtime.
//
// It is idempotent and never replaces a sentinel InitSentinel already
// installed, so an explicit configuration still wins. Constructing is cheap and
// side-effect free: sentinel.New only fills in defaults — no listener, no
// goroutines. StartSentinel remains the explicit step that launches the monitor
// and gossip loops, so building a Server does not silently begin dialling
// masters from every instance.
func EnsureSentinel() *sentinel.Sentinel {
	sentinelMu.Lock()
	defer sentinelMu.Unlock()
	if globalSentinel == nil {
		globalSentinel = sentinel.New(sentinelConfig)
	}
	return globalSentinel
}

func GetSentinel() *sentinel.Sentinel {
	sentinelMu.Lock()
	defer sentinelMu.Unlock()
	return globalSentinel
}

func cmdSENTINEL(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	// Construct the singleton on first use. Previously this bailed with
	// "ERR sentinel not initialized" and SENTINEL was unusable at runtime,
	// because nothing in production ever called InitSentinel.
	EnsureSentinel()

	subCmd := strings.ToUpper(ctx.ArgString(0))

	switch subCmd {
	case "MASTERS":
		return handleSentinelMasters(ctx)
	case "MASTER":
		return handleSentinelMaster(ctx)
	case "SLAVES", "REPLICAS":
		return handleSentinelReplicas(ctx)
	case "GETMASTER":
		return handleSentinelGetMaster(ctx)
	case "MONITOR":
		return handleSentinelMonitor(ctx)
	case "REMOVE":
		return handleSentinelRemove(ctx)
	case "SET":
		return handleSentinelSet(ctx)
	case "RESET":
		return handleSentinelReset(ctx)
	case "FAILOVER":
		return handleSentinelFailover(ctx)
	case "CKQUORUM":
		return handleSentinelCKQuorum(ctx)
	case "INFO":
		return handleSentinelInfo(ctx)
	case "ISMASTERDOWN", "IS-MASTER-DOWN":
		return handleSentinelIsMasterDown(ctx)
	default:
		return ctx.WriteError(fmt.Errorf("ERR unknown subcommand '%s'", subCmd))
	}
}

func handleSentinelMasters(ctx *Context) error {
	masters := GetSentinel().Masters()
	result := make([]*resp.Value, 0, len(masters))

	for _, m := range masters {
		state := "ok"
		switch m.State {
		case sentinel.MasterStateSDown:
			state = "sdown"
		case sentinel.MasterStateODown:
			state = "odown"
		}

		result = append(result, resp.ArrayValue([]*resp.Value{
			resp.BulkString("name"),
			resp.BulkString(m.Name),
			resp.BulkString("ip"),
			resp.BulkString(m.Addr),
			resp.BulkString("port"),
			resp.IntegerValue(int64(m.Port)),
			resp.BulkString("flags"),
			resp.BulkString(strings.Join(m.Flags, ",")),
			resp.BulkString("num-replicas"),
			resp.IntegerValue(int64(m.NumReplicas)),
			resp.BulkString("num-other-sentinels"),
			resp.IntegerValue(int64(m.NumSentinels)),
			resp.BulkString("status"),
			resp.BulkString(state),
		}))
	}

	return ctx.WriteArray(result)
}

func handleSentinelMaster(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	name := ctx.ArgString(1)
	master, ok := GetSentinel().GetMaster(name)
	if !ok {
		return ctx.WriteError(fmt.Errorf("ERR no such master '%s'", name))
	}

	state := "ok"
	switch master.State {
	case sentinel.MasterStateSDown:
		state = "sdown"
	case sentinel.MasterStateODown:
		state = "odown"
	}

	return ctx.WriteArray([]*resp.Value{
		resp.BulkString("name"),
		resp.BulkString(master.Name),
		resp.BulkString("ip"),
		resp.BulkString(master.Addr),
		resp.BulkString("port"),
		resp.IntegerValue(int64(master.Port)),
		resp.BulkString("flags"),
		resp.BulkString(strings.Join(master.Flags, ",")),
		resp.BulkString("num-replicas"),
		resp.IntegerValue(int64(master.NumReplicas)),
		resp.BulkString("num-other-sentinels"),
		resp.IntegerValue(int64(master.NumSentinels)),
		resp.BulkString("status"),
		resp.BulkString(state),
		resp.BulkString("epoch"),
		resp.IntegerValue(master.Epoch),
	})
}

func handleSentinelReplicas(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	name := ctx.ArgString(1)
	master, ok := GetSentinel().GetMaster(name)
	if !ok {
		return ctx.WriteError(fmt.Errorf("ERR no such master '%s'", name))
	}

	result := make([]*resp.Value, 0, len(master.Replicas))
	for _, r := range master.Replicas {
		result = append(result, resp.ArrayValue([]*resp.Value{
			resp.BulkString("ip"),
			resp.BulkString(r.Addr),
			resp.BulkString("port"),
			resp.IntegerValue(int64(r.Port)),
			resp.BulkString("state"),
			resp.BulkString(r.State),
			resp.BulkString("offset"),
			resp.IntegerValue(r.Offset),
		}))
	}

	return ctx.WriteArray(result)
}

func handleSentinelGetMaster(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	name := ctx.ArgString(1)
	addr, port, err := GetSentinel().GetMasterAddr(name)
	if err != nil {
		return ctx.WriteError(err)
	}

	return ctx.WriteArray([]*resp.Value{
		resp.BulkString(addr),
		resp.IntegerValue(int64(port)),
	})
}

func handleSentinelMonitor(ctx *Context) error {
	if ctx.ArgCount() < 5 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	name := ctx.ArgString(1)
	addr := ctx.ArgString(2)
	port, err := strconv.Atoi(ctx.ArgString(3))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}
	quorum, err := strconv.Atoi(ctx.ArgString(4))
	if err != nil {
		return ctx.WriteError(ErrNotInteger)
	}

	if err := GetSentinel().Monitor(name, addr, port, quorum); err != nil {
		return ctx.WriteError(err)
	}

	return ctx.WriteOK()
}

func handleSentinelRemove(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	name := ctx.ArgString(1)
	if err := GetSentinel().Remove(name); err != nil {
		return ctx.WriteError(err)
	}

	return ctx.WriteOK()
}

func handleSentinelSet(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	name := ctx.ArgString(1)
	option := strings.ToLower(ctx.ArgString(2))
	value := ctx.ArgString(3)

	_, ok := GetSentinel().GetMaster(name)
	if !ok {
		return ctx.WriteError(fmt.Errorf("ERR no such master '%s'", name))
	}

	switch option {
	case "down-after-milliseconds":
		_, err := strconv.Atoi(value)
		if err != nil {
			return ctx.WriteError(ErrNotInteger)
		}
		return ctx.WriteOK()
	default:
		return ctx.WriteError(fmt.Errorf("ERR unknown option '%s'", option))
	}
}

func handleSentinelReset(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	pattern := ctx.ArgString(1)
	count := GetSentinel().Reset(pattern)

	return ctx.WriteInteger(int64(count))
}

func handleSentinelFailover(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	name := ctx.ArgString(1)
	if err := GetSentinel().Failover(name); err != nil {
		return ctx.WriteError(err)
	}

	return ctx.WriteOK()
}

func handleSentinelCKQuorum(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	name := ctx.ArgString(1)
	count, err := GetSentinel().CKQUORUM(name)
	if err != nil {
		return ctx.WriteError(err)
	}

	return ctx.WriteInteger(int64(count))
}

func handleSentinelInfo(ctx *Context) error {
	info := GetSentinel().Info()

	var sb strings.Builder
	sb.WriteString("# Sentinel\r\n")
	fmt.Fprintf(&sb, "sentinel_id:%s\r\n", info["sentinel_id"])
	fmt.Fprintf(&sb, "sentinel_addr:%s\r\n", info["sentinel_addr"])
	fmt.Fprintf(&sb, "sentinel_port:%d\r\n", info["sentinel_port"])
	fmt.Fprintf(&sb, "masters:%d\r\n", info["masters"])
	fmt.Fprintf(&sb, "running:%v\r\n", info["running"])
	fmt.Fprintf(&sb, "quorum:%d\r\n", info["quorum"])

	return ctx.WriteBulkString(sb.String())
}

func handleSentinelIsMasterDown(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	// The name is the first argument AFTER the subcommand, so it is ArgString(1).
	// Reading ArgString(0) took the subcommand slot — always the literal
	// "ISMASTERDOWN" — so the lookup never matched a real master and the command
	// reported every master as up. The ArgCount guard above already assumes the
	// Redis shape <name> <epoch>.
	name := ctx.ArgString(1)
	master, ok := GetSentinel().GetMaster(name)
	if !ok {
		return ctx.WriteArray([]*resp.Value{
			resp.IntegerValue(0),
			resp.NullBulkString(),
		})
	}

	isDown := 0
	if master.State == sentinel.MasterStateSDown || master.State == sentinel.MasterStateODown {
		isDown = 1
	}

	return ctx.WriteArray([]*resp.Value{
		resp.IntegerValue(int64(isDown)),
		resp.BulkString("sentinel-1"),
	})
}

func RegisterSentinelCommands(router *Router) {
	router.Register(&CommandDef{Name: "SENTINEL", Handler: cmdSENTINEL})
}

// StartSentinel builds the Sentinel if needed and starts its monitor and
// gossip loops.
func StartSentinel() error {
	return EnsureSentinel().Start()
}

func StopSentinel() {
	if s := GetSentinel(); s != nil {
		s.Stop()
	}
}

func init() {
	_ = time.Second
}
