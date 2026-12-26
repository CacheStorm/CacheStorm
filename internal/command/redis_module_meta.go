package command

import (
	"strings"
	"sync"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// The commands of the modules Redis 8 bundles are described as Redis 8.12
// describes them (redis_module_commands.go): their names (FT.* in capitals,
// the others in lower case), arity, flags and ACL categories such as
// @search and @json. Only COMMAND and ACL read these: which keys a
// command touches comes from CacheStorm's own tables, what it does to them
// from the key specifications here.

type moduleCommandData struct {
	module string
	info   string
	docs   string
}

type moduleCommandMeta struct {
	info       *resp.Value
	docs       *resp.Value
	name       string
	module     string
	categories []string
	keySpecs   []keySpec
}

var (
	moduleMetaOnce  sync.Once
	moduleMetaTable map[string]*moduleCommandMeta
)

// moduleCommand returns the Redis 8.12 description of a module command, or
// nil.
func moduleCommand(name string) *moduleCommandMeta {
	moduleMetaOnce.Do(func() {
		moduleMetaTable = make(map[string]*moduleCommandMeta, len(redisModuleCommands))
		for key, d := range redisModuleCommands {
			info, _ := decodeRESP3(d.info)
			docs, _ := decodeRESP3(d.docs)
			if info == nil || len(info.Array) < 7 {
				continue
			}
			m := &moduleCommandMeta{info: info, docs: describeCommand(key, docs), name: string(info.Array[0].Bulk), module: d.module}
			for _, c := range info.Array[6].Array {
				m.categories = append(m.categories, strings.TrimPrefix(c.Str, "@"))
			}
			if len(info.Array) > 8 {
				for _, s := range info.Array[8].Array {
					m.keySpecs = append(m.keySpecs, parseKeySpec(s))
				}
			}
			moduleMetaTable[key] = m
		}
	})
	return moduleMetaTable[strings.ToLower(name)]
}

// moduleSubcommand describes a module command's subcommand
// ("FT.CONFIG|GET") as COMMAND INFO and COMMAND DOCS give it, or is nil.
func moduleSubcommand(base, sub string) *commandMeta {
	m := moduleCommand(base)
	if m == nil || len(m.info.Array) < 10 {
		return nil
	}
	for _, s := range m.info.Array[9].Array {
		if len(s.Array) == 0 {
			continue
		}
		name := string(s.Array[0].Bulk)
		if _, short, _ := strings.Cut(name, "|"); !strings.EqualFold(short, sub) {
			continue
		}
		meta := &commandMeta{name: name, info: s}
		if docs := pairsField(m.docs, "subcommands"); docs != nil {
			for i := 0; i+1 < len(docs.Array); i += 2 {
				if string(docs.Array[i].Bulk) == name {
					meta.docs = docs.Array[i+1]
				}
			}
		}
		return meta
	}
	return nil
}

// moduleCategoryOrder is the order ACL CAT lists Redis 8.12's module
// categories in, after the core ones.
var moduleCategoryOrder = []string{"bloom", "cuckoo", "cms", "topk", "tdigest", "search", "timeseries", "json"}

// moduleCategoryMembers adds the registered module commands to the ACL
// categories they belong to.
func moduleCategoryMembers(category string) []string {
	var out []string
	for key := range redisModuleCommands {
		m := moduleCommand(key)
		if m == nil {
			continue
		}
		name := strings.ToUpper(key)
		if globalRouter != nil {
			if _, ok := globalRouter.Get(name); !ok {
				continue
			}
		}
		for _, c := range m.categories {
			if c == category {
				out = append(out, name)
			}
		}
	}
	return out
}

// commandDisplayName is a command's name as COMMAND and ACL show it.
func commandDisplayName(name string) string {
	if m := moduleCommand(name); m != nil {
		return m.name
	}
	return strings.ToLower(name)
}
