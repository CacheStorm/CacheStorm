package command

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/cluster"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// CLUSTER SLOT-STATS: how many keys each hash slot holds, their memory, and
// what the commands on them cost. The key count is always known; the rest is
// counted only while cluster-slot-stats-enabled asks for it, since every
// command with a key then pays for the counting.

// slotStatsFlags is cluster-slot-stats-enabled, the slotStats bits.
var slotStatsFlags atomic.Int32

// slotMetric is one figure of a slot.
type slotMetric struct {
	name string
	flag int32 // what has to be enabled for it, 0 for nothing
	of   func(db *store.Store, u cluster.SlotUsage, slot int) int64
}

// slotMetrics are in the order the replies list them.
var slotMetrics = []slotMetric{
	{"key-count", 0, func(db *store.Store, _ cluster.SlotUsage, slot int) int64 { return int64(db.CountKeysInSlot(slot)) }},
	{"memory-bytes", slotStatsMem, func(db *store.Store, _ cluster.SlotUsage, slot int) int64 { return db.SlotMemory(slot) }},
	{"cpu-usec", slotStatsCPU, func(_ *store.Store, u cluster.SlotUsage, _ int) int64 { return int64(u.CPUUsec) }},
	{"network-bytes-in", slotStatsNet, func(_ *store.Store, u cluster.SlotUsage, _ int) int64 { return int64(u.BytesIn) }},
	{"network-bytes-out", slotStatsNet, func(_ *store.Store, u cluster.SlotUsage, _ int) int64 { return int64(u.BytesOut) }},
}

//nolint:staticcheck // the texts clients know
var (
	errSlotMetric       = errors.New("ERR Unrecognized sort metric for ORDERBY.")
	errSlotLimit        = errors.New("ERR Limit has to lie in between 1 and 16384 (maximum number of slots).")
	errSlotFilterTwice  = errors.New("ERR Multiple filters of the same type are disallowed.")
	errSlotStatsUnknown = errors.New("ERR unknown subcommand or wrong number of arguments for 'SLOT-STATS'. Try CLUSTER HELP.")
)

// slotFigures are the figures of one slot, one for each metric asked for.
type slotFigures struct {
	slot   int
	values []int64
}

// clusterSlotStats is CLUSTER SLOT-STATS SLOTSRANGE start end, or ORDERBY
// metric [LIMIT count] [ASC | DESC]. Both speak of the slots this node or
// its master serves.
func clusterSlotStats(ctx *Context, c *cluster.Cluster, args [][]byte) error {
	words := namesOf(args)
	flags := slotStatsFlags.Load()
	metrics := slices.DeleteFunc(slices.Clone(slotMetrics), func(m slotMetric) bool { return m.flag != 0 && flags&m.flag == 0 })
	// read gathers the figures of the slots from first to last.
	read := func(first, last int) []slotFigures {
		db := clusterDB(ctx)
		if flags&slotStatsMem != 0 {
			db.SyncSlotMemory()
		}
		var out []slotFigures
		for _, slot := range c.ShardSlots() {
			if slot < first || slot > last {
				continue
			}
			f := slotFigures{slot, make([]int64, len(metrics))}
			usage := c.SlotUsageOf(slot)
			for i, m := range metrics {
				f.values[i] = m.of(db, usage, slot)
			}
			out = append(out, f)
		}
		return out
	}

	var rows []slotFigures
	switch {
	case len(words) == 3 && strings.EqualFold(words[0], "SLOTSRANGE"):
		first, err := parseSlotArg(words[1])
		if err != nil {
			return ctx.WriteError(err)
		}
		last, err := parseSlotArg(words[2])
		if err != nil {
			return ctx.WriteError(err)
		}
		if first > last {
			return ctx.WriteError(fmt.Errorf("ERR Start slot number %d is greater than end slot number %d", first, last))
		}
		rows = read(first, last)
	case len(words) >= 2 && strings.EqualFold(words[0], "ORDERBY"):
		by := slices.IndexFunc(metrics, func(m slotMetric) bool { return strings.EqualFold(m.name, words[1]) })
		if by < 0 {
			return ctx.WriteError(errSlotMetric)
		}
		limit, ascending, err := readSlotOrder(words[2:])
		if err != nil {
			return ctx.WriteError(err)
		}
		rows = read(0, cluster.Slots-1)
		slices.SortStableFunc(rows, func(a, b slotFigures) int {
			if ascending {
				return cmp.Compare(a.values[by], b.values[by])
			}
			return cmp.Compare(b.values[by], a.values[by])
		})
		rows = rows[:min(limit, len(rows))]
	default:
		return ctx.WriteError(errSlotStatsUnknown)
	}

	reply := make([]*resp.Value, len(rows))
	for i, row := range rows {
		pairs := make([]*resp.Value, 0, 2*len(metrics))
		for j, m := range metrics {
			pairs = append(pairs, resp.BulkString(m.name), resp.IntegerValue(row.values[j]))
		}
		reply[i] = resp.ArrayValue([]*resp.Value{resp.IntegerValue(int64(row.slot)), resp.PairsValue(pairs)})
	}
	return ctx.WriteArray(reply)
}

// readSlotOrder reads [LIMIT count] [ASC | DESC], in either order.
func readSlotOrder(words []string) (limit int, ascending bool, err error) {
	ordered := false
	for len(words) > 0 {
		switch word := strings.ToUpper(words[0]); {
		case word == "ASC" || word == "DESC":
			if ordered {
				return 0, false, errSlotFilterTwice
			}
			ordered, ascending = true, word == "ASC"
			words = words[1:]
		case word == "LIMIT" && len(words) > 1:
			if limit != 0 {
				return 0, false, errSlotFilterTwice
			}
			n, ok := parseRedisInt([]byte(words[1]))
			if !ok || n < 1 || n > cluster.Slots {
				return 0, false, errSlotLimit
			}
			limit = int(n)
			words = words[2:]
		default:
			return 0, false, ErrSyntaxError
		}
	}
	if limit == 0 {
		limit = cluster.Slots
	}
	return limit, ascending, nil
}

// RecordSlotUsage counts the command the connection just served, which was
// sent under a name of nameLen bytes and answered with replyBytes, towards
// the slot of its keys. A command that was queued or redirected counts with
// its request alone, and an EXEC with the request of its MULTI too.
func (ctx *Context) RecordSlotUsage(nameLen, replyBytes int) {
	flags := slotStatsFlags.Load()
	if flags&(slotStatsCPU|slotStatsNet) == 0 || ctx.FromMaster || ctx.Replaying {
		return
	}
	slot, c := ctx.commandSlot()-1, ctx.clusterState()
	if slot < 0 || c == nil {
		return
	}
	ran := !ctx.EndTime.IsZero()
	var cpu, in, out uint64
	if flags&slotStatsCPU != 0 && ran {
		cpu = uint64(max(ctx.EndTime.Sub(ctx.StartTime)-ctx.waited, 0).Microseconds())
	}
	if flags&slotStatsNet != 0 {
		in = requestBytes(nameLen, ctx.Args)
		if ctx.Command == "EXEC" {
			in += requestBytes(len("MULTI"), nil)
		}
		if ran {
			out = uint64(max(replyBytes, 0)) + ctx.ClusterConn.extraOut
		}
	}
	c.AddSlotUsage(slot, cpu, in, out)
}

// AddSlotBytesOut counts n bytes that the running command makes this node
// send beside its reply: to the replicas, or to the subscribers of SPUBLISH.
func (ctx *Context) AddSlotBytesOut(n int64) {
	if ctx.ClusterConn != nil && n > 0 {
		ctx.ClusterConn.extraOut += uint64(n)
	}
}

// requestBytes is the size of a command sent as an array of bulk strings,
// its name nameLen bytes long.
func requestBytes(nameLen int, args [][]byte) uint64 {
	header := func(n int) int { return len(i64(int64(n))) + len("*\r\n") }
	bulk := func(n int) int { return header(n) + n + len("\r\n") }
	total := header(len(args)+1) + bulk(nameLen)
	for _, a := range args {
		total += bulk(len(a))
	}
	return uint64(total)
}
