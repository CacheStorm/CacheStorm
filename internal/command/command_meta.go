package command

import (
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// commandMeta is one command or subcommand as Redis describes it in COMMAND
// INFO and COMMAND DOCS (see redis_command_data.go).
type commandMeta struct {
	name     string
	arity    int
	flags    []string
	keySpecs []keySpec
	subs     map[string]*commandMeta
}

// keySpec is a Redis key specification: where the search for keys begins
// (an index or a keyword) and how the keys are found from there (a range or
// a key count).
type keySpec struct {
	flags       []string
	bsType      string
	bsIndex     int
	bsKeyword   string
	bsStartFrom int
	fkType      string
	lastKey     int
	keyStep     int
	limit       int
	keyNumIdx   int
	firstKey    int
}

func (m *commandMeta) hasFlag(flag string) bool {
	for _, f := range m.flags {
		if f == flag {
			return true
		}
	}
	return false
}

func (k *keySpec) hasFlag(flag string) bool {
	for _, f := range k.flags {
		if f == flag {
			return true
		}
	}
	return false
}

var (
	commandMetaOnce  sync.Once
	commandMetaTable map[string]*commandMeta
)

// redisCommandMeta returns the Redis description of the command or
// "container|subcommand" name, lower case, or nil.
func redisCommandMeta(name string) *commandMeta {
	commandMetaOnce.Do(loadCommandMeta)
	return commandMetaTable[strings.ToLower(name)]
}

// lookupRedisCommandMeta finds the command argv names: a
// container command with a further argument resolves to that subcommand, or
// to nil when it has no such subcommand.
func lookupRedisCommandMeta(argv []string) *commandMeta {
	if len(argv) == 0 {
		return nil
	}
	base := redisCommandMeta(argv[0])
	if base == nil || len(argv) == 1 || len(base.subs) == 0 {
		return base
	}
	return base.subs[strings.ToLower(argv[1])]
}

func loadCommandMeta() {
	commandMetaTable = make(map[string]*commandMeta, len(redisCommandInfoRESP3)*2)
	for name, raw := range redisCommandInfoRESP3 {
		info, _ := decodeRESP3(raw)
		m := newCommandMeta(info)
		commandMetaTable[name] = m
		for _, sub := range m.subs {
			commandMetaTable[sub.name] = sub
		}
	}
}

// commandReplies are the replies of COMMAND INFO and COMMAND DOCS for the
// commands and subcommands by their name in lower case.
type commandReplies struct{ info, docs map[string]*resp.Value }

// repliesKept has the replies until the next garbage collection. They are
// megabytes in small pieces that only COMMAND reads, and clients ask for them
// when they connect if at all.
var repliesKept atomic.Pointer[weak.Pointer[commandReplies]]

func describedCommands() *commandReplies {
	if p := repliesKept.Load(); p != nil {
		if r := p.Value(); r != nil {
			return r
		}
	}
	r := &commandReplies{info: map[string]*resp.Value{}, docs: map[string]*resp.Value{}}
	for name, info := range redisCommandInfoRESP3 {
		r.add(name, info, redisCommandDocsRESP3[name])
	}
	for name, d := range redisModuleCommands {
		r.add(name, d.info, d.docs)
	}
	p := weak.Make(r)
	repliesKept.Store(&p)
	return r
}

func (r *commandReplies) add(name, rawInfo, rawDocs string) {
	info, _ := decodeRESP3(rawInfo)
	r.info[name] = info
	if len(info.Array) > 9 {
		for _, sub := range info.Array[9].Array {
			r.info[strings.ToLower(string(sub.Array[0].Bulk))] = sub
		}
	}
	if rawDocs == "" {
		return
	}
	facts, _ := decodeRESP3(rawDocs)
	docs := describeCommand(name, facts)
	r.docs[name] = docs
	if subs := pairsField(docs, "subcommands"); subs != nil {
		for i := 0; i+1 < len(subs.Array); i += 2 {
			r.docs[strings.ToLower(string(subs.Array[i].Bulk))] = subs.Array[i+1]
		}
	}
}

// info is the command's entry in COMMAND INFO.
func (m *commandMeta) info() *resp.Value { return describedCommands().info[strings.ToLower(m.name)] }

// docs is the command's entry in COMMAND DOCS, or nil.
func (m *commandMeta) docs() *resp.Value { return describedCommands().docs[strings.ToLower(m.name)] }

func newCommandMeta(info *resp.Value) *commandMeta {
	a := info.Array
	m := &commandMeta{name: string(a[0].Bulk), arity: int(a[1].Int)}
	for _, f := range a[2].Array {
		m.flags = append(m.flags, f.Str)
	}
	for _, s := range a[8].Array {
		m.keySpecs = append(m.keySpecs, parseKeySpec(s))
	}
	if len(a[9].Array) > 0 {
		m.subs = make(map[string]*commandMeta, len(a[9].Array))
		for _, s := range a[9].Array {
			sub := newCommandMeta(s)
			_, short, _ := strings.Cut(sub.name, "|")
			m.subs[strings.ToLower(short)] = sub
		}
	}
	return m
}

// pairsField returns the value of key in an ordered RESP3 map.
func pairsField(v *resp.Value, key string) *resp.Value {
	if v == nil || v.Type != resp.TypeMap {
		return nil
	}
	for i := 0; i+1 < len(v.Array); i += 2 {
		k := v.Array[i]
		if string(k.Bulk) == key || k.Str == key {
			return v.Array[i+1]
		}
	}
	return nil
}

func pairsInt(v *resp.Value, key string) int {
	if f := pairsField(v, key); f != nil {
		return int(f.Int)
	}
	return 0
}

func pairsString(v *resp.Value, key string) string {
	if f := pairsField(v, key); f != nil {
		if f.Type == resp.TypeSimpleString {
			return f.Str
		}
		return string(f.Bulk)
	}
	return ""
}

func parseKeySpec(v *resp.Value) keySpec {
	var k keySpec
	if fl := pairsField(v, "flags"); fl != nil {
		for _, f := range fl.Array {
			k.flags = append(k.flags, f.Str)
		}
	}
	bs := pairsField(v, "begin_search")
	k.bsType = pairsString(bs, "type")
	bsSpec := pairsField(bs, "spec")
	switch k.bsType {
	case "index":
		k.bsIndex = pairsInt(bsSpec, "index")
	case "keyword":
		k.bsKeyword = pairsString(bsSpec, "keyword")
		k.bsStartFrom = pairsInt(bsSpec, "startfrom")
	}
	fk := pairsField(v, "find_keys")
	k.fkType = pairsString(fk, "type")
	fkSpec := pairsField(fk, "spec")
	switch k.fkType {
	case "range":
		k.lastKey = pairsInt(fkSpec, "lastkey")
		k.keyStep = pairsInt(fkSpec, "keystep")
		k.limit = pairsInt(fkSpec, "limit")
	case "keynum":
		k.keyNumIdx = pairsInt(fkSpec, "keynumidx")
		k.firstKey = pairsInt(fkSpec, "firstkey")
		k.keyStep = pairsInt(fkSpec, "keystep")
	}
	return k
}

// decodeRESP3 decodes the RESP3 value at the start of s: maps keep their
// order (resp.PairsValue) and sets stay sets, so a RESP2 client gets the flat
// arrays Redis sends it.
func decodeRESP3(s string) (*resp.Value, string) {
	end := strings.Index(s, "\r\n")
	if end < 1 {
		return resp.NullValue(), ""
	}
	kind, body, rest := s[0], s[1:end], s[end+2:]
	switch kind {
	case '+':
		return resp.SimpleString(body), rest
	case '-':
		return resp.ErrorValue(body), rest
	case ':':
		n, err := strconv.ParseInt(body, 10, 64)
		if err != nil {
			return resp.NullValue(), rest
		}
		return resp.IntegerValue(n), rest
	case '_':
		return resp.NullValue(), rest
	case '$':
		n, err := strconv.Atoi(body)
		if err != nil || n < 0 || n+2 > len(rest) {
			return resp.NullBulkString(), rest
		}
		return resp.BulkString(rest[:n]), rest[n+2:]
	case '*', '~', '%':
		n, err := strconv.Atoi(body)
		if err != nil || n < 0 {
			return resp.NullValue(), rest
		}
		if kind == '%' {
			n *= 2
		}
		items := make([]*resp.Value, 0, n)
		for i := 0; i < n; i++ {
			var it *resp.Value
			it, rest = decodeRESP3(rest)
			items = append(items, it)
		}
		switch kind {
		case '~':
			return resp.SetValue(items), rest
		case '%':
			return resp.PairsValue(items), rest
		}
		return resp.ArrayValue(items), rest
	}
	return resp.NullValue(), rest
}
