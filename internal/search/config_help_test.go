package search

import "testing"

func TestEveryConfigOptionHasHelp(t *testing.T) {
	for _, o := range configOptions {
		if configHelp[o.name] == "" {
			t.Errorf("%s has no line in configHelp", o.name)
		}
	}
	if len(configHelp) != len(configOptions) {
		t.Errorf("%d descriptions for %d options", len(configHelp), len(configOptions))
	}
}
