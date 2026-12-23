package command

import "testing"

// FT.SUGADD and FT.SUGGET read their arguments, and suggestions with
// infinite and NaN scores order, as RediSearch 8.2 does; a module's doubles
// are replied as Redis' addReplyDouble formats them (the replies are Redis
// 8.2's). TRIM is left out: when it trims, Redis 8.2 frees memory it does
// not own and crashes later.
func TestSuggestFindings(t *testing.T) {
	h := newSearchHarness(t)
	RegisterSuggestCommands(h.router)
	RegisterStatsCommands(h.router)
	// a score is read as Redis' string2d reads it: no overflow, NaN or spaces; hex and inf are numbers
	h.expect("-ERR invalid score\r\n", "FT.SUGADD", "s", "a", "1e400")
	h.expect("-ERR invalid score\r\n", "FT.SUGADD", "s", "a", "nan")
	h.expect("-ERR invalid score\r\n", "FT.SUGADD", "s", "a", " 1")
	h.expect("-ERR invalid score\r\n", "FT.SUGADD", "s", "a", "1 ")
	h.expect(":1\r\n", "FT.SUGADD", "s", "a", "0x10")
	h.expect(":2\r\n", "FT.SUGADD", "s", "b", "4e-320")
	h.expect("-ERR invalid score\r\n", "FT.SUGADD", "s", "c", "1e-400")
	h.expect(":3\r\n", "FT.SUGADD", "s", "hello", "inf")
	h.expect("*6\r\n$5\r\nhello\r\n$3\r\ninf\r\n$1\r\na\r\n$18\r\n11.313708305358887\r\n$1\r\nb\r\n$1\r\n0\r\n", "FT.SUGGET", "s", "", "WITHSCORES")
	// MAX reads a number that is not an integer and cuts it (ArgsCursor's COALESCE)
	h.expect(":1\r\n", "FT.SUGADD", "m", "help", "1")
	h.expect(":2\r\n", "FT.SUGADD", "m", "hello", "2")
	h.expect(":3\r\n", "FT.SUGADD", "m", "hell", "3")
	h.expect(":4\r\n", "FT.SUGADD", "m", "helium", "4")
	h.expect("*2\r\n$4\r\nhell\r\n$6\r\nhelium\r\n", "FT.SUGGET", "m", "hel", "MAX", "2.9")
	h.expect("*3\r\n$4\r\nhell\r\n$6\r\nhelium\r\n$5\r\nhello\r\n", "FT.SUGGET", "m", "hel", "MAX", "0x3")
	h.expect("*4\r\n$4\r\nhell\r\n$6\r\nhelium\r\n$5\r\nhello\r\n$4\r\nhelp\r\n", "FT.SUGGET", "m", "hel", "MAX", "1e1")
	h.expect("*2\r\n$4\r\nhell\r\n$6\r\nhelium\r\n", "FT.SUGGET", "m", "hel", "MAX", "+2")
	h.expect("-SEARCH_PARSE_ARGS MAX: Could not convert argument to expected type\r\n", "FT.SUGGET", "m", "hel", "MAX", " 2")
	h.expect("-SEARCH_PARSE_ARGS MAX: Could not convert argument to expected type\r\n", "FT.SUGGET", "m", "hel", "MAX", "0.5")
	h.expect("-SEARCH_PARSE_ARGS MAX: Value is outside acceptable bounds\r\n", "FT.SUGGET", "m", "hel", "MAX", "-1")
	h.expect("-SEARCH_PARSE_ARGS MAX: Could not convert argument to expected type\r\n", "FT.SUGGET", "m", "hel", "MAX", "x")
	// inf plus -inf is a NaN score, replied as nan; a NaN best child score orders and prunes as RediSearch's MAX and qsort leave it
	h.expect(":1\r\n", "FT.SUGADD", "n", "he", "inf")
	h.expect(":1\r\n", "FT.SUGADD", "n", "he", "-inf", "INCR")
	h.expect(":2\r\n", "FT.SUGADD", "n", "help", "0.0001")
	h.expect("*4\r\n$2\r\nhe\r\n$10\r\n2147483648\r\n$4\r\nhelp\r\n$20\r\n5.773502562078647e-5\r\n", "FT.SUGGET", "n", "he", "WITHSCORES")
	h.expect(":0\r\n", "FT.SUGDEL", "n", "helloworld")
	h.expect("*4\r\n$2\r\nhe\r\n$10\r\n2147483648\r\n$4\r\nhelp\r\n$20\r\n5.773502562078647e-5\r\n", "FT.SUGGET", "n", "he", "FUZZY", "WITHSCORES")
	h.expect("*4\r\n$2\r\nhe\r\n$3\r\nnan\r\n$4\r\nhelp\r\n$20\r\n4.999999873689376e-5\r\n", "FT.SUGGET", "n", "h", "WITHSCORES")
	h.expect(":3\r\n", "FT.SUGADD", "n", "hex", "-inf")
	h.expect(":4\r\n", "FT.SUGADD", "n", "hey", "5")
	h.expect(":0\r\n", "FT.SUGDEL", "n", "hez")
	h.expect("*8\r\n$2\r\nhe\r\n$10\r\n2147483648\r\n$3\r\nhey\r\n$17\r\n3.535533905029297\r\n$4\r\nhelp\r\n$20\r\n5.773502562078647e-5\r\n$3\r\nhex\r\n$4\r\n-inf\r\n", "FT.SUGGET", "n", "he", "WITHSCORES", "MAX", "10")
	h.expect("*8\r\n$2\r\nhe\r\n$3\r\nnan\r\n$3\r\nhey\r\n$17\r\n2.886751413345337\r\n$4\r\nhelp\r\n$20\r\n4.999999873689376e-5\r\n$3\r\nhex\r\n$4\r\n-inf\r\n", "FT.SUGGET", "n", "h", "FUZZY", "WITHSCORES", "MAX", "10")
	// a module's doubles are replied as addReplyDouble formats them: integral values below 2^62 in full
	h.expect("+OK\r\n", "TDIGEST.CREATE", "t")
	h.expect("$3\r\nnan\r\n", "TDIGEST.MAX", "t")
	h.expect("+OK\r\n", "TDIGEST.ADD", "t", "1e17", "123456789012345678", "-5e18", "1e300")
	h.expect("*4\r\n$6\r\n-5e+18\r\n$18\r\n100000000000000000\r\n$18\r\n123456789012345680\r\n$6\r\n1e+300\r\n", "TDIGEST.QUANTILE", "t", "0", "0.3", "0.5", "1")
	h.expect("*4\r\n$6\r\n-5e+18\r\n$18\r\n100000000000000000\r\n$18\r\n123456789012345680\r\n$3\r\ninf\r\n", "TDIGEST.BYRANK", "t", "0", "1", "2", "9")
	h.expect("$6\r\n-5e+18\r\n", "TDIGEST.MIN", "t")
}
