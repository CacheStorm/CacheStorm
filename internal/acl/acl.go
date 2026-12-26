// Package acl holds the users of a server and decides what each may do.
//
// The rules of a user are compiled into a policy that never changes once it is
// in use: ACL SETUSER builds a new one next to it and swaps the two. A command
// is therefore checked against one consistent set of rules, without a lock.
package acl

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	ErrUserNotFound      = errors.New("ERR User not found")
	ErrUserAlreadyExists = errors.New("ERR User already exists")
	ErrInvalidPassword   = errors.New("ERR Invalid password")
	ErrPermissionDenied  = errors.New("NOPERM No permission")

	errDefaultUser = errors.New("ERR The 'default' user cannot be removed")
	errUserName    = errors.New("ERR Usernames can't contain spaces or null characters")
)

// ACL is the set of users of a server. It always has the user "default".
type ACL struct {
	mu    sync.RWMutex
	users map[string]*User
}

// NewACL returns an ACL with only the default user, who may do everything
// without a password.
func NewACL() *ACL {
	def := &User{Name: "default"}
	p := &policy{enabled: true, noPassword: true}
	p.root.commands.setAll(true)
	p.root.grantAllKeys()
	p.root.grantAllChannels()
	def.current.Store(p)
	return &ACL{users: map[string]*User{def.Name: def}}
}

// CreateUser adds a user who is off and may do nothing.
func (a *ACL) CreateUser(name string) (*User, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.users[name] != nil {
		return nil, ErrUserAlreadyExists
	}
	u := &User{Name: name}
	a.users[name] = u
	return u, nil
}

// SetUser applies rules to the user called name, who is created when there is
// none. When a rule is refused nothing changes, and no user is created.
//
// lost tells which subscriptions made as the user the new rules no longer
// allow; it is nil when they allow everything the old ones did.
func (a *ACL) SetUser(name string, rules []string) (lost func(channel string, pattern bool) bool, err error) {
	if strings.ContainsAny(name, blanks) {
		return nil, errUserName
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	u := a.users[name]
	if u == nil {
		u = &User{Name: name}
		if _, _, err := u.apply(rules); err != nil {
			return nil, err
		}
		a.users[name] = u
		return nil, nil
	}
	before, after, err := u.apply(rules)
	if err != nil {
		return nil, err
	}
	return after.lostChannels(before), nil
}

// DeleteUser removes a user. Whoever still acts as that user may do nothing
// from then on.
func (a *ACL) DeleteUser(name string) error {
	if name == "default" {
		return errDefaultUser
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	u := a.users[name]
	if u == nil {
		return ErrUserNotFound
	}
	delete(a.users, name)
	u.mu.Lock()
	u.current.Store(nil)
	u.mu.Unlock()
	return nil
}

// GetUser returns the user called name.
func (a *ACL) GetUser(name string) (*User, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	u, ok := a.users[name]
	return u, ok
}

// ListUsers returns the names of the users in order.
func (a *ACL) ListUsers() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Sorted(maps.Keys(a.users))
}

// Authenticate returns the user called username when that user is on and
// password is one of theirs. The password is hashed also for a user who does
// not exist, so that the time taken does not tell which names do.
func (a *ACL) Authenticate(username, password string) (*User, error) {
	hash := hashPassword(password)
	u, ok := a.GetUser(username)
	if !ok {
		return nil, ErrUserNotFound
	}
	p := u.policy()
	if !p.enabled {
		return nil, ErrUserNotFound
	}
	if !p.noPassword && !p.hasPassword(hash) {
		return nil, ErrInvalidPassword
	}
	return u, nil
}

// User is one user. The zero value with a name is off and may do nothing.
type User struct {
	Name string

	mu      sync.Mutex // held to replace current
	current atomic.Pointer[policy]
}

// policy is everything the rules of a user say. It is not written to after it
// was stored in a User.
type policy struct {
	enabled     bool
	noPassword  bool
	skipPayload bool     // skip-sanitize-payload
	passwords   []string // SHA-256, in hex
	root        selector
	more        []*selector // the ones in parentheses
}

var emptyPolicy policy

func (u *User) policy() *policy {
	if p := u.current.Load(); p != nil {
		return p
	}
	return &emptyPolicy
}

// apply replaces the user's policy with a copy the rules were applied to,
// unless one of them is refused.
func (u *User) apply(rules []string) (before, after *policy, err error) {
	rules, err = joinSelectors(rules)
	if err != nil {
		return nil, nil, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	before = u.policy()
	after = before.clone()
	for _, rule := range rules {
		if why := after.apply(rule); why != "" {
			return nil, nil, errors.New("ERR Error in ACL SETUSER modifier '" + rule + "': " + why)
		}
	}
	u.current.Store(after)
	return before, after, nil
}

// clone copies p so far that rules can be applied to the copy.
func (p *policy) clone() *policy {
	c := *p
	c.passwords = slices.Clone(p.passwords)
	c.root = p.root.clone()
	c.more = slices.Clone(p.more) // rules add selectors, but never change one
	return &c
}

// AddPassword gives the user one more password, which ends nopass.
func (u *User) AddPassword(password string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	p := u.policy().clone()
	p.addPassword(hashPassword(password))
	u.current.Store(p)
}

// IsEnabled reports whether the user is on.
func (u *User) IsEnabled() bool { return u.policy().enabled }

// ParseACLRules applies the rules of an ACL SETUSER command to user, or none
// of them when it returns an error.
func ParseACLRules(rules []string, user *User) error {
	_, _, err := user.apply(rules)
	return err
}

// ParseACLRule is ParseACLRules for rules with spaces between them.
func ParseACLRule(rules string, user *User) error {
	return ParseACLRules(strings.Fields(rules), user)
}
