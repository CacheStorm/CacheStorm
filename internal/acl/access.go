package acl

import (
	"slices"
	"strings"

	"github.com/cachestorm/cachestorm/internal/store"
)

// What a key pattern grants, and what a command needs of a key: ~pattern
// grants both, %R~pattern reading only and %W~pattern writing only.
const (
	KeyRead uint8 = 1 << iota
	KeyWrite
	KeyReadWrite = KeyRead | KeyWrite
)

// selector is one set of permissions. A user may do what any one of their
// selectors allows as a whole.
type selector struct {
	commands commandSet
	keys     []keyGrant
	channels []string
	// everyKey is for allkeys and ~*, everyChannel for allchannels and &*: the
	// list has the pattern * then, and takes no others.
	everyKey     bool
	everyChannel bool
}

type keyGrant struct {
	pattern string
	flags   uint8
}

func (s *selector) clone() selector {
	c := *s
	c.commands = s.commands.clone()
	c.keys = slices.Clone(s.keys)
	c.channels = slices.Clone(s.channels)
	return c
}

func (s *selector) grantAllKeys() {
	s.everyKey, s.keys = true, []keyGrant{{"*", KeyReadWrite}}
}

func (s *selector) grantAllChannels() {
	s.everyChannel, s.channels = true, []string{"*"}
}

func (s *selector) addKeys(pattern string, flags uint8) string {
	if s.everyKey {
		return errAfterAllKeys
	}
	if strings.ContainsAny(pattern, blanks) {
		return errSyntax
	}
	for i := range s.keys {
		if s.keys[i].pattern == pattern {
			s.keys[i].flags |= flags
			return ""
		}
	}
	s.keys = append(s.keys, keyGrant{pattern, flags})
	return ""
}

func (s *selector) addChannels(pattern string) string {
	if pattern == "*" {
		s.grantAllChannels()
		return ""
	}
	if s.everyChannel {
		return errAfterAllChans
	}
	if strings.ContainsAny(pattern, blanks) {
		return errSyntax
	}
	if !slices.Contains(s.channels, pattern) {
		s.channels = append(s.channels, pattern)
	}
	return ""
}

// allowsKey reports whether one pattern matches key and grants all of flags.
func (s *selector) allowsKey(key string, flags uint8) bool {
	return s.everyKey || slices.ContainsFunc(s.keys, func(g keyGrant) bool {
		return g.flags&flags == flags && matchKeyPattern(key, g.pattern)
	})
}

func (s *selector) allows(k KeyRef) bool {
	prefix, _, open := strings.Cut(k.Name, "*")
	if !k.Pattern || !open {
		return s.allowsKey(k.Name, k.Flags)
	}
	return s.coversPrefix(prefix, k.Flags) || slices.ContainsFunc(s.keys, func(g keyGrant) bool {
		return g.flags&k.Flags == k.Flags && g.pattern == k.Name
	})
}

// allowsChannel is for a channel, which has to match a pattern, or for the
// pattern of a PSUBSCRIBE, which has to be one of them: whether one pattern
// covers another is not worked out.
func (s *selector) allowsChannel(name string, pattern bool) bool {
	if s.everyChannel {
		return true
	}
	if pattern {
		return slices.Contains(s.channels, name)
	}
	return slices.ContainsFunc(s.channels, func(p string) bool { return matchKeyPattern(name, p) })
}

func matchKeyPattern(key, pattern string) bool {
	return pattern == "*" || store.MatchPattern(key, pattern)
}

// KeyRef is a key a command names, with the access it needs.
type KeyRef struct {
	Name  string
	Flags uint8
	// Pattern is for a name whose first * stands for text the command puts
	// there, as in SORT's BY and GET.
	Pattern bool
}

// ChannelRef is a channel a command names, or the pattern of a PSUBSCRIBE.
type ChannelRef struct {
	Name    string
	Pattern bool
}

// Denial is what a user was refused. The later ones are closer to a yes.
type Denial int

const (
	Allowed Denial = iota
	DeniedCommand
	DeniedKey
	DeniedChannel
)

// Check decides whether the user may run cmd, whose first argument is first,
// on the keys and channels it names. If not, it returns what the selector that
// came closest refused, and the key or channel. keys and channels are called
// at most once, and only when the answer depends on them.
func (u *User) Check(cmd, first string, keys func() []KeyRef, channels func() []ChannelRef) (Denial, string) {
	p := u.policy()
	r := request{cmd: strings.ToUpper(cmd), first: first, keys: keys, channels: channels}
	closest, at, item := r.check(&p.root)
	for _, s := range p.more {
		if closest == Allowed {
			break
		}
		denial, i, name := r.check(s)
		if denial == Allowed || denial > closest || denial == closest && i > at {
			closest, at, item = denial, i, name
		}
	}
	return closest, item
}

// request is a command being checked against one selector after the other.
type request struct {
	cmd, first   string
	keys         func() []KeyRef
	channels     func() []ChannelRef
	keyRefs      []KeyRef
	channelRefs  []ChannelRef
	haveKeys     bool
	haveChannels bool
}

// check returns what s refuses, and which of the keys or channels it is.
func (r *request) check(s *selector) (denial Denial, at int, item string) {
	if !s.commands.allows(r.cmd, r.first) {
		return DeniedCommand, 0, ""
	}
	if !s.everyKey && r.keys != nil {
		if !r.haveKeys {
			r.keyRefs, r.haveKeys = r.keys(), true
		}
		for i, k := range r.keyRefs {
			if !s.allows(k) {
				return DeniedKey, i, k.Name
			}
		}
	}
	if !s.everyChannel && r.channels != nil {
		if !r.haveChannels {
			r.channelRefs, r.haveChannels = r.channels(), true
		}
		for i, c := range r.channelRefs {
			if !s.allowsChannel(c.Name, c.Pattern) {
				return DeniedChannel, i, c.Name
			}
		}
	}
	return Allowed, 0, ""
}

// any reports whether one of the user's selectors satisfies ok.
func (p *policy) any(ok func(s *selector) bool) bool {
	return ok(&p.root) || slices.ContainsFunc(p.more, ok)
}

// CanExecuteCommand reports whether the user may run cmd on some keys.
func (u *User) CanExecuteCommand(cmd string) bool {
	cmd = strings.ToUpper(cmd)
	return u.policy().any(func(s *selector) bool { return s.commands.allows(cmd, "") })
}

// CanAccessKey reports whether the user may both read and write key.
func (u *User) CanAccessKey(key string) bool {
	return u.policy().any(func(s *selector) bool { return s.allowsKey(key, KeyReadWrite) })
}

// CanReadKey reports whether the user may read key.
func (u *User) CanReadKey(key string) bool {
	return u.policy().any(func(s *selector) bool { return s.allowsKey(key, KeyRead) })
}

// CanWriteKey reports whether the user may write key.
func (u *User) CanWriteKey(key string) bool {
	return u.policy().any(func(s *selector) bool { return s.allowsKey(key, KeyWrite) })
}

// CoversPrefix reports whether the user has all of flags on every key that
// begins with prefix, by one pattern: one that matches the prefix itself and
// ends in a *, which takes whatever follows.
func (u *User) CoversPrefix(prefix string, flags uint8) bool {
	return u.policy().any(func(s *selector) bool { return s.coversPrefix(prefix, flags) })
}

func (s *selector) coversPrefix(prefix string, flags uint8) bool {
	return s.everyKey || slices.ContainsFunc(s.keys, func(g keyGrant) bool {
		return g.flags&flags == flags && endsInStar(g.pattern) && matchKeyPattern(prefix, g.pattern)
	})
}

// endsInStar reports whether the last character of pattern is a * that is
// neither escaped nor part of a [class].
func endsInStar(pattern string) bool {
	star, class := false, false
	for i := 0; i < len(pattern); i++ {
		star = false
		switch c := pattern[i]; {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '*':
			star = true
		}
	}
	return star
}

// lostChannels returns whether p refuses a subscription that before allowed,
// or nil when p names every pattern before did: then there are none.
func (p *policy) lostChannels(before *policy) func(channel string, pattern bool) bool {
	names := func(want string) bool {
		return p.any(func(s *selector) bool { return s.everyChannel || slices.Contains(s.channels, want) })
	}
	missing := func(s *selector) bool {
		return slices.ContainsFunc(s.channels, func(c string) bool { return !names(c) })
	}
	if !before.any(missing) {
		return nil
	}
	return func(channel string, pattern bool) bool {
		return !p.any(func(s *selector) bool { return s.allowsChannel(channel, pattern) })
	}
}
