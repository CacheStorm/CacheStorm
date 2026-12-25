//go:build compat

package compat

import "strings"

const (
	SevCritical = 1
	SevCommon   = 2
	SevEdge     = 3
)

var sevTitle = map[int]string{
	SevCritical: "Severity 1: data loss, isolation/atomicity break, hang, or feature completely non-functional",
	SevCommon:   "Severity 2: wrong reply for common usage",
	SevEdge:     "Severity 3: edge cases and error-text differences",
	0:           "Unclassified (new failure, needs triage)",
}

type Verdict struct {
	Sev   int
	Class string
	Note  string
}

const (
	bug    = "bug"
	intent = "intentional difference"
	noise  = "harness noise"
)

var verdicts = map[string]Verdict{
	"restore/overflow-relative-ttl":       {SevEdge, intent, "relative TTL overflow is rejected before mutation; Redis 7.4.11 acknowledges it, logs a negative ABSTTL and loses the key on AOF restart (reproduced in the restore/dump production-readiness round)"},
	"lua/redis-call-errors":               {SevEdge, intent, "compile errors carry gopher-lua's parser message (\"near 'error': parse error\") instead of Lua 5.1's"},
	"acl/dryrun-cat-whoami":               {SevEdge, intent, "ACL CAT also lists Redis 8.12's array category and the module categories (@bloom ... @json) of Redis 8, whose array type and bundled modules CacheStorm implements; Redis 7.4 has neither"},
	"admin/container-subcommand-errors":   {SevEdge, intent, "SLOWLOG HELP describes Redis 8.10's entries, which end with the argument count and the CPU time; Redis 7.4's end with the client name"},
	"command/count-and-list-filters":      {SevEdge, intent, "COMMAND LIST also lists XACKDEL (and COMMAND COUNT counts it, with XDELEX, DELEX, DIGEST, MSETEX, INCREX, LMOVEM, BLMOVEM, SUNIONCARD, SDIFFCARD, XNACK, XCFGSET, XIDMPRECORD, HIMPORT, BACKUP, TRIMSLOTS, the 18 AR* array commands, ZMOVE, BZMOVE, ZMOVEMEMBER, BLESS, BITRANGEINTARRAY, SADDEX, SEXPIRE, SPEXPIRE, SEXPIREAT, SPEXPIREAT, STTL, SPTTL, SEXPIRETIME, SPEXPIRETIME and SPERSIST), commands of Redis 8.2 to 8.12 CacheStorm implements; Redis 7.4 does not have them"},
	"keyspace-events/set-expired-instant": {SevEdge, intent, "SET with an EXAT/PXAT already past follows Redis 8.8: it stores nothing and announces nothing for a missing key (\"del\" for one that was there); Redis 7.4 announces set, expire and expired"},
	"keyspace-events/config-flags":        {SevEdge, intent, "notify-keyspace-events has Redis 8.8's array class 'a', so \"g$lshzxetd\" no longer covers every class and CONFIG GET lists the letters instead of A, as Redis 8.8 does"},
	"hash-ttl/numfields-errors":           {SevEdge, intent, "HEXPIRE takes the condition and the FIELDS block in any order as Redis 8.12 does, so a wrong count gets 8.12's errors (Parameter `numFields` should be greater than 0, wrong number of arguments, unknown argument) instead of Redis 7.4's"},
	"hash-ttl/fields-keyword-errors":      {SevEdge, intent, "HEXPIRE takes the condition and the FIELDS block in any order as Redis 8.12 does, so an unknown word or a second condition gets 8.12's errors instead of Redis 7.4's"},
	"command/getkeys-forms":               {SevEdge, intent, "COMMAND DOCS SET lists the IFEQ, IFNE, IFDEQ and IFDNE conditions and the 8.4.0 history entry Redis 8.4 added, which CacheStorm implements; Redis 7.4 does not have them"},
	"streams/xinfo-lag":                   {SevEdge, intent, "XGROUP CREATE ... ENTRIESREAD lowers a count above the stream's entries-added to it, as Redis 8 does (gy reads 3, not 10); Redis 7.4 keeps it, and Redis 8 refuses to load a stream that does"},
}

var arityAccepts = map[string]string{}

func verdictFor(name string) Verdict {
	if v, ok := verdicts[name]; ok {
		return v
	}
	if strings.HasPrefix(name, "arity/") {
		if n, ok := arityAccepts[name]; ok {
			return Verdict{SevEdge, bug, n}
		}
		return Verdict{SevEdge, bug, "arity error is 'ERR wrong number of arguments' without \"for '<cmd>' command\""}
	}
	return Verdict{}
}
