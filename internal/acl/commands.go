package acl

import (
	"maps"
	"slices"
	"strings"
)

var (
	categoryResolver func(category string) ([]string, bool)
	commandResolver  func(cmd, sub string) (known, container, subKnown bool)
)

// SetCategoryResolver installs the table behind +@category and -@category: it
// returns the commands of a category, "CMD" or "CMD|SUB". Without one, @all is
// the only category.
func SetCategoryResolver(fn func(category string) ([]string, bool)) { categoryResolver = fn }

// SetCommandResolver installs the table +command and -command are checked
// against: whether cmd exists, whether it has subcommands, and whether sub is
// one of them. Without one, every name is accepted.
func SetCommandResolver(fn func(cmd, sub string) (known, container, subKnown bool)) {
	commandResolver = fn
}

// commandSet is the commands a selector allows, and the rules that say so.
type commandSet struct {
	all   bool // what holds for a command that is not in verdicts
	named map[string]verdict
	rules []commandRule // since the last +@all or -@all
}

// verdict is what the rules say about one command.
type verdict struct {
	allow bool
	// first has the first arguments, in upper case, that differ from allow:
	// the subcommands of a container, or the X of +cmd|X.
	first map[string]bool
}

// commandRule is a rule as ACL LIST shows it, its name in lower case.
type commandRule struct {
	name  string
	allow bool
}

func (c *commandSet) clone() commandSet {
	out := commandSet{all: c.all, named: maps.Clone(c.named), rules: slices.Clone(c.rules)}
	for name, v := range out.named {
		if v.first != nil {
			v.first = maps.Clone(v.first)
			out.named[name] = v
		}
	}
	return out
}

func (c *commandSet) setAll(allow bool) { *c = commandSet{all: allow} }

// apply applies +name or -name, where name is a command, CMD|ARG or a
// @category.
func (c *commandSet) apply(name string, allow bool) string {
	name = strings.ToLower(name)
	if category, ok := strings.CutPrefix(name, "@"); ok {
		if category == "all" {
			c.setAll(allow)
			return ""
		}
		var members []string
		if ok = categoryResolver != nil; ok {
			members, ok = categoryResolver(category)
		}
		if !ok {
			return errUnknownCmd
		}
		for _, member := range members {
			c.set(member, allow)
		}
	} else {
		if why := checkCommandName(name, allow); why != "" {
			return why
		}
		c.set(name, allow)
	}
	c.rules = slices.DeleteFunc(c.rules, func(r commandRule) bool {
		return r.name == name || strings.HasPrefix(r.name, name+"|")
	})
	c.rules = append(c.rules, commandRule{name, allow})
	return ""
}

// checkCommandName returns why a rule may not name a command, or "".
func checkCommandName(name string, allow bool) string {
	if name == "" {
		return errUnknownCmd
	}
	if commandResolver == nil {
		return ""
	}
	cmd, arg, hasArg := strings.Cut(name, "|")
	sub, _, more := strings.Cut(arg, "|")
	known, container, subKnown := commandResolver(cmd, sub)
	switch {
	case !known:
		return errUnknownCmd
	case !hasArg:
		return ""
	case arg == "" && allow:
		return errSyntax
	case container && subKnown && !more:
		return ""
	case container && subKnown && allow:
		return errFirstArgSub
	case container, more, !allow:
		return errUnknownCmd
	}
	return ""
}

func (c *commandSet) set(name string, allow bool) {
	if c.named == nil {
		c.named = make(map[string]verdict)
	}
	cmd, arg, hasArg := strings.Cut(strings.ToUpper(name), "|")
	if !hasArg {
		c.named[cmd] = verdict{allow: allow}
		return
	}
	v, ok := c.named[cmd]
	if !ok {
		v.allow = c.all
	}
	if v.first == nil {
		v.first = make(map[string]bool)
	}
	v.first[arg] = allow
	c.named[cmd] = v
}

// allows reports whether cmd, in upper case, may be run with the first
// argument first, or with any when that is "".
func (c *commandSet) allows(cmd, first string) bool {
	v, ok := c.named[cmd]
	if !ok {
		return c.all
	}
	if first != "" && v.first != nil {
		if allow, ok := v.first[strings.ToUpper(first)]; ok {
			return allow
		}
	}
	return v.allow
}

func (c *commandSet) String() string {
	var b strings.Builder
	if c.all {
		b.WriteString("+@all")
	} else {
		b.WriteString("-@all")
	}
	for _, r := range c.rules {
		if r.allow {
			b.WriteString(" +")
		} else {
			b.WriteString(" -")
		}
		b.WriteString(r.name)
	}
	return b.String()
}
