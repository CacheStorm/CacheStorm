package acl

import (
	"strings"
	"testing"
)

// `ACL SETUSER default -<command>` must apply the deny rule. NewACL is the
// constructor behind the command layer's globalACL, and ParseACLRule is the
// function cmdACL hands the rule to. The default user is built outside
// CreateUser, and a specific-command deny once panicked for that user.
func TestParseACLRuleDenyCommandOnDefaultUser(t *testing.T) {
	a := NewACL()
	def, _ := a.GetUser("default")

	if err := ParseACLRule("-get", def); err != nil {
		t.Fatalf("ParseACLRule(-get) on default user: %v", err)
	}
	if def.CanExecuteCommand("GET") {
		t.Fatal("GET should be denied for the default user after -get")
	}
	if got := def.ToACLString(); !strings.Contains(got, "-get") {
		t.Fatalf("ToACLString should report the -get deny, got %q", got)
	}
	// The deny is specific: an unrelated command stays allowed.
	if !def.CanExecuteCommand("SET") {
		t.Fatal("SET should remain allowed for the default user")
	}
}

// Control: the same rule for a user made by CreateUser.
func TestParseACLRuleDenyCommandOnCreatedUser(t *testing.T) {
	a := NewACL()

	user, err := a.CreateUser("alice")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := ParseACLRule("+get -get", user); err != nil {
		t.Fatalf("ParseACLRule on created user: %v", err)
	}
	if user.CanExecuteCommand("GET") {
		t.Fatal("GET should be denied after +get -get")
	}
}
