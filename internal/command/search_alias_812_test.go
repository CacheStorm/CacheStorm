package command

import "testing"

// An alias may not take an index's name: RediSearch 8.12 resolves the name
// to the index first, so FT.ALIASADD conflicts and FT.ALIASUPDATE finds no
// such alias on it; and FT.DROPINDEX's unknown argument carries its code.
func TestFTAliasesAsRediSearch812(t *testing.T) {
	h := newSearchHarness(t)
	h.expect("+OK\r\n", "FT.CREATE", "i", "SCHEMA", "t", "TEXT")
	h.expect("+OK\r\n", "FT.CREATE", "j", "SCHEMA", "t", "TEXT")
	h.expect("-SEARCH_ALIAS_CONFLICT Alias conflicts with an existing index name\r\n", "FT.ALIASADD", "i", "i")
	h.expect("-SEARCH_ALIAS_CONFLICT Alias conflicts with an existing index name\r\n", "FT.ALIASADD", "j", "i")
	h.expect("-SEARCH_INDEX_NOT_FOUND Alias does not belong to provided spec\r\n", "FT.ALIASUPDATE", "j", "i")
	h.expect("+OK\r\n", "FT.ALIASADD", "a", "i")
	h.expect("+OK\r\n", "FT.ALIASUPDATE", "a", "j")
	h.expect("*1\r\n$1\r\na\r\n", "FT.ALIASLIST", "j")
	h.expect("-SEARCH_ARG_UNRECOGNIZED Unknown argument\r\n", "FT.DROPINDEX", "i", "XX")
}
