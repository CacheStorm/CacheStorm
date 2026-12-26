package command

import (
	"errors"

	"github.com/cachestorm/cachestorm/internal/acl"
)

var errIndexNotAllowed = errors.New("NOPERM User does not have the required permissions to query the index") //nolint:staticcheck // RediSearch's reply text

// indexArgument is the argument in which each FT command names an existing
// index. Those that name none, or a new one, are not here.
var indexArgument = map[string]int{
	"FT.SEARCH": 0, "FT.AGGREGATE": 0, "FT.HYBRID": 0, "FT.PROFILE": 0, "FT.CURSOR": 1,
	"FT.EXPLAIN": 0, "FT.EXPLAINCLI": 0, "FT.SPELLCHECK": 0, "FT.TAGVALS": 0,
	"FT.INFO": 0, "FT.SYNDUMP": 0, "FT.SYNUPDATE": 0, "FT.ALTER": 0, "FT._ALTERIFNX": 0,
	"FT.ADD": 0, "FT.SAFEADD": 0, "FT.DEL": 0, "FT.GET": 0, "FT.MGET": 0,
	"FT.DROPINDEX": 0, "FT.DROP": 0, "FT._DROPIFX": 0, "FT._DROPINDEXIFX": 0,
	"FT.ALIASADD": 1, "FT.ALIASUPDATE": 1, "FT._ALIASADDIFNX": 1,
	"FT.ALIASDEL": 0, "FT._ALIASDELIFX": 0, "FT.ALIASLIST": 0,
}

// guardIndex lets an ACL user run an FT command only on an index whose keys
// they may read, as a query shows what is in them: all keys under each of its
// prefixes. RediSearch asks the same, but not of FT.ALIASDEL and the _IFX and
// _IFNX forms.
func guardIndex(name string, h func(*Context) error) func(*Context) error {
	at, ok := indexArgument[name]
	if !ok {
		return h
	}
	return func(ctx *Context) error {
		if ctx.ACLUser != nil && ctx.ArgCount() > at {
			if idx, ok := searchIndexesFor(ctx).Peek(ctx.ArgString(at)); ok && !coversPrefixes(ctx, idx.Prefixes, acl.KeyRead) {
				return ctx.WriteError(errIndexNotAllowed)
			}
		}
		return h(ctx)
	}
}

func coversPrefixes(ctx *Context, prefixes []string, flags uint8) bool {
	if ctx.ACLUser == nil {
		return true
	}
	for _, p := range prefixes {
		if !ctx.ACLUser.CoversPrefix(p, flags) {
			return false
		}
	}
	return true
}

// mayRead is for a command that finds its keys itself, by a label or by what
// they hold, where the router had none to check.
func mayRead(ctx *Context, key string) bool {
	return ctx.ACLUser == nil || ctx.ACLUser.CanReadKey(key)
}

func mayReadWrite(ctx *Context, key string) bool {
	return ctx.ACLUser == nil || ctx.ACLUser.CanAccessKey(key)
}
