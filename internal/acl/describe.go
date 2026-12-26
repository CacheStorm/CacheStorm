package acl

import (
	"slices"
	"strings"
)

// SelectorDescription is the permissions of a selector as rules.
type SelectorDescription struct {
	Commands string
	Keys     string
	Channels string
}

// UserDescription is what ACL GETUSER tells of a user. The permissions at the
// top are those outside parentheses.
type UserDescription struct {
	Flags     []string
	Passwords []string
	Commands  string
	Keys      string
	Channels  string
	Selectors []SelectorDescription
}

// Describe returns the user's rules, taken apart.
func (u *User) Describe() UserDescription {
	p := u.policy()
	root := p.root.describe()
	d := UserDescription{
		Flags:     p.flags(),
		Passwords: slices.Clone(p.passwords),
		Commands:  root.Commands,
		Keys:      root.Keys,
		Channels:  root.Channels,
	}
	for _, s := range p.more {
		d.Selectors = append(d.Selectors, s.describe())
	}
	return d
}

// ToACLString returns the user as a line of ACL LIST, which is the rules that
// make the same user again.
func (u *User) ToACLString() string {
	p := u.policy()
	words := append([]string{"user", u.Name}, p.flags()...)
	for _, hash := range p.passwords {
		words = append(words, "#"+hash)
	}
	words = append(words, p.root.rules())
	for _, s := range p.more {
		words = append(words, "("+s.rules()+")")
	}
	return strings.Join(words, " ")
}

func (p *policy) flags() []string {
	flags := []string{"off"}
	if p.enabled {
		flags[0] = "on"
	}
	if p.noPassword {
		flags = append(flags, "nopass")
	}
	if p.skipPayload {
		return append(flags, "skip-sanitize-payload")
	}
	return append(flags, "sanitize-payload")
}

func (s *selector) describe() SelectorDescription {
	keys := make([]string, len(s.keys))
	for i, g := range s.keys {
		keys[i] = map[uint8]string{KeyRead: "%R~", KeyWrite: "%W~", KeyReadWrite: "~"}[g.flags] + g.pattern
	}
	channels := make([]string, len(s.channels))
	for i, c := range s.channels {
		channels[i] = "&" + c
	}
	return SelectorDescription{
		Commands: s.commands.String(),
		Keys:     strings.Join(keys, " "),
		Channels: strings.Join(channels, " "),
	}
}

// rules is the selector on one line. resetchannels is there because a server
// may be set to give new users all channels.
func (s *selector) rules() string {
	d := s.describe()
	words := make([]string, 0, 4)
	if d.Keys != "" {
		words = append(words, d.Keys)
	}
	if !s.everyChannel {
		words = append(words, "resetchannels")
	}
	if d.Channels != "" {
		words = append(words, d.Channels)
	}
	return strings.Join(append(words, d.Commands), " ")
}
