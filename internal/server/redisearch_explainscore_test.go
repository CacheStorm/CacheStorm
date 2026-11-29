package server

import "testing"

// explainScoreCases are FT.SEARCH ... WITHSCORES EXPLAINSCORE replies of
// RediSearch 8.2.13 (Redis 8.2) over explainScoreDocs: each scorer's
// explanation tree, for terms, intersections, unions, negation, optional
// terms, prefixes, numeric ranges, tags and the wildcard.
var explainScoreCases = []struct {
	proto int
	args  []string
	want  string
}{
	{2, []string{"FT.SEARCH", "exs", "hello world", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT"}, "[:2 $exs:1 [$0.861330576210894 [+Final BM25 : words BM25 0.86 * document score 1.00 [[+(Weight 1.00 * children BM25 0.86) [+world: (0.64 = Weight 1.00 * IDF 0.47 * (F 2.00 * (k1 1.2 + 1)) / (F 2.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 7 / Average Doc Len 6.67))) +hello: (0.22 = Weight 1.00 * IDF 0.13 * (F 4.00 * (k1 1.2 + 1)) / (F 4.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 7 / Average Doc Len 6.67)))]]]]] $exs:3 [$0.7856669742497366 [+Final BM25 : words BM25 0.79 * document score 1.00 [[+(Weight 1.00 * children BM25 0.79) [+world: (0.61 = Weight 1.00 * IDF 0.47 * (F 2.00 * (k1 1.2 + 1)) / (F 2.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 8 / Average Doc Len 6.67))) +hello: (0.17 = Weight 1.00 * IDF 0.13 * (F 2.00 * (k1 1.2 + 1)) / (F 2.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 8 / Average Doc Len 6.67)))]]]]]]"},
	{2, []string{"FT.SEARCH", "exs", "hello world", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "TFIDF"}, "[:2 $exs:1 [$1.5 [+Final TFIDF : words TFIDF 6.00 * document score 1.00 / norm 4 / slop 1 [[+(Weight 1.00 * total children TFIDF 6.00) [+(TFIDF 2.00 = Weight 1.00 * TF 2 * IDF 1.00) +(TFIDF 4.00 = Weight 1.00 * TF 4 * IDF 1.00)]]]]] $exs:3 [$1 [+Final TFIDF : words TFIDF 4.00 * document score 1.00 / norm 2 / slop 2 [[+(Weight 1.00 * total children TFIDF 4.00) [+(TFIDF 2.00 = Weight 1.00 * TF 2 * IDF 1.00) +(TFIDF 2.00 = Weight 1.00 * TF 2 * IDF 1.00)]]]]]]"},
	{2, []string{"FT.SEARCH", "exs", "hello|bar", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "DISMAX"}, "[:3 $exs:1 [$4 [+4.00 = Weight 1.00 * children DISMAX 4.00 [+DISMAX 4.00 = Weight 1.00 * Frequency 4]]] $exs:2 [$3 [+3.00 = Weight 1.00 * children DISMAX 3.00 [+DISMAX 3.00 = Weight 1.00 * Frequency 3 +DISMAX 1.00 = Weight 1.00 * Frequency 1]]] $exs:3 [$2 [+2.00 = Weight 1.00 * children DISMAX 2.00 [+DISMAX 2.00 = Weight 1.00 * Frequency 2]]]]"},
	{2, []string{"FT.SEARCH", "exs", "hello -bar", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "BM25"}, "[:2 $exs:1 [$0.46511626918401433 [+Final BM25 : words BM25 0.47 * document score 1.00 / slop 1 [[+(Weight 1.00 * children BM25 0.47) [+(0.47 = Weight 1.00 * IDF 1.00 * F 4 / (F 4 + k1 1.2 * (1 - b 0.5 + b 0.5 * Average Len 6.67))) +Frequency 0 -> value 0]]]]] $exs:3 [$0.3030302946378525 [+Final BM25 : words BM25 0.30 * document score 1.00 / slop 1 [[+(Weight 1.00 * children BM25 0.30) [+(0.30 = Weight 1.00 * IDF 1.00 * F 2 / (F 2 + k1 1.2 * (1 - b 0.5 + b 0.5 * Average Len 6.67))) +Frequency 0 -> value 0]]]]]]"},
	{2, []string{"FT.SEARCH", "exs", "hel*", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "BM25STD.NORM"}, "[:3 $exs:1 [$1 [+Final BM25STD.NORM: 1.00 = Original Score: 0.22 / Max Score: 0.22 [[+(Weight 1.00 * children BM25 0.22) [+hello: (0.22 = Weight 1.00 * IDF 0.13 * (F 4.00 * (k1 1.2 + 1)) / (F 4.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 7 / Average Doc Len 6.67)))]]]]] $exs:2 [$0.9896226411982195 [+Final BM25STD.NORM: 0.99 = Original Score: 0.22 / Max Score: 0.22 [[+(Weight 1.00 * children BM25 0.22) [+hello: (0.22 = Weight 1.00 * IDF 0.13 * (F 3.00 * (k1 1.2 + 1)) / (F 3.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 5 / Average Doc Len 6.67)))]]]]] $exs:3 [$0.7758875686950133 [+Final BM25STD.NORM: 0.78 = Original Score: 0.17 / Max Score: 0.22 [[+(Weight 1.00 * children BM25 0.17) [+hello: (0.17 = Weight 1.00 * IDF 0.13 * (F 2.00 * (k1 1.2 + 1)) / (F 2.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 8 / Average Doc Len 6.67)))]]]]]]"},
	{2, []string{"FT.SEARCH", "exs", "hello ~bar", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "BM25STD.TANH"}, "[:3 $exs:2 [$0.3172356801473722 [+Final Normalized BM25 : tanh(stretch factor 1/4 * Final BM25 1.31) [[+Final BM25 : words BM25 1.31 * document score 1.00 [[+(Weight 1.00 * children BM25 1.31) [+hello: (0.22 = Weight 1.00 * IDF 0.13 * (F 3.00 * (k1 1.2 + 1)) / (F 3.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 5 / Average Doc Len 6.67))) +bar: (1.09 = Weight 1.00 * IDF 0.98 * (F 1.00 * (k1 1.2 + 1)) / (F 1.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 5 / Average Doc Len 6.67)))]]]]]]] $exs:1 [$0.05595087915739647 [+Final Normalized BM25 : tanh(stretch factor 1/4 * Final BM25 0.22) [[+Final BM25 : words BM25 0.22 * document score 1.00 [[+(Weight 1.00 * children BM25 0.22) [+hello: (0.22 = Weight 1.00 * IDF 0.13 * (F 4.00 * (k1 1.2 + 1)) / (F 4.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 7 / Average Doc Len 6.67))) +Irrelevant token -> score is 0]]]]]]] $exs:3 [$0.04342964123633949 [+Final Normalized BM25 : tanh(stretch factor 1/4 * Final BM25 0.17) [[+Final BM25 : words BM25 0.17 * document score 1.00 [[+(Weight 1.00 * children BM25 0.17) [+hello: (0.17 = Weight 1.00 * IDF 0.13 * (F 2.00 * (k1 1.2 + 1)) / (F 2.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 8 / Average Doc Len 6.67))) +Irrelevant token -> score is 0]]]]]]]]"},
	{2, []string{"FT.SEARCH", "exs", "*", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "LIMIT", "0", "1"}, "[:3 $exs:2 [$1.1139240529250303 [+Final BM25 : words BM25 1.11 * document score 1.00 [+*: (1.11 = Weight 1.00 * IDF 1.00 * (F 1.00 * (k1 1.2 + 1)) / (F 1.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 5 / Average Doc Len 6.67)))]]]]"},
	{2, []string{"FT.SEARCH", "exs", "@n:[0 6]", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "TFIDF.DOCNORM"}, "[:1 $exs:1 [$0.14285714285714285 [+Final TFIDF : words TFIDF 1.00 * document score 1.00 / norm 7 / slop 1 [+(TFIDF 1.00 = Weight 1.00 * Frequency 1)]]]]"},
	{2, []string{"FT.SEARCH", "exs", "@g:{x}", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "TFIDF"}, "[:2 $exs:3 [$0.5 [+Final TFIDF : words TFIDF 1.00 * document score 1.00 / norm 2 / slop 1 [+(TFIDF 1.00 = Weight 1.00 * TF 1 * IDF 1.00)]]] $exs:1 [$0.25 [+Final TFIDF : words TFIDF 1.00 * document score 1.00 / norm 4 / slop 1 [+(TFIDF 1.00 = Weight 1.00 * TF 1 * IDF 1.00)]]]]"},
	{2, []string{"FT.SEARCH", "exs", "hello", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "DOCSCORE", "LIMIT", "0", "1"}, "[:3 $exs:1 [$1 +Document's score is 1.00]]"},
	{2, []string{"FT.SEARCH", "exs", "hello", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "HAMMING", "LIMIT", "0", "1"}, "[:3 $exs:1 [$0 +Payloads provided to scorer vary in length]]"},
	{2, []string{"FT.SEARCH", "exs0", "hello", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "TFIDF", "LIMIT", "0", "1"}, "[:2 $exs0:1 [$0 +Document score is 0]]"},
	{2, []string{"FT.SEARCH", "exs0", "hello", "WITHSCORES", "EXPLAINSCORE", "NOCONTENT", "SCORER", "DISMAX", "LIMIT", "0", "1"}, "[:2 $exs0:1 [$2 +DISMAX 2.00 = Weight 1.00 * Frequency 2]]"},
	{2, []string{"FT.SEARCH", "exs", "hello", "EXPLAINSCORE"}, "-EXPLAINSCORE must be accompanied with WITHSCORES"},
	{3, []string{"FT.SEARCH", "exs", "hello world", "WITHSCORES", "EXPLAINSCORE", "RETURN", "1", "n"}, "{+attributes:[] +format:+STRING +results:[{+id:$exs:1 +score:[,0.861330576210894 [+Final BM25 : words BM25 0.86 * document score 1.00 [[+(Weight 1.00 * children BM25 0.86) [+world: (0.64 = Weight 1.00 * IDF 0.47 * (F 2.00 * (k1 1.2 + 1)) / (F 2.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 7 / Average Doc Len 6.67))) +hello: (0.22 = Weight 1.00 * IDF 0.13 * (F 4.00 * (k1 1.2 + 1)) / (F 4.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 7 / Average Doc Len 6.67)))]]]]] +extra_attributes:{$n:$5} +values:[]} {+id:$exs:3 +score:[,0.7856669742497366 [+Final BM25 : words BM25 0.79 * document score 1.00 [[+(Weight 1.00 * children BM25 0.79) [+world: (0.61 = Weight 1.00 * IDF 0.47 * (F 2.00 * (k1 1.2 + 1)) / (F 2.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 8 / Average Doc Len 6.67))) +hello: (0.17 = Weight 1.00 * IDF 0.13 * (F 2.00 * (k1 1.2 + 1)) / (F 2.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 8 / Average Doc Len 6.67)))]]]]] +extra_attributes:{$n:$9} +values:[]}] +total_results::2 +warning:[]}"},
}

// TestFTSEARCHExplainScore checks EXPLAINSCORE against RediSearch 8.2's
// replies, and that a SCORE 0 index leaves DISMAX alone.
func TestFTSEARCHExplainScore(t *testing.T) {
	s := startReplServer(t, nil)
	for _, proto := range []int{2, 3} {
		c := dialRepl(t, s)
		if proto == 3 {
			c.do("HELLO", "3")
		}
		c.do("FT.DROPINDEX", "exs", "DD")
		c.do("FT.DROPINDEX", "exs0", "DD")
		c.do("FT.CREATE", "exs", "ON", "HASH", "PREFIX", "1", "exs:", "SCHEMA", "t", "TEXT", "WEIGHT", "2", "b", "TEXT", "n", "NUMERIC", "g", "TAG")
		c.do("FT.CREATE", "exs0", "ON", "HASH", "PREFIX", "1", "exs0:", "SCORE", "0", "SCHEMA", "t", "TEXT")
		c.do("HSET", "exs:1", "t", "hello world hello", "b", "foo", "n", "5", "g", "x")
		c.do("HSET", "exs:2", "t", "hello", "b", "hello bar baz", "n", "7", "g", "y")
		c.do("HSET", "exs:3", "t", "world peace and hello there", "b", "baz qux", "n", "9", "g", "x")
		c.do("HSET", "exs0:1", "t", "hello world hello")
		c.do("HSET", "exs0:2", "t", "hello")
		for _, tc := range explainScoreCases {
			if tc.proto != proto {
				continue
			}
			if got := typedReply(c.do(tc.args...)); got != tc.want {
				t.Errorf("RESP%d %q\n got %q\nwant %q", proto, tc.args, got, tc.want)
			}
		}
	}
}
