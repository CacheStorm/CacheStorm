package command

import (
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// subcommandSyntax lists the subcommands of the container commands with their
// arguments, for their HELP.
var subcommandSyntax = map[string][]string{
	"acl": {
		"CAT [category]", "DELUSER username [username ...]", "DRYRUN username command [arg ...]", "GENPASS [bits]",
		"GETUSER username", "LIST", "LOAD", "LOG [count | RESET]", "SAVE", "SETUSER username [rule ...]", "USERS", "WHOAMI",
	},
	"backup": {"ABORT", "CLEANUP", "LIST", "SEAL", "START", "STATUS"},
	"client": {
		"CACHING YES|NO", "GETNAME", "GETREDIR", "ID", "INFO", "KILL ip:port | filter value [filter value ...]",
		"LIST [filter value ...]", "NO-EVICT ON|OFF", "NO-TOUCH ON|OFF", "PAUSE milliseconds [WRITE|ALL]", "REPLY ON|OFF|SKIP",
		"SETINFO LIB-NAME name | LIB-VER version", "SETNAME name",
		"TRACKING ON|OFF [REDIRECT client-id] [PREFIX prefix ...] [BCAST] [OPTIN] [OPTOUT] [NOLOOP]", "TRACKINGINFO",
		"UNBLOCK client-id [TIMEOUT|ERROR]", "UNPAUSE",
	},
	"cluster": {
		"ADDSLOTS slot [slot ...]", "ADDSLOTSRANGE first last [first last ...]", "BUMPEPOCH", "COUNT-FAILURE-REPORTS node-id",
		"COUNTKEYSINSLOT slot", "DELSLOTS slot [slot ...]", "DELSLOTSRANGE first last [first last ...]",
		"FAILOVER [FORCE|TAKEOVER]", "FLUSHSLOTS", "FORGET node-id", "GETKEYSINSLOT slot count", "INFO", "KEYSLOT key", "LINKS",
		"MEET ip port [bus-port]", "MIGRATION IMPORT|STATUS|CANCEL ...", "MYID", "MYSHARDID", "NODES", "REPLICAS node-id",
		"REPLICATE node-id", "RESET [HARD|SOFT]", "SAVECONFIG", "SET-CONFIG-EPOCH epoch",
		"SETSLOT slot IMPORTING node-id | MIGRATING node-id | NODE node-id | STABLE", "SHARDS",
		"SLOT-STATS SLOTSRANGE first last | ORDERBY metric [LIMIT count] [ASC|DESC]", "SLOTS",
	},
	"command": {
		"COUNT", "DOCS [name ...]", "GETKEYS command [arg ...]", "GETKEYSANDFLAGS command [arg ...]", "INFO [name ...]",
		"LIST [FILTERBY MODULE name | ACLCAT category | PATTERN pattern]",
	},
	"config": {"GET pattern [pattern ...]", "RESETSTAT", "REWRITE", "SET name value [name value ...]"},
	"debug": {
		"COLD-AFTER seconds|-1", "DIGEST", "DIGEST-VALUE key [key ...]", "ERROR text", "LOG text", "OBJECT key", "POPULATE count [prefix] [size]",
		"PROTOCOL string|integer|double|bignum|null|array|set|map|attrib|push|verbatim|true|false", "SET-ACTIVE-EXPIRE 0|1",
		"SLEEP seconds", "STRUCTSIZE",
	},
	"function": {
		"DELETE library", "DUMP", "FLUSH [ASYNC|SYNC]", "KILL", "LIST [LIBRARYNAME pattern] [WITHCODE]", "LOAD [REPLACE] code",
		"RESTORE dump [FLUSH|APPEND|REPLACE]", "STATS",
	},
	"hotkeys": {
		"GET", "RESET", "START METRICS count [CPU] [NET] [COUNT count] [DURATION seconds] [SAMPLE ratio] [SLOTS count slot ...]", "STOP",
	},
	"latency": {"DOCTOR", "GRAPH event", "HISTOGRAM [command ...]", "HISTORY event", "LATEST", "RESET [event ...]"},
	"memory":  {"DOCTOR", "MALLOC-STATS", "PURGE", "STATS", "USAGE key [SAMPLES count]"},
	"module":  {"LIST", "LOAD path [arg ...]", "LOADEX path [CONFIG name value ...] [ARGS arg ...]", "UNLOAD name"},
	"object":  {"ENCODING key", "FREQ key", "IDLETIME key", "REFCOUNT key"},
	"pubsub":  {"CHANNELS [pattern]", "NUMPAT", "NUMSUB [channel ...]", "SHARDCHANNELS [pattern]", "SHARDNUMSUB [channel ...]"},
	"script":  {"DEBUG YES|SYNC|NO", "EXISTS sha1 [sha1 ...]", "FLUSH [ASYNC|SYNC]", "KILL", "LOAD script"},
	"slowlog": {"GET [count]", "LEN", "RESET"},
	"xgroup": {
		"CREATE key group id|$ [MKSTREAM] [ENTRIESREAD count]", "CREATECONSUMER key group consumer", "DELCONSUMER key group consumer",
		"DESTROY key group", "SETID key group id|$ [ENTRIESREAD count]",
	},
	"xinfo": {"CONSUMERS key group", "GROUPS key", "STREAM key [FULL [COUNT count]]"},
}

// helpReply is the HELP of a container command: a line for each subcommand
// and, set in below it, what that does.
func helpReply(container string) []*resp.Value {
	name := strings.ToUpper(container)
	lines := []*resp.Value{resp.SimpleString(name + " subcommands:")}
	add := func(syntax, summary string) {
		lines = append(lines, resp.SimpleString(syntax), resp.SimpleString("    "+summary))
	}
	for _, syntax := range subcommandSyntax[container] {
		sub, _, _ := strings.Cut(syntax, " ")
		add(syntax, commandSummary(container+"|"+strings.ToLower(sub)))
	}
	add("HELP", commandSummary(container+"|help"))
	return lines
}

// commandSummary is the sentence about a command or "container|subcommand", or
// "" when there is none.
func commandSummary(name string) string {
	name = strings.TrimPrefix(strings.ToLower(name), "_")
	if summary, ok := commandSummaries[name]; ok {
		return summary
	}
	if container, ok := strings.CutSuffix(name, "|help"); ok {
		return "Lists the subcommands of " + strings.ToUpper(container) + "."
	}
	return ""
}

// describeCommand is a COMMAND DOCS entry made of the words this server has
// about a command and the facts in the generated tables, with the same done
// to its subcommands.
func describeCommand(name string, facts *resp.Value) *resp.Value {
	if facts == nil {
		return nil
	}
	pairs := make([]*resp.Value, 0, len(facts.Array)+4)
	if summary := commandSummary(name); summary != "" {
		pairs = append(pairs, resp.BulkString("summary"), resp.BulkString(summary))
	}
	for i := 0; i+1 < len(facts.Array); i += 2 {
		key, value := facts.Array[i], facts.Array[i+1]
		if string(key.Bulk) == "subcommands" {
			subs := make([]*resp.Value, 0, len(value.Array))
			for j := 0; j+1 < len(value.Array); j += 2 {
				subs = append(subs, value.Array[j], describeCommand(string(value.Array[j].Bulk), value.Array[j+1]))
			}
			value = resp.PairsValue(subs)
		}
		pairs = append(pairs, key, value)
		if string(key.Bulk) == "deprecated_since" {
			if instead := commandReplacements[strings.ToLower(name)]; instead != "" {
				pairs = append(pairs, resp.BulkString("replaced_by"), resp.BulkString(instead))
			}
		}
	}
	return resp.PairsValue(pairs)
}
