package command

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func RegisterMonitoringCommands(router *Router) {
	router.Register(&CommandDef{Name: "METRICS.GET", Handler: cmdMETRICSGET})
	router.Register(&CommandDef{Name: "METRICS.RESET", Handler: cmdMETRICSRESET})
	router.Register(&CommandDef{Name: "METRICS.CMD", Handler: cmdMETRICSCMD})

	router.Register(&CommandDef{Name: "SLOWLOG.GET", Handler: cmdSLOWLOGGET})
	router.Register(&CommandDef{Name: "SLOWLOG.LEN", Handler: cmdSLOWLOGLEN})
	router.Register(&CommandDef{Name: "SLOWLOG.RESET", Handler: cmdSLOWLOGRESET})
	router.Register(&CommandDef{Name: "SLOWLOG.CONFIG", Handler: cmdSLOWLOGCONFIG})

	router.Register(&CommandDef{Name: "STATS.KEYSPACE", Handler: cmdSTATSKEYSPACE})
	router.Register(&CommandDef{Name: "STATS.MEMORY", Handler: cmdSTATSMEMORY})
	router.Register(&CommandDef{Name: "STATS.CPU", Handler: cmdSTATSCPU})
	router.Register(&CommandDef{Name: "STATS.CLIENTS", Handler: cmdSTATSCLIENTS})
	router.Register(&CommandDef{Name: "STATS.ALL", Handler: cmdSTATSALL})

	router.Register(&CommandDef{Name: "HEALTH.CHECK", Handler: cmdHEALTHCHECK})
	router.Register(&CommandDef{Name: "HEALTH.LIVENESS", Handler: cmdHEALTHLIVENESS})
	router.Register(&CommandDef{Name: "HEALTH.READINESS", Handler: cmdHEALTHREADINESS})
}

func cmdMETRICSGET(ctx *Context) error {
	snapshot := store.GlobalMetrics.Snapshot()

	results := make([]*resp.Value, 0)
	for k, v := range snapshot {
		if k == "command_stats" {
			continue
		}
		results = append(results, resp.BulkString(k))
		switch val := v.(type) {
		case int64:
			results = append(results, resp.IntegerValue(val))
		case float64:
			results = append(results, resp.BulkString(fmt.Sprintf("%.2f", val)))
		default:
			results = append(results, resp.BulkString(fmt.Sprintf("%v", val)))
		}
	}

	return ctx.WriteArray(results)
}

func cmdMETRICSRESET(ctx *Context) error {
	store.GlobalMetrics.Reset()
	return ctx.WriteOK()
}

func cmdMETRICSCMD(ctx *Context) error {
	if ctx.ArgCount() < 1 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	cmd := strings.ToUpper(ctx.ArgString(0))
	stats := store.GlobalMetrics.GetCommandStats(cmd)
	if stats == nil {
		return ctx.WriteNull()
	}

	latency, _ := stats["latency"].(map[string]interface{})
	count, _ := stats["count"].(int64)
	avgNs, _ := latency["avg"].(int64)
	minNs, _ := latency["min"].(int64)
	maxNs, _ := latency["max"].(int64)

	results := []*resp.Value{
		resp.BulkString("count"),
		resp.IntegerValue(count),
		resp.BulkString("avg_ns"),
		resp.IntegerValue(avgNs),
		resp.BulkString("min_ns"),
		resp.IntegerValue(minNs),
		resp.BulkString("max_ns"),
		resp.IntegerValue(maxNs),
	}

	return ctx.WriteArray(results)
}

func cmdSLOWLOGGET(ctx *Context) error {
	n := 10
	if ctx.ArgCount() >= 1 {
		n = int(parseInt64(ctx.ArgString(0)))
	}

	entries := store.GlobalSlowLog.Get(n)

	results := make([]*resp.Value, len(entries))
	for i := range entries {
		entry := &entries[i]
		args := make([]*resp.Value, len(entry.Args))
		for j, arg := range entry.Args {
			args[j] = resp.BulkString(string(arg))
		}

		results[i] = resp.ArrayValue([]*resp.Value{
			resp.IntegerValue(entry.ID),
			resp.IntegerValue(entry.Timestamp.Unix()),
			resp.IntegerValue(entry.Duration.Microseconds()),
			resp.ArrayValue(append([]*resp.Value{resp.BulkString(entry.Command)}, args...)),
			resp.BulkString(entry.ClientIP),
			resp.BulkString(""),
		})
	}

	return ctx.WriteArray(results)
}

func cmdSLOWLOGLEN(ctx *Context) error {
	return ctx.WriteInteger(int64(store.GlobalSlowLog.Len()))
}

func cmdSLOWLOGRESET(ctx *Context) error {
	store.GlobalSlowLog.Clear()
	return ctx.WriteOK()
}

func cmdSLOWLOGCONFIG(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ErrWrongArgCount)
	}

	setting := strings.ToUpper(ctx.ArgString(0))
	value := ctx.ArgString(1)

	switch setting {
	case "THRESHOLD":
		ms := parseInt64(value)
		store.GlobalSlowLog.SetThreshold(time.Duration(ms) * time.Millisecond)
		return ctx.WriteOK()
	case "MAXLEN":
		// Go through SetMaxSize rather than assigning the field: AddIfSlow reads
		// MaxSize under sl.mu inside addLocked on every recorded command, so a
		// bare write here races that read. SetMaxSize locks and also trims
		// immediately so the new cap takes effect at once -- the same treatment
		// CONFIG SET slowlog-max-len already gets.
		store.GlobalSlowLog.SetMaxSize(int(parseInt64(value)))
		return ctx.WriteOK()
	default:
		return ctx.WriteError(fmt.Errorf("ERR unknown slowlog setting"))
	}
}

func cmdSTATSKEYSPACE(ctx *Context) error {
	typeCounts := make(map[store.DataType]int64)
	var totalKeys, expires, ttlSumMs int64
	ctx.Store.AppendLiveKeys(nil, func(_ string, entry *store.Entry) bool {
		totalKeys++
		typeCounts[entry.Value().Type()]++
		if ttl := entry.TTL(); ttl > 0 {
			expires++
			ttlSumMs += ttl.Milliseconds()
		}
		return false
	})
	var avgTTL int64
	if expires > 0 {
		avgTTL = ttlSumMs / expires
	}

	return ctx.WriteArray([]*resp.Value{
		resp.BulkString("total_keys"),
		resp.IntegerValue(totalKeys),
		resp.BulkString("string_keys"),
		resp.IntegerValue(typeCounts[store.DataTypeString]),
		resp.BulkString("hash_keys"),
		resp.IntegerValue(typeCounts[store.DataTypeHash]),
		resp.BulkString("list_keys"),
		resp.IntegerValue(typeCounts[store.DataTypeList]),
		resp.BulkString("set_keys"),
		resp.IntegerValue(typeCounts[store.DataTypeSet]),
		resp.BulkString("zset_keys"),
		resp.IntegerValue(typeCounts[store.DataTypeSortedSet]),
		resp.BulkString("stream_keys"),
		resp.IntegerValue(typeCounts[store.DataTypeStream]),
		resp.BulkString("expires"),
		resp.IntegerValue(expires),
		resp.BulkString("avg_ttl"),
		resp.IntegerValue(avgTTL),
	})
}

func cmdSTATSMEMORY(ctx *Context) error {
	usedMemory := ctx.Store.MemUsage()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fig := readMemoryFigures(ctx, usedMemory, readGoMemory())

	return ctx.WriteArray([]*resp.Value{
		resp.BulkString("used_memory"),
		resp.IntegerValue(usedMemory),
		resp.BulkString("used_memory_human"),
		resp.BulkString(formatBytes(usedMemory)),
		resp.BulkString("peak_memory"),
		resp.IntegerValue(fig.peak),
		resp.BulkString("used_memory_rss"),
		resp.IntegerValue(fig.rss),
		resp.BulkString("total_allocated"),
		resp.IntegerValue(int64(ms.TotalAlloc)),
		resp.BulkString("fragmentation_ratio"),
		resp.BulkString(strconv.FormatFloat(fig.fragmentation(), 'f', 2, 64)),
	})
}

func cmdSTATSCPU(ctx *Context) error {
	sys, user := processCPU()
	return ctx.WriteArray([]*resp.Value{
		resp.BulkString("used_cpu_sys"),
		resp.BulkString(strconv.FormatFloat(sys, 'f', 2, 64)),
		resp.BulkString("used_cpu_user"),
		resp.BulkString(strconv.FormatFloat(user, 'f', 2, 64)),
	})
}

// connectedClients is the server's live client count, as INFO reports it.
func connectedClients(ctx *Context) int64 {
	if r := ctx.dispatcher(); r != nil {
		r.mu.RLock()
		fn := r.serverStatus
		r.mu.RUnlock()
		if fn != nil {
			return fn().ConnectedClients
		}
	}
	return store.GlobalMetrics.ActiveConnections.Load()
}

func cmdSTATSCLIENTS(ctx *Context) error {
	return ctx.WriteArray([]*resp.Value{
		resp.BulkString("connected_clients"),
		resp.IntegerValue(connectedClients(ctx)),
		resp.BulkString("total_connections"),
		resp.IntegerValue(store.GlobalMetrics.TotalConnections.Load()),
	})
}

func cmdSTATSALL(ctx *Context) error {
	metrics := store.GlobalMetrics.Snapshot()
	totalKeys := ctx.Store.KeyCount()
	usedMemory := ctx.Store.MemUsage()

	results := []*resp.Value{
		resp.BulkString("uptime_seconds"),
		resp.IntegerValue(mapInt64(metrics, "uptime_seconds")),
		resp.BulkString("total_connections"),
		resp.IntegerValue(mapInt64(metrics, "total_connections")),
		resp.BulkString("active_connections"),
		resp.IntegerValue(mapInt64(metrics, "active_connections")),
		resp.BulkString("total_commands"),
		resp.IntegerValue(mapInt64(metrics, "total_commands")),
		resp.BulkString("total_reads"),
		resp.IntegerValue(mapInt64(metrics, "total_reads")),
		resp.BulkString("total_writes"),
		resp.IntegerValue(mapInt64(metrics, "total_writes")),
		resp.BulkString("total_hits"),
		resp.IntegerValue(mapInt64(metrics, "total_hits")),
		resp.BulkString("total_misses"),
		resp.IntegerValue(mapInt64(metrics, "total_misses")),
		resp.BulkString("hit_rate"),
		resp.BulkString(fmt.Sprintf("%.2f", metrics["hit_rate"])),
		resp.BulkString("total_keys"),
		resp.IntegerValue(totalKeys),
		resp.BulkString("used_memory"),
		resp.IntegerValue(usedMemory),
		resp.BulkString("used_memory_human"),
		resp.BulkString(formatBytes(usedMemory)),
		resp.BulkString("bytes_in"),
		resp.IntegerValue(mapInt64(metrics, "bytes_in")),
		resp.BulkString("bytes_out"),
		resp.IntegerValue(mapInt64(metrics, "bytes_out")),
		resp.BulkString("total_errors"),
		resp.IntegerValue(mapInt64(metrics, "total_errors")),
		resp.BulkString("total_evictions"),
		resp.IntegerValue(store.GlobalMetrics.TotalEvictions.Load()),
		resp.BulkString("total_expirations"),
		resp.IntegerValue(store.GlobalMetrics.TotalExpirations.Load()),
	}

	return ctx.WriteArray(results)
}

func cmdHEALTHCHECK(ctx *Context) error {
	return ctx.WriteArray([]*resp.Value{
		resp.BulkString("status"),
		resp.BulkString("ok"),
		resp.BulkString("timestamp"),
		resp.BulkString(time.Now().UTC().Format(time.RFC3339)),
		resp.BulkString("uptime_seconds"),
		resp.IntegerValue(int64(store.GlobalMetrics.Uptime().Seconds())),
	})
}

func cmdHEALTHLIVENESS(ctx *Context) error {
	return ctx.WriteSimpleString("OK")
}

func cmdHEALTHREADINESS(ctx *Context) error {
	if ctx.Store == nil {
		return ctx.WriteError(fmt.Errorf("NOTREADY no data store"))
	}
	if reason := replicaNotReadyReason(ctx); reason != "" {
		return ctx.WriteError(fmt.Errorf("NOTREADY %s", reason))
	}
	return ctx.WriteSimpleString("OK")
}

func replicaNotReadyReason(ctx *Context) string {
	if ctx.router == nil {
		return ""
	}
	fn := ctx.router.replicationInfo()
	if fn == nil {
		return ""
	}
	for _, line := range strings.Split(fn(), "\r\n") {
		switch strings.TrimSpace(line) {
		case "master_link_status:down":
			return "master link is down"
		case "master_sync_in_progress:1":
			return "sync with master in progress"
		}
	}
	return ""
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for n := n / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
