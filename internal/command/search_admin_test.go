package command

import (
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// The replies are Redis 8.2's.
func TestFTConfig(t *testing.T) {
	h := newCursorHarness(t)
	t.Cleanup(func() {
		h.do("FT.CONFIG", "SET", "MINPREFIX", "2")
		h.do("FT.CONFIG", "SET", "MAXSEARCHRESULTS", "1000000")
		h.do("FT.CONFIG", "SET", "DEFAULT_DIALECT", "1")
	})
	for _, c := range []struct {
		want string
		args []string
	}{
		{"*1\r\n*2\r\n+MINPREFIX\r\n$1\r\n2\r\n", []string{"GET", "minprefix"}},
		{"-SEARCH_PARSE_ARGS Could not convert argument to expected type\r\n", []string{"SET", "MINPREFIX", "x"}},
		{"-SEARCH_PARSE_ARGS Value is outside acceptable bounds\r\n", []string{"SET", "MINPREFIX", "0"}},
		{"+OK\r\n", []string{"SET", "MINPREFIX", "3"}},
		{"*1\r\n*2\r\n+MINPREFIX\r\n$1\r\n3\r\n", []string{"GET", "MINPREFIX"}},
		{"-SEARCH_OPTION_BAD Not modifiable at runtime\r\n", []string{"SET", "EXTLOAD", "x"}},
		{"-SEARCH_OPTION_INVALID Invalid option\r\n", []string{"SET", "NOSUCH", "1"}},
		{"-SEARCH_PARSE_ARGS Expected an argument, but none provided\r\n", []string{"SET", "TIMEOUT"}},
		{"+EXCESSARGS\r\n", []string{"SET", "TIMEOUT", "500", "2"}},
		{"+OK\r\n", []string{"SET", "MAXSEARCHRESULTS", "-1"}},
		{"*1\r\n*2\r\n+MAXSEARCHRESULTS\r\n$9\r\nunlimited\r\n", []string{"GET", "MAXSEARCHRESULTS"}},
		{"+OK\r\n", []string{"SET", "MAXSEARCHRESULTS", "1000000"}},
		{"-SEARCH_VALUE_BAD Default dialect version cannot be higher than 4\r\n", []string{"SET", "DEFAULT_DIALECT", "5"}},
		{"-SEARCH_SYNTAX Minimum stem length cannot be lower than 2\r\n", []string{"SET", "MINSTEMLEN", "1"}},
		{"*1\r\n*5\r\n+TIMEOUT\r\n+Description\r\n+Query (search) timeout\r\n+Value\r\n$3\r\n500\r\n", []string{"HELP", "TIMEOUT"}},
		{"*0\r\n", []string{"GET", "NOSUCH"}},
		{"-ERR unknown subcommand 'FOO'. Try FT.CONFIG HELP.\r\n", []string{"FOO", "BAR"}},
		{"-ERR wrong number of arguments for 'FT.CONFIG|GET' command\r\n", []string{"GET"}},
	} {
		h.expect(c.want, append([]string{"FT.CONFIG"}, c.args...)...)
	}
	h.expect("-SEARCH_LIMIT_OVER LIMIT exceeds maximum of 1000000\r\n", "FT.SEARCH", "i", "*", "LIMIT", "0", "2000000")
	h.expect("-SEARCH_LIMIT_OVER OFFSET exceeds maximum of 1000000\r\n", "FT.SEARCH", "i", "*", "LIMIT", "1000001", "1")

	// The default dialect decides how a query parses; Redis' is 1.
	h.expect("*1\r\n*2\r\n+DEFAULT_DIALECT\r\n$1\r\n1\r\n", "FT.CONFIG", "GET", "DEFAULT_DIALECT")
	h.expect("$66\r\nINTERSECT {\n  UNION {\n    w\n    +w(expanded)\n  }\n  PREFIX{hel*}\n}\n\r\n", "FT.EXPLAIN", "i", "w'hel*'")
	h.expect("+OK\r\n", "FT.CONFIG", "SET", "DEFAULT_DIALECT", "2")
	h.expect("$15\r\nWILDCARD{hel*}\n\r\n", "FT.EXPLAIN", "i", "w'hel*'")
}

func TestFTAdminVariants(t *testing.T) {
	h := newCursorHarness(t)
	for _, c := range []struct {
		want string
		args []string
	}{
		{"*5\r\n+UNION {\r\n+  hello\r\n+  +hello(expanded)\r\n+}\r\n+\r\n", []string{"FT.EXPLAINCLI", "i", "hello"}},
		{"-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", []string{"FT.EXPLAINCLI", "nosuch", "hello"}},
		{"*2\r\n*6\r\n$1\r\nt\r\n$5\r\nhello\r\n$1\r\nn\r\n$1\r\n2\r\n$1\r\ng\r\n$1\r\nb\r\n$-1\r\n", []string{"FT.MGET", "i", "d:2", "d:9"}},
		{"-ERR wrong number of arguments for 'FT.MGET' command\r\n", []string{"FT.MGET", "i"}},
		{"+OK\r\n", []string{"FT._CREATEIFNX", "i", "ON", "HASH", "SCHEMA", "t", "TEXT"}},
		{"+OK\r\n", []string{"FT._CREATEIFNX", "j", "ON", "HASH", "PREFIX", "1", "e:", "SCHEMA", "t", "TEXT"}},
		{"+OK\r\n", []string{"FT._ALIASADDIFNX", "al", "i"}},
		{"+OK\r\n", []string{"FT._ALIASADDIFNX", "al", "i"}},
		{"-SEARCH_INDEX_EXISTS Alias already exists\r\n", []string{"FT._ALIASADDIFNX", "al", "j"}},
		{"+OK\r\n", []string{"FT._ALIASDELIFX", "al"}},
		{"+OK\r\n", []string{"FT._ALIASDELIFX", "al"}},
		{"+OK\r\n", []string{"FT._ALTERIFNX", "i", "SCHEMA", "ADD", "x", "TEXT"}},
		{"+OK\r\n", []string{"FT._ALTERIFNX", "i", "SCHEMA", "ADD", "x", "TEXT"}},
		{"+OK\r\n", []string{"FT._DROPINDEXIFX", "j"}},
		{"+OK\r\n", []string{"FT._DROPINDEXIFX", "j"}},
		{"+OK\r\n", []string{"FT.DROP", "i", "KEEPDOCS"}},
		{":1\r\n", []string{"EXISTS", "d:1"}},
		{"+OK\r\n", []string{"FT.CREATE", "i", "ON", "HASH", "PREFIX", "1", "d:", "SCHEMA", "t", "TEXT"}},
		{"+OK\r\n", []string{"FT.DROP", "i"}},
		{":0\r\n", []string{"EXISTS", "d:1"}},
		{"-SEARCH_INDEX_NOT_FOUND Index not found: nosuch\r\n", []string{"FT.DROP", "nosuch"}},
	} {
		h.expect(c.want, c.args...)
	}
}

// Module commands are described, and grouped in ACL categories, as Redis
// 8.2 does with its bundled modules.
func TestModuleCommandsFollowRedis8(t *testing.T) {
	r := newMemAcctRouter()
	RegisterServerCommands(r)
	RegisterSearchCommands(r)
	RegisterJSONCommands(r)
	RegisterStringCommands(r)
	s := store.NewStore()
	run := func(args ...string) string { return memAcctRun(r, s, nil, args...) }
	defer run("ACL", "DELUSER", "modtest")
	for _, c := range []struct {
		want string
		args []string
	}{
		// A module command's subcommand, as Redis 8.12 resolves it.
		{"*1\r\n*10\r\n$13\r\nFT.CONFIG|GET\r\n:-3\r\n*2\r\n+readonly\r\n+module\r\n:0\r\n:0\r\n:0\r\n*0\r\n*1\r\n$10\r\ndont_cache\r\n*0\r\n*0\r\n", []string{"COMMAND", "INFO", "ft.config|get"}},
		{"*1\r\n$-1\r\n", []string{"COMMAND", "INFO", "FT.CONFIG|NOSUCH"}},
		{"*1\r\n*10\r\n$9\r\nFT.SEARCH\r\n:-3\r\n*2\r\n+readonly\r\n+module\r\n:0\r\n:0\r\n:0\r\n*2\r\n+@read\r\n+@search\r\n*1\r\n$10\r\ndont_cache\r\n*0\r\n*0\r\n", []string{"COMMAND", "INFO", "ft.search"}},
		{"*2\r\n$9\r\nFT.SEARCH\r\n*14\r\n$7\r\nsummary\r\n$79\r\nSearches the index with a textual query, returning either documents or just ids\r\n$5\r\nsince\r\n$5\r\n1.0.0\r\n$5\r\ngroup\r\n$6\r\nmodule\r\n$10\r\ncomplexity\r\n$4\r\nO(N)\r\n$6\r\nmodule\r\n$6\r\nsearch\r\n$7\r\nhistory\r\n*1\r\n*2\r\n$5\r\n2.0.0\r\n$49\r\nDeprecated `WITHPAYLOADS` and `PAYLOAD` arguments\r\n$9\r\narguments\r\n*27\r\n*8\r\n$4\r\nname\r\n$5\r\nindex\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\nindex\r\n$7\r\nsummary\r\n$77\r\nSpecifies the name of the index. The index must be created using `FT.CREATE`.\r\n*8\r\n$4\r\nname\r\n$5\r\nquery\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\nquery\r\n$7\r\nsummary\r\n$55\r\nSpecifies the query to profile and analyze performance.\r\n*12\r\n$4\r\nname\r\n$9\r\nnocontent\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$9\r\nnocontent\r\n$5\r\ntoken\r\n$9\r\nNOCONTENT\r\n$7\r\nsummary\r\n$75\r\nReturns only the document IDs in the search results, excluding the content.\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*12\r\n$4\r\nname\r\n$8\r\nverbatim\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$8\r\nverbatim\r\n$5\r\ntoken\r\n$8\r\nVERBATIM\r\n$7\r\nsummary\r\n$73\r\nSearches using the exact query terms without stemming or query expansion.\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$11\r\nnostopwords\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$11\r\nnostopwords\r\n$5\r\ntoken\r\n$11\r\nNOSTOPWORDS\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*12\r\n$4\r\nname\r\n$10\r\nwithscores\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$10\r\nwithscores\r\n$5\r\ntoken\r\n$10\r\nWITHSCORES\r\n$7\r\nsummary\r\n$68\r\nIncludes the relative scores of each document in the search results.\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$12\r\nwithpayloads\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$12\r\nwithpayloads\r\n$5\r\ntoken\r\n$12\r\nWITHPAYLOADS\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*12\r\n$4\r\nname\r\n$12\r\nwithsortkeys\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$12\r\nwithsortkeys\r\n$5\r\ntoken\r\n$12\r\nWITHSORTKEYS\r\n$7\r\nsummary\r\n$56\r\nReturns the sorting key value alongside the document ID.\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$6\r\nfilter\r\n$4\r\ntype\r\n$5\r\nblock\r\n$7\r\nsummary\r\n$109\r\nApplies a numeric range filter to restrict results to documents with field values within the specified range.\r\n$5\r\nflags\r\n*2\r\n+optional\r\n+multiple\r\n$9\r\narguments\r\n*3\r\n*8\r\n$4\r\nname\r\n$13\r\nnumeric_field\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$13\r\nnumeric_field\r\n$5\r\ntoken\r\n$6\r\nFILTER\r\n*6\r\n$4\r\nname\r\n$3\r\nmin\r\n$4\r\ntype\r\n$6\r\ndouble\r\n$12\r\ndisplay_text\r\n$3\r\nmin\r\n*6\r\n$4\r\nname\r\n$3\r\nmax\r\n$4\r\ntype\r\n$6\r\ndouble\r\n$12\r\ndisplay_text\r\n$3\r\nmax\r\n*8\r\n$4\r\nname\r\n$10\r\ngeo_filter\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*2\r\n+optional\r\n+multiple\r\n$9\r\narguments\r\n*5\r\n*8\r\n$4\r\nname\r\n$9\r\ngeo_field\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$9\r\ngeo_field\r\n$5\r\ntoken\r\n$9\r\nGEOFILTER\r\n*6\r\n$4\r\nname\r\n$3\r\nlon\r\n$4\r\ntype\r\n$6\r\ndouble\r\n$12\r\ndisplay_text\r\n$3\r\nlon\r\n*6\r\n$4\r\nname\r\n$3\r\nlat\r\n$4\r\ntype\r\n$6\r\ndouble\r\n$12\r\ndisplay_text\r\n$3\r\nlat\r\n*6\r\n$4\r\nname\r\n$6\r\nradius\r\n$4\r\ntype\r\n$6\r\ndouble\r\n$12\r\ndisplay_text\r\n$6\r\nradius\r\n*6\r\n$4\r\nname\r\n$11\r\nradius_type\r\n$4\r\ntype\r\n$5\r\noneof\r\n$9\r\narguments\r\n*4\r\n*8\r\n$4\r\nname\r\n$1\r\nm\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$1\r\nm\r\n$5\r\ntoken\r\n$1\r\nm\r\n*8\r\n$4\r\nname\r\n$2\r\nkm\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$2\r\nkm\r\n$5\r\ntoken\r\n$2\r\nkm\r\n*8\r\n$4\r\nname\r\n$2\r\nmi\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$2\r\nmi\r\n$5\r\ntoken\r\n$2\r\nmi\r\n*8\r\n$4\r\nname\r\n$2\r\nft\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$2\r\nft\r\n$5\r\ntoken\r\n$2\r\nft\r\n*8\r\n$4\r\nname\r\n$7\r\nin_keys\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*2\r\n*8\r\n$4\r\nname\r\n$5\r\ncount\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\ncount\r\n$5\r\ntoken\r\n$6\r\nINKEYS\r\n*8\r\n$4\r\nname\r\n$3\r\nkey\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$3\r\nkey\r\n$5\r\nflags\r\n*1\r\n+multiple\r\n*8\r\n$4\r\nname\r\n$9\r\nin_fields\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*2\r\n*8\r\n$4\r\nname\r\n$5\r\ncount\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\ncount\r\n$5\r\ntoken\r\n$8\r\nINFIELDS\r\n*10\r\n$4\r\nname\r\n$5\r\nfield\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\nfield\r\n$7\r\nsummary\r\n$58\r\nSpecifies a field in the index schema with its properties.\r\n$5\r\nflags\r\n*1\r\n+multiple\r\n*8\r\n$4\r\nname\r\n$6\r\nreturn\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*2\r\n*8\r\n$4\r\nname\r\n$5\r\ncount\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\ncount\r\n$5\r\ntoken\r\n$6\r\nRETURN\r\n*8\r\n$4\r\nname\r\n$11\r\nidentifiers\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+multiple\r\n$9\r\narguments\r\n*2\r\n*6\r\n$4\r\nname\r\n$10\r\nidentifier\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$10\r\nidentifier\r\n*10\r\n$4\r\nname\r\n$8\r\nproperty\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$8\r\nproperty\r\n$5\r\ntoken\r\n$2\r\nAS\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$9\r\nsummarize\r\n$4\r\ntype\r\n$5\r\nblock\r\n$7\r\nsummary\r\n$145\r\nSplits a field into contextual fragments surrounding the found terms. Note: SUMMARIZE is not supported for JSON fields with multi-value JSONPath.\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*5\r\n*8\r\n$4\r\nname\r\n$9\r\nsummarize\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$9\r\nsummarize\r\n$5\r\ntoken\r\n$9\r\nSUMMARIZE\r\n*8\r\n$4\r\nname\r\n$6\r\nfields\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*2\r\n*8\r\n$4\r\nname\r\n$5\r\ncount\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\ncount\r\n$5\r\ntoken\r\n$6\r\nFIELDS\r\n*10\r\n$4\r\nname\r\n$5\r\nfield\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\nfield\r\n$7\r\nsummary\r\n$58\r\nSpecifies a field in the index schema with its properties.\r\n$5\r\nflags\r\n*1\r\n+multiple\r\n*10\r\n$4\r\nname\r\n$3\r\nnum\r\n$4\r\ntype\r\n$7\r\ninteger\r\n$12\r\ndisplay_text\r\n$3\r\nnum\r\n$5\r\ntoken\r\n$5\r\nFRAGS\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$8\r\nfragsize\r\n$4\r\ntype\r\n$7\r\ninteger\r\n$12\r\ndisplay_text\r\n$8\r\nfragsize\r\n$5\r\ntoken\r\n$3\r\nLEN\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$9\r\nseparator\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$9\r\nseparator\r\n$5\r\ntoken\r\n$9\r\nSEPARATOR\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$9\r\nhighlight\r\n$4\r\ntype\r\n$5\r\nblock\r\n$7\r\nsummary\r\n$152\r\nHighlights terms in the search results, with customizable tags for emphasis. Note: HIGHLIGHT is not supported for JSON fields with multi-value JSONPath.\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*3\r\n*10\r\n$4\r\nname\r\n$9\r\nhighlight\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$9\r\nhighlight\r\n$5\r\ntoken\r\n$9\r\nHIGHLIGHT\r\n$7\r\nsummary\r\n$76\r\nHighlights terms in the search results, with customizable tags for emphasis.\r\n*8\r\n$4\r\nname\r\n$6\r\nfields\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*2\r\n*8\r\n$4\r\nname\r\n$5\r\ncount\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\ncount\r\n$5\r\ntoken\r\n$6\r\nFIELDS\r\n*10\r\n$4\r\nname\r\n$5\r\nfield\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\nfield\r\n$7\r\nsummary\r\n$58\r\nSpecifies a field in the index schema with its properties.\r\n$5\r\nflags\r\n*1\r\n+multiple\r\n*8\r\n$4\r\nname\r\n$4\r\ntags\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*3\r\n*8\r\n$4\r\nname\r\n$4\r\ntags\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$4\r\ntags\r\n$5\r\ntoken\r\n$4\r\nTAGS\r\n*6\r\n$4\r\nname\r\n$4\r\nopen\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$4\r\nopen\r\n*6\r\n$4\r\nname\r\n$5\r\nclose\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\nclose\r\n*10\r\n$4\r\nname\r\n$4\r\nslop\r\n$4\r\ntype\r\n$7\r\ninteger\r\n$12\r\ndisplay_text\r\n$4\r\nslop\r\n$5\r\ntoken\r\n$4\r\nSLOP\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*12\r\n$4\r\nname\r\n$7\r\ntimeout\r\n$4\r\ntype\r\n$7\r\ninteger\r\n$12\r\ndisplay_text\r\n$7\r\ntimeout\r\n$5\r\ntoken\r\n$7\r\nTIMEOUT\r\n$7\r\nsummary\r\n$65\r\nSets a time limit for query execution, specified in milliseconds.\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$7\r\ninorder\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$7\r\ninorder\r\n$5\r\ntoken\r\n$7\r\nINORDER\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*12\r\n$4\r\nname\r\n$8\r\nlanguage\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$8\r\nlanguage\r\n$5\r\ntoken\r\n$8\r\nLANGUAGE\r\n$7\r\nsummary\r\n$97\r\nSpecifies the default language for full-text search, influencing stemming and stop-word behavior.\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$8\r\nexpander\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$8\r\nexpander\r\n$5\r\ntoken\r\n$8\r\nEXPANDER\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$6\r\nscorer\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$6\r\nscorer\r\n$5\r\ntoken\r\n$6\r\nSCORER\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$12\r\nexplainscore\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$12\r\nexplainscore\r\n$5\r\ntoken\r\n$12\r\nEXPLAINSCORE\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*10\r\n$4\r\nname\r\n$7\r\npayload\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$7\r\npayload\r\n$5\r\ntoken\r\n$7\r\nPAYLOAD\r\n$5\r\nflags\r\n*1\r\n+optional\r\n*8\r\n$4\r\nname\r\n$6\r\nsortby\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*2\r\n*8\r\n$4\r\nname\r\n$6\r\nsortby\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$6\r\nsortby\r\n$5\r\ntoken\r\n$6\r\nSORTBY\r\n*8\r\n$4\r\nname\r\n$5\r\norder\r\n$4\r\ntype\r\n$5\r\noneof\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*2\r\n*8\r\n$4\r\nname\r\n$3\r\nasc\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$3\r\nasc\r\n$5\r\ntoken\r\n$3\r\nASC\r\n*8\r\n$4\r\nname\r\n$4\r\ndesc\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$4\r\ndesc\r\n$5\r\ntoken\r\n$4\r\nDESC\r\n*8\r\n$4\r\nname\r\n$5\r\nlimit\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*3\r\n*8\r\n$4\r\nname\r\n$5\r\nlimit\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$5\r\nlimit\r\n$5\r\ntoken\r\n$5\r\nLIMIT\r\n*6\r\n$4\r\nname\r\n$6\r\noffset\r\n$4\r\ntype\r\n$7\r\ninteger\r\n$12\r\ndisplay_text\r\n$6\r\noffset\r\n*6\r\n$4\r\nname\r\n$3\r\nnum\r\n$4\r\ntype\r\n$7\r\ninteger\r\n$12\r\ndisplay_text\r\n$3\r\nnum\r\n*8\r\n$4\r\nname\r\n$6\r\nparams\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+optional\r\n$9\r\narguments\r\n*3\r\n*8\r\n$4\r\nname\r\n$6\r\nparams\r\n$4\r\ntype\r\n$10\r\npure-token\r\n$12\r\ndisplay_text\r\n$6\r\nparams\r\n$5\r\ntoken\r\n$6\r\nPARAMS\r\n*6\r\n$4\r\nname\r\n$5\r\nnargs\r\n$4\r\ntype\r\n$7\r\ninteger\r\n$12\r\ndisplay_text\r\n$5\r\nnargs\r\n*8\r\n$4\r\nname\r\n$6\r\nvalues\r\n$4\r\ntype\r\n$5\r\nblock\r\n$5\r\nflags\r\n*1\r\n+multiple\r\n$9\r\narguments\r\n*2\r\n*6\r\n$4\r\nname\r\n$4\r\nname\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$4\r\nname\r\n*6\r\n$4\r\nname\r\n$5\r\nvalue\r\n$4\r\ntype\r\n$6\r\nstring\r\n$12\r\ndisplay_text\r\n$5\r\nvalue\r\n*14\r\n$4\r\nname\r\n$7\r\ndialect\r\n$4\r\ntype\r\n$7\r\ninteger\r\n$12\r\ndisplay_text\r\n$7\r\ndialect\r\n$5\r\ntoken\r\n$7\r\nDIALECT\r\n$7\r\nsummary\r\n$42\r\nSets the query dialect version to be used.\r\n$5\r\nsince\r\n$5\r\n2.4.3\r\n$5\r\nflags\r\n*1\r\n+optional\r\n", []string{"COMMAND", "DOCS", "FT.SEARCH"}},
		{"*2\r\n$9\r\nFT.SEARCH\r\n$13\r\nFT.SPELLCHECK\r\n", []string{"COMMAND", "LIST", "FILTERBY", "PATTERN", "ft.s[ep]*"}},
		{"+OK\r\n", []string{"ACL", "SETUSER", "modtest", "on", "nopass", "+@search", "+@read", "~*"}},
		{"+OK\r\n", []string{"ACL", "DRYRUN", "modtest", "FT.SEARCH", "idx", "hello"}},
		{"+OK\r\n", []string{"ACL", "DRYRUN", "modtest", "JSON.GET", "doc"}},
		{"$56\r\nUser modtest has no permissions to run the 'set' command\r\n", []string{"ACL", "DRYRUN", "modtest", "SET", "k", "v"}},
	} {
		if got := run(c.args...); got != c.want {
			t.Errorf("%v = %q, want %q", c.args, got, c.want)
		}
	}
	if got := run("COMMAND", "DOCS", "FT.CURSOR|READ"); !strings.HasPrefix(got, "*2\r\n$14\r\nFT.CURSOR|READ\r\n*12\r\n$7\r\nsummary\r\n$19\r\nReads from a cursor\r\n") {
		t.Errorf("COMMAND DOCS FT.CURSOR|READ = %q", got)
	}
}
