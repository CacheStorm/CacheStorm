package acl

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
)

func userWith(t *testing.T, rules ...string) *User {
	t.Helper()
	u := &User{Name: "u"}
	if err := ParseACLRules(rules, u); err != nil {
		t.Fatalf("%q: %v", rules, err)
	}
	return u
}

func denies(u *User, cmd, first string) bool {
	denial, _ := u.Check(cmd, first, nil, nil)
	return denial != Allowed
}

func TestUsersOfAnACL(t *testing.T) {
	a := NewACL()
	if def, ok := a.GetUser("default"); !ok || def.ToACLString() != "user default on nopass sanitize-payload ~* &* +@all" {
		t.Fatalf("default user %v", def)
	}
	u, err := a.CreateUser("ann")
	if err != nil || u.ToACLString() != "user ann off sanitize-payload resetchannels -@all" {
		t.Fatalf("new user %q, %v", u.ToACLString(), err)
	}
	if _, err := a.CreateUser("ann"); err != ErrUserAlreadyExists {
		t.Fatalf("second CreateUser: %v", err)
	}
	if got := a.ListUsers(); !slices.Equal(got, []string{"ann", "default"}) {
		t.Fatalf("users %q", got)
	}
	if err := a.DeleteUser("ann"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.GetUser("ann"); ok {
		t.Fatal("deleted user is still there")
	}
	if err := a.DeleteUser("ann"); err != ErrUserNotFound {
		t.Fatalf("second DeleteUser: %v", err)
	}
	if err := a.DeleteUser("default"); err == nil {
		t.Fatal("the default user was deleted")
	}
}

func TestSetUserIsAllOrNothing(t *testing.T) {
	a := NewACL()
	for _, rules := range [][]string{{"on", "bogus"}, {"on", "<nope"}, {"~*", "~a"}, {"(+get"}} {
		if _, err := a.SetUser("new", rules); err == nil {
			t.Errorf("%q was accepted", rules)
		}
	}
	if _, ok := a.GetUser("new"); ok {
		t.Fatal("a refused rule left a new user behind")
	}
	for _, name := range []string{"a b", "a\tb", "a\x00b", "a\n"} {
		if _, err := a.SetUser(name, nil); err == nil {
			t.Errorf("user name %q was accepted", name)
		}
	}
	if _, err := a.SetUser("new", []string{"on", "+get"}); err != nil {
		t.Fatal(err)
	}
	u, _ := a.GetUser("new")
	if _, err := a.SetUser("new", []string{"+set", "off", "bogus"}); err == nil || denies(u, "GET", "") || !denies(u, "SET", "") || !u.IsEnabled() {
		t.Fatalf("a refused rule changed the user: %q, %v", u.ToACLString(), err)
	}
}

func TestDeletedUserMayDoNothing(t *testing.T) {
	a := NewACL()
	if _, err := a.SetUser("u", []string{"on", "nopass", "+@all", "~*"}); err != nil {
		t.Fatal(err)
	}
	u, err := a.Authenticate("u", "")
	if err != nil || denies(u, "GET", "") {
		t.Fatalf("before: %v", err)
	}
	if err := a.DeleteUser("u"); err != nil || !denies(u, "GET", "") {
		t.Fatalf("a deleted user may still run GET (%v)", err)
	}
}

func TestLostChannels(t *testing.T) {
	a := NewACL()
	set := func(rules ...string) func(string, bool) bool {
		t.Helper()
		lost, err := a.SetUser("u", rules)
		if err != nil {
			t.Fatal(err)
		}
		return lost
	}
	if set("&a*", "&b") != nil {
		t.Fatal("a new user lost channels")
	}
	if set("resetchannels", "&b", "(&a*)") != nil || set("allchannels") != nil {
		t.Fatal("channels lost though every pattern is still named")
	}
	lost := set("reset", "&a?", "&c")
	if lost == nil || lost("ax", false) || !lost("axx", false) || !lost("a*", true) || lost("a?", true) || !lost("b", false) {
		t.Fatal("wrong channels lost")
	}
}

func TestAuthenticate(t *testing.T) {
	a := NewACL()
	if _, err := a.SetUser("u", []string{"on", ">one", ">two"}); err != nil {
		t.Fatal(err)
	}
	check := func(name, password string, want error) {
		t.Helper()
		if u, err := a.Authenticate(name, password); err != want || (err == nil) != (u != nil) {
			t.Errorf("%s/%s: %v, want %v", name, password, err, want)
		}
	}
	check("default", "anything", nil)
	check("nobody", "one", ErrUserNotFound)
	check("u", "one", nil)
	check("u", "two", nil)
	check("u", "three", ErrInvalidPassword)
	check("u", "", ErrInvalidPassword)
	u, _ := a.GetUser("u")
	for _, step := range []struct {
		rule     string
		password string
		want     error
	}{
		{"<one", "one", ErrInvalidPassword},
		{"!" + hashPassword("two"), "two", ErrInvalidPassword},
		{"#" + hashPassword("three"), "three", nil},
		{"nopass", "x", nil},
		{">four", "x", ErrInvalidPassword},
		{"resetpass", "four", ErrInvalidPassword},
		{"NOPASS", "x", nil},
		{"off", "x", ErrUserNotFound},
	} {
		if err := ParseACLRules([]string{step.rule}, u); err != nil {
			t.Fatal(err)
		}
		check("u", step.password, step.want)
	}
	def, _ := a.GetUser("default")
	def.AddPassword("secret")
	check("default", "wrong", ErrInvalidPassword)
	check("default", "secret", nil)
}

func TestRulesThatAreRefused(t *testing.T) {
	resolve := func(cmd, sub string) (known, container, subKnown bool) {
		return cmd == "get" || cmd == "config", cmd == "config", cmd == "config" && sub == "set"
	}
	SetCommandResolver(resolve)
	defer SetCommandResolver(nil)
	for rule, want := range map[string]string{
		"bogus": errSyntax, "(on)": errSyntax, "((+get)": errSyntax, "%~a": errSyntax, "%X~a": errSyntax,
		"%RR~a": errSyntax, "%R": errSyntax, "~a b": errSyntax, "&a\tb": errSyntax,
		"#abc": errBadHash, "!abc": errBadHash, "#" + strings.Repeat("AB", 32): errBadHash,
		"<p": errNoSuchPass, "!" + strings.Repeat("ab", 32): errNoSuchPass,
		"+": errUnknownCmd, "+@": errUnknownCmd, "-@nosuch": errUnknownCmd, "+nosuch": errUnknownCmd,
		"+|get": errUnknownCmd, "+get|a|b": errUnknownCmd, "-get|a": errUnknownCmd,
		"+config|no": errUnknownCmd, "+config|no|x": errUnknownCmd, "-config|set|x": errUnknownCmd, "-config|": errUnknownCmd,
		"+config|": errSyntax, "+get|": errSyntax, "+config|set|x": errFirstArgSub,
		"(+get))": errUnknownCmd, "(+get ~* ~a)": errAfterAllKeys,
	} {
		err := ParseACLRules([]string{"on", rule}, &User{})
		if err == nil || err.Error() != "ERR Error in ACL SETUSER modifier '"+rule+"': "+want {
			t.Errorf("%q: %v, want %s", rule, err, want)
		}
	}
	for _, rules := range [][]string{{"~*", "%R~a"}, {"allkeys", "%RW~*"}, {"allkeys", "%X"}} {
		if err := ParseACLRules(rules, &User{}); err == nil || !strings.HasSuffix(err.Error(), errAfterAllKeys) {
			t.Errorf("%q: %v", rules, err)
		}
	}
	if err := ParseACLRules([]string{"&*", "&a"}, &User{}); err == nil || !strings.HasSuffix(err.Error(), errAfterAllChans) {
		t.Errorf("&* &a: %v", err)
	}
	userWith(t, "", "()", "( )", "~*", "ALLKEYS", "&*", "allchannels", "+GET|a", "-CONFIG|Set")
	userWith(t, "%R~*", "%W~*", "~a", "%RW~", "&")
}

func TestFirstArgumentRules(t *testing.T) {
	SetCommandResolver(func(cmd, sub string) (known, container, subKnown bool) {
		return true, cmd == "config", cmd == "config" && sub != "nosuch"
	})
	defer SetCommandResolver(nil)
	for _, tc := range []struct {
		rules, may, mayNot []string
	}{
		{[]string{"+select|0"}, []string{"select 0"}, []string{"select 1", "select ", "get 0"}},
		{[]string{"+get|Key"}, []string{"get key", "get KEY"}, []string{"get other"}},
		{[]string{"-@all", "+config", "-config|set"}, []string{"config get", "config "}, []string{"config set", "CONFIG SET"}},
		{[]string{"+@all", "-config", "+config|get"}, []string{"config get", "get a"}, []string{"config set", "config "}},
		{[]string{"+select|0", "+select"}, []string{"select 0", "select 1"}, nil},
		{[]string{"+select|0", "-select"}, nil, []string{"select 0", "select 1"}},
		{[]string{"+select|0", "-@all"}, nil, []string{"select 0"}},
	} {
		u := userWith(t, tc.rules...)
		for i, lines := range [][]string{tc.may, tc.mayNot} {
			for _, line := range lines {
				cmd, first, _ := strings.Cut(line, " ")
				if denies(u, cmd, first) != (i == 1) {
					t.Errorf("%q: %q denied is %v", tc.rules, line, i == 0)
				}
			}
		}
	}
}

func TestKeyAndChannelPatterns(t *testing.T) {
	u := userWith(t, "on", "~user:*:profile", "~ab?", "%R~r*", "&news.*")
	for key, want := range map[string]bool{"user:1:profile": true, "user:1": false, "abc": true, "ab": false, "r1": false, "": false} {
		if u.CanAccessKey(key) != want {
			t.Errorf("key %q: %v", key, !want)
		}
	}
	if u := userWith(t, "allkeys"); !u.CanAccessKey("") || !u.CanAccessKey("x") {
		t.Error("allkeys refused a key")
	}
	if u := userWith(t, "allkeys", "resetkeys"); u.CanAccessKey("x") {
		t.Error("resetkeys kept a key")
	}
	for _, tc := range []struct{ key, pattern string }{{"abc", "abc***"}, {"", "*"}, {"a*c", `a\*c`}, {"b", "[a-c]"}} {
		if !matchKeyPattern(tc.key, tc.pattern) {
			t.Errorf("%q does not match %q", tc.key, tc.pattern)
		}
	}
}

func TestCheckReportsTheClosestSelector(t *testing.T) {
	refs := func(names ...string) func() []KeyRef {
		calls := 0
		return func() []KeyRef {
			if calls++; calls > 1 {
				t.Error("the keys were asked for twice")
			}
			out := make([]KeyRef, len(names))
			for i, n := range names {
				out[i] = KeyRef{Name: n, Flags: KeyRead}
			}
			return out
		}
	}
	channel := func() []ChannelRef { return []ChannelRef{{Name: "ch"}} }
	for _, tc := range []struct {
		rules []string
		keys  []string
		want  Denial
		item  string
	}{
		{[]string{"-mget", "(+mget ~a)"}, []string{"a", "b"}, DeniedKey, "b"},
		{[]string{"+mget", "~a", "~b", "(+mget ~a)"}, []string{"a", "b", "c"}, DeniedKey, "c"},
		{[]string{"+mget", "(+mget ~a)", "(-@all)"}, []string{"a", "b"}, DeniedKey, "b"},
		{[]string{"+mget", "~a", "(+mget)"}, []string{"a"}, DeniedChannel, "ch"},
		{[]string{"+mget", "(+mget ~* &c*)"}, []string{"a"}, Allowed, ""},
	} {
		denial, item := userWith(t, tc.rules...).Check("mget", "", refs(tc.keys...), channel)
		if denial != tc.want || item != tc.item {
			t.Errorf("%q: %v %q, want %v %q", tc.rules, denial, item, tc.want, tc.item)
		}
	}
	unused := func() []KeyRef { t.Error("keys asked for without need"); return nil }
	userWith(t, "+get", "allkeys").Check("GET", "", unused, nil)
	userWith(t).Check("GET", "", unused, nil)
}

func TestACLStringMakesTheUserAgain(t *testing.T) {
	u := userWith(t, "on", ">p", "skip-sanitize-payload", "~a", "%R~b", "%W~c*", "&ch", "+get|x", "-set", "(+@all allkeys)", "(~k allchannels)", "()")
	line := u.ToACLString()
	parts := strings.Fields(line)
	if again := userWith(t, parts[2:]...).ToACLString(); again != line {
		t.Fatalf("%q\nmakes %q", line, again)
	}
}

// Run with -race: a user is checked while the rules change, and every check
// sees the rules of one SETUSER.
func TestCheckWhileRulesChange(t *testing.T) {
	a := NewACL()
	even, odd := []string{"reset", "+get", "~a"}, []string{"reset", "+set", "~a"}
	if _, err := a.SetUser("u", even); err != nil {
		t.Fatal(err)
	}
	u, _ := a.GetUser("u")
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if s := u.ToACLString(); !strings.HasSuffix(s, " +get") && !strings.HasSuffix(s, " +set") {
					t.Errorf("half a rule list: %q", s)
					return
				}
			}
		})
	}
	var err error
	for i := range 500 {
		_, e := a.SetUser("u", [][]string{even, odd}[i%2])
		err = errors.Join(err, e)
	}
	close(done)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
}
