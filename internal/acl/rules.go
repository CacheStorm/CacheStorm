package acl

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
)

// Why a rule is refused, in the words clients of Redis know.
const (
	errSyntax        = "Syntax error"
	errUnknownCmd    = "Unknown command or category name in ACL"
	errFirstArgSub   = "Allowing first-arg of a subcommand is not supported"
	errBadHash       = "The password hash must be exactly 64 characters and contain only lowercase hexadecimal characters"
	errNoSuchPass    = "The password you are trying to remove from the user does not exist"
	errAfterAllKeys  = "Adding a pattern after the * pattern (or the 'allkeys' flag) is not valid and does not have any effect. Try 'resetkeys' to start with an empty list of patterns"
	errAfterAllChans = "Adding a pattern after the * pattern (or the 'allchannels' flag) is not valid and does not have any effect. Try 'resetchannels' to start with an empty list of channels"
)

// blanks may not be in user names and patterns: a line of ACL LIST could not
// be read back.
const blanks = " \t\n\v\f\r\x00"

// userWords are the rules about the user as a whole that are a single word.
var userWords = map[string]func(p *policy){
	"on":                    func(p *policy) { p.enabled = true },
	"off":                   func(p *policy) { p.enabled = false },
	"nopass":                func(p *policy) { p.noPassword, p.passwords = true, nil },
	"resetpass":             func(p *policy) { p.noPassword, p.passwords = false, nil },
	"sanitize-payload":      func(p *policy) { p.skipPayload = false },
	"skip-sanitize-payload": func(p *policy) { p.skipPayload = true },
	"clearselectors":        func(p *policy) { p.more = nil },
	"reset":                 func(p *policy) { *p = policy{} },
}

// selectorWords are the single words a selector takes too.
var selectorWords = map[string]func(s *selector){
	"allcommands":   func(s *selector) { s.commands.setAll(true) },
	"nocommands":    func(s *selector) { s.commands.setAll(false) },
	"allkeys":       (*selector).grantAllKeys,
	"resetkeys":     func(s *selector) { s.keys, s.everyKey = nil, false },
	"allchannels":   (*selector).grantAllChannels,
	"resetchannels": func(s *selector) { s.channels, s.everyChannel = nil, false },
}

// apply applies one rule and returns why it is refused, or "".
func (p *policy) apply(rule string) string {
	if rule == "" {
		return ""
	}
	if set := userWords[strings.ToLower(rule)]; set != nil {
		set(p)
		return ""
	}
	rest := rule[1:]
	switch rule[0] {
	case '>':
		p.addPassword(hashPassword(rest))
		return ""
	case '#':
		if !isPasswordHash(rest) {
			return errBadHash
		}
		p.addPassword(rest)
		return ""
	case '<':
		return p.removePassword(hashPassword(rest))
	case '!':
		if !isPasswordHash(rest) {
			return errBadHash
		}
		return p.removePassword(rest)
	case '(':
		inner, closed := strings.CutSuffix(rest, ")")
		if !closed {
			return errSyntax
		}
		s := new(selector)
		for _, part := range strings.FieldsFunc(inner, func(r rune) bool { return strings.ContainsRune(blanks, r) }) {
			if why := s.apply(part); why != "" {
				return why
			}
		}
		p.more = append(p.more, s)
		return ""
	}
	return p.root.apply(rule)
}

// apply applies one rule about commands, keys or channels and returns why it
// is refused, or "".
func (s *selector) apply(rule string) string {
	if rule == "" {
		return ""
	}
	if set := selectorWords[strings.ToLower(rule)]; set != nil {
		set(s)
		return ""
	}
	rest := rule[1:]
	switch rule[0] {
	case '+', '-':
		return s.commands.apply(rest, rule[0] == '+')
	case '~':
		if rest == "*" {
			s.grantAllKeys()
			return ""
		}
		return s.addKeys(rest, KeyReadWrite)
	case '%':
		if s.everyKey {
			return errAfterAllKeys
		}
		access, pattern, ok := strings.Cut(rest, "~")
		flags := accessFlags(access)
		if !ok || flags == 0 {
			return errSyntax
		}
		return s.addKeys(pattern, flags)
	case '&':
		return s.addChannels(rest)
	}
	return errSyntax
}

// accessFlags reads the letters between % and ~, or returns 0.
func accessFlags(letters string) uint8 {
	switch strings.ToUpper(letters) {
	case "R":
		return KeyRead
	case "W":
		return KeyWrite
	case "RW", "WR":
		return KeyReadWrite
	}
	return 0
}

// joinSelectors puts every selector that is spread over several arguments, as
// in (+get ~a*), into one.
func joinSelectors(args []string) ([]string, error) {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "(") {
			out = append(out, args[i])
			continue
		}
		n := slices.IndexFunc(args[i:], func(arg string) bool { return strings.HasSuffix(arg, ")") })
		if n < 0 {
			return nil, errors.New("ERR Unmatched parenthesis in acl selector starting at '" + args[i] + "'.")
		}
		out = append(out, strings.Join(args[i:i+n+1], " "))
		i += n
	}
	return out, nil
}

func (p *policy) addPassword(hash string) {
	p.noPassword = false
	if !slices.Contains(p.passwords, hash) {
		p.passwords = append(p.passwords, hash)
	}
}

func (p *policy) removePassword(hash string) string {
	i := slices.Index(p.passwords, hash)
	if i < 0 {
		return errNoSuchPass
	}
	p.passwords = slices.Delete(p.passwords, i, i+1)
	return ""
}

// hasPassword looks at every password in full, so that the time taken tells
// nothing about them.
func (p *policy) hasPassword(hash string) bool {
	found := 0
	for _, have := range p.passwords {
		found |= subtle.ConstantTimeCompare([]byte(have), []byte(hash))
	}
	return found == 1
}

func hashPassword(password string) string {
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:])
}

func isPasswordHash(h string) bool {
	return len(h) == 2*sha256.Size && strings.Trim(h, "0123456789abcdef") == ""
}
