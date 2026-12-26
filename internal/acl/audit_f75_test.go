package acl

import "testing"

func TestAddPasswordClearsNoPassword(t *testing.T) {
	a := NewACL()
	def, _ := a.GetUser("default")
	def.AddPassword("secret")
	if _, err := a.Authenticate("default", "wrong"); err != ErrInvalidPassword {
		t.Fatalf("wrong password err = %v, want ErrInvalidPassword", err)
	}
	if u, err := a.Authenticate("default", "secret"); err != nil || u != def {
		t.Fatalf("right password: user=%v err=%v", u, err)
	}
}
