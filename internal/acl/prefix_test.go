package acl

import "testing"

func TestCoversPrefix(t *testing.T) {
	for _, tc := range []struct {
		pattern, prefix string
		want            bool
	}{
		{"*", "", true}, {"*", "b", true}, {"b*", "b", true}, {"b*", "bc", true}, {"b*", "", false},
		{"*b*", "b", true}, {"[ab]*", "b", true}, {"?*", "b", true}, {"?*", "", false}, {"b**", "b", true},
		{"b?*", "b", false}, {"bc*", "b", false}, {"b", "b", false}, {"b*1", "b", false}, {"b[1-9]*", "b", false},
		{`b\*`, "b*", false}, {`b\**`, "b*", true}, {`b\**`, "b", false}, {"b?", "b*", false}, {"b[*", "b*", false},
	} {
		u := &User{}
		if _, _, err := u.apply([]string{"~" + tc.pattern}); err != nil {
			t.Fatalf("~%s: %v", tc.pattern, err)
		}
		if got := u.CoversPrefix(tc.prefix, KeyRead); got != tc.want {
			t.Errorf("~%s covers %q = %v, want %v", tc.pattern, tc.prefix, got, tc.want)
		}
	}
}
