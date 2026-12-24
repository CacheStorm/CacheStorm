package server

import (
	"encoding/binary"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// typedReply renders a reply with its RESP types, execution_time masked:
// FT.HYBRID's is wall time.
func typedReply(v *resp.Value) string {
	switch v.Type {
	case resp.TypeSimpleString:
		return "+" + v.Str
	case resp.TypeError:
		return "-" + v.Err
	case resp.TypeInteger:
		return ":" + strconv.FormatInt(v.Int, 10)
	case resp.TypeBulkString:
		if v.IsNull {
			return "$-1"
		}
		return "$" + string(v.Bulk)
	case resp.TypeDouble:
		return "," + v.Str
	case resp.TypeNull:
		return "_"
	case resp.TypeMap:
		parts := make([]string, 0, len(v.Array)/2)
		for i := 0; i+1 < len(v.Array); i += 2 {
			k := typedReply(v.Array[i])
			if k == "+execution_time" {
				parts = append(parts, k+":<t>")
				continue
			}
			parts = append(parts, k+":"+typedReply(v.Array[i+1]))
		}
		return "{" + strings.Join(parts, " ") + "}"
	case resp.TypeArray:
		parts := make([]string, len(v.Array))
		for i, e := range v.Array {
			if i > 0 && typedReply(v.Array[i-1]) == "+execution_time" {
				parts[i] = "<t>"
				continue
			}
			parts[i] = typedReply(e)
		}
		return "[" + strings.Join(parts, " ") + "]"
	}
	return "?"
}

func hybridVec(x, y float32) string {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint32(b, math.Float32bits(x))
	binary.LittleEndian.PutUint32(b[4:], math.Float32bits(y))
	return string(b)
}

// TestFTHYBRID checks RediSearch's FT.HYBRID: the fused results of a text
// and a vector subquery (RRF and LINEAR), the vector clause's KNN, RANGE
// and FILTER, the steps after it, EXPLAINSCORE, and the errors, in RESP2
// and RESP3. The replies are Redis 8.12's (RediSearch 8.12.1).
func TestFTHYBRID(t *testing.T) {
	s := startReplServer(t, nil)
	for _, proto := range []int{2, 3} {
		c := dialRepl(t, s)
		if proto == 3 {
			c.do("HELLO", "3")
		}
		c.do("FT.DROPINDEX", "hyb_t")
		c.do("FT.CREATE", "hyb_t", "PREFIX", "1", "hyb_t:", "SKIPINITIALSCAN", "SCHEMA", "t", "TEXT", "n", "NUMERIC", "SORTABLE",
			"g", "TAG", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
		docs := [][]string{
			{"t", "red apple", "n", "1", "g", "a", "v", hybridVec(0, 0)},
			{"t", "green apple", "n", "2", "g", "b", "v", hybridVec(1, 0)},
			{"t", "red car", "n", "3", "g", "a", "v", hybridVec(0, 1)},
			{"t", "blue sky", "n", "4", "g", "c", "v", hybridVec(5, 5)},
			{"t", "apple pie", "n", "5", "g", "b", "v", hybridVec(.5, .5)},
			{"t", "green car", "n", "0", "g", "c", "v", hybridVec(1, 0)},
		}
		for i, d := range docs {
			c.do(append([]string{"HSET", "hyb_t:" + strconv.Itoa(i+1)}, d...)...)
		}
		for _, tc := range hybridCases {
			if tc.proto != proto {
				continue
			}
			if got := typedReply(c.do(tc.args...)); got != tc.want {
				t.Errorf("RESP%d %q\n got %q\nwant %q", proto, tc.args, got, tc.want)
			}
		}
	}
}

// TestFTHYBRIDRefusesCursors checks WITHCURSOR is a shard's argument: a
// client's FT.HYBRID refuses it, as Redis 8.12 does.
func TestFTHYBRIDRefusesCursors(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	c.do("FT.CREATE", "hyb_t", "PREFIX", "1", "hyb_t:", "SCHEMA", "t", "TEXT", "v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	c.do("HSET", "hyb_t:1", "t", "red apple", "v", hybridVec(0, 0))
	for _, extra := range [][]string{{"WITHCURSOR"}, {"WITHCURSOR", "COUNT", "2"}, {"WITHSCORES"}} {
		args := append([]string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q"}, extra...)
		args = append(args, "PARAMS", "2", "q", hybridVec(0, 0))
		want := "-SEARCH_PARSE_ARGS " + extra[0] + ": Unknown argument"
		if got := typedReply(c.do(args...)); got != want {
			t.Errorf("%q = %q, want %q", extra, got, want)
		}
	}
}

var hybridCases = []struct {
	proto int
	args  []string
	want  string
}{
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $hyb_t:1 $__score $0.0327868852459] [$__key $hyb_t:2 $__score $0.0320020481311] [$__key $hyb_t:5 $__score $0.0320020481311] [$__key $hyb_t:3 $__score $0.015625] [$__key $hyb_t:6 $__score $0.0153846153846] [$__key $hyb_t:4 $__score $0.0151515151515]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "2", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $hyb_t:1 $__score $0.0327868852459] [$__key $hyb_t:2 $__score $0.0320020481311] [$__key $hyb_t:5 $__score $0.0320020481311] [$__key $hyb_t:3 $__score $0.015625] [$__key $hyb_t:6 $__score $0.0153846153846] [$__key $hyb_t:4 $__score $0.0151515151515]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "2", "K", "3", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :3 +results [[$__key $hyb_t:1 $__score $0.0327868852459] [$__key $hyb_t:2 $__score $0.0320020481311] [$__key $hyb_t:5 $__score $0.0320020481311]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "RANGE", "2", "RADIUS", "1.5", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :5 +results [[$__key $hyb_t:1 $__score $0.0327868852459] [$__key $hyb_t:2 $__score $0.0320020481311] [$__key $hyb_t:5 $__score $0.0320020481311] [$__key $hyb_t:3 $__score $0.015625] [$__key $hyb_t:6 $__score $0.0153846153846]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "RANGE", "2", "RADIUS", "1.5", "FILTER", "@n:[2 5]", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :4 +results [[$__key $hyb_t:2 $__score $0.032522474881] [$__key $hyb_t:5 $__score $0.031746031746] [$__key $hyb_t:1 $__score $0.016393442623] [$__key $hyb_t:3 $__score $0.0161290322581]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "3", "@n:[1 3]", "POLICY", "ADHOC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :4 +results [[$__key $hyb_t:1 $__score $0.0327868852459] [$__key $hyb_t:2 $__score $0.0322580645161] [$__key $hyb_t:3 $__score $0.015873015873] [$__key $hyb_t:5 $__score $0.015873015873]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "-@t:red", "YIELD_SCORE_AS", "d", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :5 +results [[$__key $hyb_t:5 $__score $0.032266458496 $d $0.666666666667] [$__key $hyb_t:2 $__score $0.0322580645161 $d $0.5] [$__key $hyb_t:1 $__score $0.016393442623] [$__key $hyb_t:6 $__score $0.015873015873 $d $0.5] [$__key $hyb_t:4 $__score $0.015625 $d $0.0196078431373]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "YIELD_SCORE_AS", "ts", "VSIM", "@v", "$q", "YIELD_SCORE_AS", "vs", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$ts $1.38629436112 $__key $hyb_t:1 $__score $0.0327868852459 $vs $1] [$ts $1.38629436112 $__key $hyb_t:2 $__score $0.0320020481311 $vs $0.5] [$ts $1.38629436112 $__key $hyb_t:5 $__score $0.0320020481311 $vs $0.666666666667] [$__key $hyb_t:3 $__score $0.015625 $vs $0.5] [$__key $hyb_t:6 $__score $0.0153846153846 $vs $0.5] [$__key $hyb_t:4 $__score $0.0151515151515 $vs $0.0196078431373]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "SCORER", "TFIDF", "YIELD_SCORE_AS", "s", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$s $2 $__key $hyb_t:1 $__score $0.0327868852459] [$s $2 $__key $hyb_t:2 $__score $0.0320020481311] [$s $2 $__key $hyb_t:5 $__score $0.0320020481311] [$__key $hyb_t:3 $__score $0.015625] [$__key $hyb_t:6 $__score $0.0153846153846] [$__key $hyb_t:4 $__score $0.0151515151515]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "@g:{a}", "YIELD_SCORE_AS", "s", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$s $0 $__key $hyb_t:1 $__score $0.0327868852459] [$s $0 $__key $hyb_t:3 $__score $0.0317540322581] [$__key $hyb_t:5 $__score $0.0161290322581] [$__key $hyb_t:2 $__score $0.015873015873] [$__key $hyb_t:6 $__score $0.0153846153846] [$__key $hyb_t:4 $__score $0.0151515151515]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "4", "CONSTANT", "1", "WINDOW", "3", "YIELD_SCORE_AS", "rrf", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :3 +results [[$__key $hyb_t:1 $rrf $1] [$__key $hyb_t:2 $rrf $0.583333333333] [$__key $hyb_t:5 $rrf $0.583333333333]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "4", "ALPHA", "0.5", "BETA", "0.5", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $hyb_t:1 $__score $1.19314718056] [$__key $hyb_t:5 $__score $1.02648051389] [$__key $hyb_t:2 $__score $0.94314718056] [$__key $hyb_t:3 $__score $0.25] [$__key $hyb_t:6 $__score $0.25] [$__key $hyb_t:4 $__score $0.00980392156863]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "0", "YIELD_SCORE_AS", "lin", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $hyb_t:1 $lin $1.11588830834] [$__key $hyb_t:5 $lin $0.882554975003] [$__key $hyb_t:2 $lin $0.765888308336] [$__key $hyb_t:3 $lin $0.35] [$__key $hyb_t:6 $lin $0.35] [$__key $hyb_t:4 $lin $0.0137254901961]] +warnings [] +execution_time <t>]"},
	// NOSORT gives the text subquery's documents, then the vector one's.
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "NOSORT", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $hyb_t:1 $__score $0.0327868852459] [$__key $hyb_t:2 $__score $0.0320020481311] [$__key $hyb_t:5 $__score $0.0320020481311] [$__key $hyb_t:3 $__score $0.015625] [$__key $hyb_t:6 $__score $0.0153846153846] [$__key $hyb_t:4 $__score $0.0151515151515]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LIMIT", "1", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $hyb_t:2 $__score $0.0320020481311] [$__key $hyb_t:5 $__score $0.0320020481311]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LIMIT", "0", "0", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "3", "@t", "AS", "title", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$title $red apple] [$title $green apple] [$title $apple pie] [$title $red car] [$title $green car] [$title $blue sky]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "*", "LIMIT", "0", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$t $red apple $n $1 $g $a $v $\x00\x00\x00\x00\x00\x00\x00\x00] [$t $green apple $n $2 $g $b $v $\x00\x00\x80?\x00\x00\x00\x00]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "2", "@n", "DESC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $hyb_t:6 $__score $0.0153846153846] [$__key $hyb_t:5 $__score $0.0320020481311] [$__key $hyb_t:4 $__score $0.0151515151515] [$__key $hyb_t:3 $__score $0.015625] [$__key $hyb_t:2 $__score $0.0320020481311] [$__key $hyb_t:1 $__score $0.0327868852459]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "2", "@t", "ASC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $hyb_t:5 $__score $0.0320020481311 $t $apple pie] [$__key $hyb_t:4 $__score $0.0151515151515 $t $blue sky] [$__key $hyb_t:2 $__score $0.0320020481311 $t $green apple] [$__key $hyb_t:6 $__score $0.0153846153846 $t $green car] [$__key $hyb_t:1 $__score $0.0327868852459 $t $red apple] [$__key $hyb_t:3 $__score $0.015625 $t $red car]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "@__score*100", "AS", "x", "FILTER", "@x>2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :3 +results [[$__key $hyb_t:1 $__score $0.0327868852459 $x $3.27868852459] [$__key $hyb_t:2 $__score $0.0320020481311 $x $3.20020481311] [$__key $hyb_t:5 $__score $0.0320020481311 $x $3.20020481311]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "upper(@__key)", "AS", "__key", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$__key $HYB_T:1 $__score $0.0327868852459] [$__key $HYB_T:2 $__score $0.0320020481311] [$__key $HYB_T:5 $__score $0.0320020481311] [$__key $HYB_T:3 $__score $0.015625] [$__key $HYB_T:6 $__score $0.0153846153846] [$__key $HYB_T:4 $__score $0.0151515151515]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "@n*2", "AS", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [] +warnings [+SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for n (POST PROCESSING)] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "@__key+1", "AS", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_EXPR Syntax error at offset 6 near '+1'"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "GROUPBY", "1", "@g", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@g", "ASC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :3 +results [[$g $a $c $2] [$g $b $c $2] [$g $c $c $2]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "1", "@n", "FORMAT", "EXPAND", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[$n :1] [$n :2] [$n :5] [$n :3] [$n :0] [$n :4]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "zzz", "VSIM", "@v", "$q", "KNN", "2", "K", "2", "EXPLAINSCORE", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :2 +results [[+score [$0.01639344262295082 [+final score: 0 [text: no match] + 1 / (constant 60.00 + rank 1) = 0.016393442622950821 [[+Hybrid score (RRF: window=20, constant=60.00) [+text rank = <no match> [+vector branch (KNN) [+vector rank = 1]]]]]]] $__key $hyb_t:1 $__score $0.016393442623] [+score [$0.016129032258064516 [+final score: 0 [text: no match] + 1 / (constant 60.00 + rank 2) = 0.016129032258064516 [[+Hybrid score (RRF: window=20, constant=60.00) [+text rank = <no match> [+vector branch (KNN) [+vector rank = 2]]]]]]] $__key $hyb_t:5 $__score $0.0161290322581]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "zzz", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "0", "EXPLAINSCORE", "LIMIT", "0", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[+score [$0.7 [+final score: 0 [text: no match] + 0.7000 * 1.0000 = 0.69999999999999996 [[+Hybrid score (LINEAR: alpha=0.3000, beta=0.7000, window=20) [+text contribution = <no match> [+vector branch (KNN) [+vector contribution = 0.7000 * 1.0000 = 0.7000 +normalized vector score = 1.0000]]]]]]] $__key $hyb_t:1 $__score $0.7] [+score [$0.4666666666666666 [+final score: 0 [text: no match] + 0.7000 * 0.6667 = 0.46666666666666662 [[+Hybrid score (LINEAR: alpha=0.3000, beta=0.7000, window=20) [+text contribution = <no match> [+vector branch (KNN) [+vector contribution = 0.7000 * 0.6667 = 0.4667 +normalized vector score = 0.6667]]]]]]] $__key $hyb_t:5 $__score $0.466666666667]] +warnings [] +execution_time <t>]"},
	// The text scorer's own explanation sits under its name.
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "red apple", "VSIM", "@v", "$q", "KNN", "2", "K", "2", "EXPLAINSCORE", "LIMIT", "0", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :2 +results [[+score [$0.03278688524590164 [+final score: 1 / (constant 60.00 + rank 1) + 1 / (constant 60.00 + rank 1) = 0.032786885245901641 [[+Hybrid score (RRF: window=20, constant=60.00) [[+text rank = 1 [[+Text scorer: BM25STD [[+Final BM25 : words BM25 2.42 * document score 1.00 [[+(Weight 1.00 * children BM25 2.42) [+red: (1.03 = Weight 1.00 * IDF 1.03 * (F 1.00 * (k1 1.2 + 1)) / (F 1.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 2 / Average Doc Len 2.00))) [+(Weight 1.00 * children BM25 1.39) [+apple: (0.69 = Weight 1.00 * IDF 0.69 * (F 1.00 * (k1 1.2 + 1)) / (F 1.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 2 / Average Doc Len 2.00))) ++appl: (0.69 = Weight 1.00 * IDF 0.69 * (F 1.00 * (k1 1.2 + 1)) / (F 1.00 + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len 2 / Average Doc Len 2.00)))]]]]]]]]]] [+vector branch (KNN) [+vector rank = 1]]]]]]] $__key $hyb_t:1 $__score $0.0327868852459]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "SCORER", "TFIDF", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "0", "EXPLAINSCORE", "LIMIT", "0", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"[+total_results :6 +results [[+score [$1.2999999999999998 [+final score: 0.3000 * 2.0000 + 0.7000 * 1.0000 = 1.2999999999999998 [[+Hybrid score (LINEAR: alpha=0.3000, beta=0.7000, window=20) [[+text contribution = 0.3000 * 2.0000 = 0.6000 [[+Text scorer: TFIDF [+normalized text score = 2.0000 [+Final TFIDF : words TFIDF 2.00 * document score 1.00 / norm 1 / slop 1 [[+(Weight 1.00 * total children TFIDF 2.00) [+(TFIDF 1.00 = Weight 1.00 * TF 1 * IDF 1.00) +(TFIDF 1.00 = Weight 1.00 * TF 1 * IDF 1.00)]]]]]]]] [+vector branch (KNN) [+vector contribution = 0.7000 * 1.0000 = 0.7000 +normalized vector score = 1.0000]]]]]]] $__key $hyb_t:1 $__score $1.3]] +warnings [] +execution_time <t>]"},
	{2, []string{"FT.HYBRID", "hyb_nosuch", "SEARCH", "a", "VSIM", "@v", "$q"},
		"-SEARCH_INDEX_NOT_FOUND Index not found: hyb_nosuch"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v"},
		"-ERR wrong number of arguments for 'FT.HYBRID' command"},
	{2, []string{"FT.HYBRID", "hyb_t", "3", "SEARCH", "apple", "VSIM", "@v", "$q"},
		"-SEARCH_PARSE_ARGS FT.HYBRID currently supports only two subqueries"},
	{2, []string{"FT.HYBRID", "hyb_t", "x", "SEARCH", "apple", "VSIM", "@v", "$q"},
		"-SEARCH_SYNTAX Invalid subqueries count: expected an unsigned integer"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "FOO", "VSIM", "@v", "$q"},
		"-SEARCH_ARG_UNRECOGNIZED Unknown argument `FOO` in SEARCH"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "DIALECT", "2", "VSIM", "@v", "$q"},
		"-SEARCH_PARSE_ARGS DIALECT is not supported in FT.HYBRID or any of its subqueries. Please check the documentation on search-default-dialect configuration."},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Missing @ prefix for vector field name"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Invalid vector argument, expected a parameter name starting with $"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q"},
		"-SEARCH_PARAM_NOT_FOUND Parameter not found `q`"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@t", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Expected a VECTOR field `t`"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@nosuch", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Unknown field `nosuch`"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "2", "q", "abc"},
		"-SEARCH_QUERY_BAD Error parsing vector similarity query: query vector blob size (3) does not match index's expected size (8)."},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "3", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Invalid argument count: 3 (must be a positive even number for key/value pairs)"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "2", "EF_RUNTIME", "5", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Missing required argument K"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "4", "K", "2", "EF_RUNTIME", "5", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_OPTION_INVALID Invalid option (EF_RUNTIME is only valid for HNSW indexes)"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "4", "K", "2", "K", "3", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARAM_DUP Duplicate K argument"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "4", "K", "2", "SHARD_K_RATIO", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_QUERY_BAD Invalid shard k ratio value: Shard k ratio must be greater than 0 and at most 1 (got 2)"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "RANGE", "2", "EPSILON", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Missing required argument RADIUS"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "RANGE", "2", "RADIUS", "1", "FILTER", "3", "*", "POLICY", "ADHOC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_HYBRID_ATTR_NON_HYBRID hybrid query attributes were sent for a non-hybrid query (HYBRID_POLICY is only valid for hybrid queries)"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "3", "*", "POLICY", "NOPE", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS POLICY: Invalid value for argument"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "5", "*", "POLICY", "ADHOC", "BATCH_SIZE", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_ADHOC_BATCH_SIZE_IRRELEVANT 'batch size' is irrelevant for the selected policy (BATCH_SIZE is irrelevant for the 'adhoc_bf' hybrid policy)"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "@t:red=>{$weight:2}", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_WEIGHT_NOT_ALLOWED Weight attributes are not allowed in FT.HYBRID VSIM FILTER"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "YIELD_SCORE_AS", "t", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_INDEX_EXISTS Property `t` already exists in schema"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "*=>[KNN 2 @v $q]", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_VECTOR_NOT_ALLOWED Vector expressions are not allowed in FT.HYBRID SEARCH"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "@t:(", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Syntax error at offset 3 near t"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "SCORER", "NOPE", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_QUERY_BAD No such scorer NOPE"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "FOO", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS COMBINE: Invalid value for argument"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS RRF expects pairs of key value arguments, argument count must be an even number"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "2", "WINDOW", "0", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS WINDOW: Value below minimum"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "2", "ALPHA", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Missing value for BETA"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "2", "YIELD_SCORE_AS", "a", "YIELD_SCORE_AS", "b", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS YIELD_SCORE_AS specified more than once"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "0", "YIELD_SCORE_AS", "__key", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_FIELD_DUP Could not create score alias, name already exists in query, score alias: __key"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LIMIT", "1", "0", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_LIMIT_OVER The `offset` of the LIMIT must be 0 when `num` is 0"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LIMIT", "0", "2", "LIMIT", "0", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS LIMIT: Argument specified multiple times"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "1", "n", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Missing prefix: name requires '@' prefix, JSON path require '$' prefix, got: n in SORTBY"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "1", "@nosuch", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PROP_NOT_FOUND Property `nosuch` not loaded nor in schema"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "1", "@n", "NOSORT", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS NOSORT is not allowed with SORTBY"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Bad arguments for LOAD: Expected number of fields or `*`"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "1", "t", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Missing prefix: name requires '@' prefix, JSON path require '$' prefix, got: t in LOAD"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "@t", "AS", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PROP_NOT_FOUND Property not loaded nor in pipeline: `t`"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "1+", "AS", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_EXPR Syntax error at offset 1 near '1'"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "GROUPBY", "1", "g", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Bad arguments for GROUPBY: Unknown property `g`. Did you mean `@g`?"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "GROUPBY", "1", "@g", "REDUCE", "NOPE", "0", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_REDUCER_NOT_FOUND No such reducer: NOPE"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "GROUPBY", "1", "@g", "EXPLAINSCORE", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS EXPLAINSCORE is not supported with GROUPBY"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "DIALECT", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS DIALECT is not supported in FT.HYBRID or any of its subqueries. Please check the documentation on search-default-dialect configuration."},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FORMAT", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS FORMAT: Invalid value for argument"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "WITHSCORES", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS WITHSCORES: Unknown argument"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "1", "q"},
		"-SEARCH_ADD_ARGS Parameters must be specified in PARAM VALUE pairs"},
	{2, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "4", "q", hybridVec(0, 0), "q", hybridVec(0, 0)},
		"-SEARCH_ADD_ARGS Duplicate parameter `q`"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$hyb_t:1 $__score:$0.0327868852459} {$__key:$hyb_t:2 $__score:$0.0320020481311} {$__key:$hyb_t:5 $__score:$0.0320020481311} {$__key:$hyb_t:3 $__score:$0.015625} {$__key:$hyb_t:6 $__score:$0.0153846153846} {$__key:$hyb_t:4 $__score:$0.0151515151515}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "2", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$hyb_t:1 $__score:$0.0327868852459} {$__key:$hyb_t:2 $__score:$0.0320020481311} {$__key:$hyb_t:5 $__score:$0.0320020481311} {$__key:$hyb_t:3 $__score:$0.015625} {$__key:$hyb_t:6 $__score:$0.0153846153846} {$__key:$hyb_t:4 $__score:$0.0151515151515}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "2", "K", "3", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::3 +results:[{$__key:$hyb_t:1 $__score:$0.0327868852459} {$__key:$hyb_t:2 $__score:$0.0320020481311} {$__key:$hyb_t:5 $__score:$0.0320020481311}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "RANGE", "2", "RADIUS", "1.5", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::5 +results:[{$__key:$hyb_t:1 $__score:$0.0327868852459} {$__key:$hyb_t:2 $__score:$0.0320020481311} {$__key:$hyb_t:5 $__score:$0.0320020481311} {$__key:$hyb_t:3 $__score:$0.015625} {$__key:$hyb_t:6 $__score:$0.0153846153846}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "RANGE", "2", "RADIUS", "1.5", "FILTER", "@n:[2 5]", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::4 +results:[{$__key:$hyb_t:2 $__score:$0.032522474881} {$__key:$hyb_t:5 $__score:$0.031746031746} {$__key:$hyb_t:1 $__score:$0.016393442623} {$__key:$hyb_t:3 $__score:$0.0161290322581}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "3", "@n:[1 3]", "POLICY", "ADHOC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::4 +results:[{$__key:$hyb_t:1 $__score:$0.0327868852459} {$__key:$hyb_t:2 $__score:$0.0322580645161} {$__key:$hyb_t:3 $__score:$0.015873015873} {$__key:$hyb_t:5 $__score:$0.015873015873}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "-@t:red", "YIELD_SCORE_AS", "d", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::5 +results:[{$__key:$hyb_t:5 $__score:$0.032266458496 $d:$0.666666666667} {$__key:$hyb_t:2 $__score:$0.0322580645161 $d:$0.5} {$__key:$hyb_t:1 $__score:$0.016393442623} {$__key:$hyb_t:6 $__score:$0.015873015873 $d:$0.5} {$__key:$hyb_t:4 $__score:$0.015625 $d:$0.0196078431373}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "YIELD_SCORE_AS", "ts", "VSIM", "@v", "$q", "YIELD_SCORE_AS", "vs", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$ts:$1.38629436112 $__key:$hyb_t:1 $__score:$0.0327868852459 $vs:$1} {$ts:$1.38629436112 $__key:$hyb_t:2 $__score:$0.0320020481311 $vs:$0.5} {$ts:$1.38629436112 $__key:$hyb_t:5 $__score:$0.0320020481311 $vs:$0.666666666667} {$__key:$hyb_t:3 $__score:$0.015625 $vs:$0.5} {$__key:$hyb_t:6 $__score:$0.0153846153846 $vs:$0.5} {$__key:$hyb_t:4 $__score:$0.0151515151515 $vs:$0.0196078431373}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "SCORER", "TFIDF", "YIELD_SCORE_AS", "s", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$s:$2 $__key:$hyb_t:1 $__score:$0.0327868852459} {$s:$2 $__key:$hyb_t:2 $__score:$0.0320020481311} {$s:$2 $__key:$hyb_t:5 $__score:$0.0320020481311} {$__key:$hyb_t:3 $__score:$0.015625} {$__key:$hyb_t:6 $__score:$0.0153846153846} {$__key:$hyb_t:4 $__score:$0.0151515151515}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "@g:{a}", "YIELD_SCORE_AS", "s", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$s:$0 $__key:$hyb_t:1 $__score:$0.0327868852459} {$s:$0 $__key:$hyb_t:3 $__score:$0.0317540322581} {$__key:$hyb_t:5 $__score:$0.0161290322581} {$__key:$hyb_t:2 $__score:$0.015873015873} {$__key:$hyb_t:6 $__score:$0.0153846153846} {$__key:$hyb_t:4 $__score:$0.0151515151515}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "4", "CONSTANT", "1", "WINDOW", "3", "YIELD_SCORE_AS", "rrf", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::3 +results:[{$__key:$hyb_t:1 $rrf:$1} {$__key:$hyb_t:2 $rrf:$0.583333333333} {$__key:$hyb_t:5 $rrf:$0.583333333333}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "4", "ALPHA", "0.5", "BETA", "0.5", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$hyb_t:1 $__score:$1.19314718056} {$__key:$hyb_t:5 $__score:$1.02648051389} {$__key:$hyb_t:2 $__score:$0.94314718056} {$__key:$hyb_t:3 $__score:$0.25} {$__key:$hyb_t:6 $__score:$0.25} {$__key:$hyb_t:4 $__score:$0.00980392156863}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "0", "YIELD_SCORE_AS", "lin", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$hyb_t:1 $lin:$1.11588830834} {$__key:$hyb_t:5 $lin:$0.882554975003} {$__key:$hyb_t:2 $lin:$0.765888308336} {$__key:$hyb_t:3 $lin:$0.35} {$__key:$hyb_t:6 $lin:$0.35} {$__key:$hyb_t:4 $lin:$0.0137254901961}] +warnings:[] +execution_time:<t>}"},
	// NOSORT gives the text subquery's documents, then the vector one's.
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "NOSORT", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$hyb_t:1 $__score:$0.0327868852459} {$__key:$hyb_t:2 $__score:$0.0320020481311} {$__key:$hyb_t:5 $__score:$0.0320020481311} {$__key:$hyb_t:3 $__score:$0.015625} {$__key:$hyb_t:6 $__score:$0.0153846153846} {$__key:$hyb_t:4 $__score:$0.0151515151515}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LIMIT", "1", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$hyb_t:2 $__score:$0.0320020481311} {$__key:$hyb_t:5 $__score:$0.0320020481311}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LIMIT", "0", "0", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "3", "@t", "AS", "title", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$title:$red apple} {$title:$green apple} {$title:$apple pie} {$title:$red car} {$title:$green car} {$title:$blue sky}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "*", "LIMIT", "0", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$t:$red apple $n:$1 $g:$a $v:$\x00\x00\x00\x00\x00\x00\x00\x00} {$t:$green apple $n:$2 $g:$b $v:$\x00\x00\x80?\x00\x00\x00\x00}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "2", "@n", "DESC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$hyb_t:6 $__score:$0.0153846153846} {$__key:$hyb_t:5 $__score:$0.0320020481311} {$__key:$hyb_t:4 $__score:$0.0151515151515} {$__key:$hyb_t:3 $__score:$0.015625} {$__key:$hyb_t:2 $__score:$0.0320020481311} {$__key:$hyb_t:1 $__score:$0.0327868852459}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "2", "@t", "ASC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$hyb_t:5 $__score:$0.0320020481311 $t:$apple pie} {$__key:$hyb_t:4 $__score:$0.0151515151515 $t:$blue sky} {$__key:$hyb_t:2 $__score:$0.0320020481311 $t:$green apple} {$__key:$hyb_t:6 $__score:$0.0153846153846 $t:$green car} {$__key:$hyb_t:1 $__score:$0.0327868852459 $t:$red apple} {$__key:$hyb_t:3 $__score:$0.015625 $t:$red car}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "@__score*100", "AS", "x", "FILTER", "@x>2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::3 +results:[{$__key:$hyb_t:1 $__score:$0.0327868852459 $x:$3.27868852459} {$__key:$hyb_t:2 $__score:$0.0320020481311 $x:$3.20020481311} {$__key:$hyb_t:5 $__score:$0.0320020481311 $x:$3.20020481311}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "upper(@__key)", "AS", "__key", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$__key:$HYB_T:1 $__score:$0.0327868852459} {$__key:$HYB_T:2 $__score:$0.0320020481311} {$__key:$HYB_T:5 $__score:$0.0320020481311} {$__key:$HYB_T:3 $__score:$0.015625} {$__key:$HYB_T:6 $__score:$0.0153846153846} {$__key:$HYB_T:4 $__score:$0.0151515151515}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "@n*2", "AS", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[] +warnings:[+SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for n (POST PROCESSING)] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "@__key+1", "AS", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_EXPR Syntax error at offset 6 near '+1'"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "GROUPBY", "1", "@g", "REDUCE", "COUNT", "0", "AS", "c", "SORTBY", "2", "@g", "ASC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::3 +results:[{$g:$a $c:$2} {$g:$b $c:$2} {$g:$c $c:$2}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "1", "@n", "FORMAT", "EXPAND", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{$n::1} {$n::2} {$n::5} {$n::3} {$n::0} {$n::4}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "zzz", "VSIM", "@v", "$q", "KNN", "2", "K", "2", "EXPLAINSCORE", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::2 +results:[{+score:[,0.01639344262295082 [+final score: 0 [text: no match] + 1 / (constant 60.00 + rank 1) = 0.016393442622950821 [[+Hybrid score (RRF: window=20, constant=60.00) [+text rank = <no match> [+vector branch (KNN) [+vector rank = 1]]]]]]] $__key:$hyb_t:1 $__score:$0.016393442623} {+score:[,0.016129032258064516 [+final score: 0 [text: no match] + 1 / (constant 60.00 + rank 2) = 0.016129032258064516 [[+Hybrid score (RRF: window=20, constant=60.00) [+text rank = <no match> [+vector branch (KNN) [+vector rank = 2]]]]]]] $__key:$hyb_t:5 $__score:$0.0161290322581}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "zzz", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "0", "EXPLAINSCORE", "LIMIT", "0", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"{+total_results::6 +results:[{+score:[,0.7 [+final score: 0 [text: no match] + 0.7000 * 1.0000 = 0.69999999999999996 [[+Hybrid score (LINEAR: alpha=0.3000, beta=0.7000, window=20) [+text contribution = <no match> [+vector branch (KNN) [+vector contribution = 0.7000 * 1.0000 = 0.7000 +normalized vector score = 1.0000]]]]]]] $__key:$hyb_t:1 $__score:$0.7} {+score:[,0.4666666666666666 [+final score: 0 [text: no match] + 0.7000 * 0.6667 = 0.46666666666666662 [[+Hybrid score (LINEAR: alpha=0.3000, beta=0.7000, window=20) [+text contribution = <no match> [+vector branch (KNN) [+vector contribution = 0.7000 * 0.6667 = 0.4667 +normalized vector score = 0.6667]]]]]]] $__key:$hyb_t:5 $__score:$0.466666666667}] +warnings:[] +execution_time:<t>}"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v"},
		"-ERR wrong number of arguments for 'FT.HYBRID' command"},
	{3, []string{"FT.HYBRID", "hyb_t", "3", "SEARCH", "apple", "VSIM", "@v", "$q"},
		"-SEARCH_PARSE_ARGS FT.HYBRID currently supports only two subqueries"},
	{3, []string{"FT.HYBRID", "hyb_t", "x", "SEARCH", "apple", "VSIM", "@v", "$q"},
		"-SEARCH_SYNTAX Invalid subqueries count: expected an unsigned integer"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "FOO", "VSIM", "@v", "$q"},
		"-SEARCH_ARG_UNRECOGNIZED Unknown argument `FOO` in SEARCH"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "DIALECT", "2", "VSIM", "@v", "$q"},
		"-SEARCH_PARSE_ARGS DIALECT is not supported in FT.HYBRID or any of its subqueries. Please check the documentation on search-default-dialect configuration."},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Missing @ prefix for vector field name"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Invalid vector argument, expected a parameter name starting with $"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q"},
		"-SEARCH_PARAM_NOT_FOUND Parameter not found `q`"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@t", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Expected a VECTOR field `t`"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@nosuch", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Unknown field `nosuch`"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "2", "q", "abc"},
		"-SEARCH_QUERY_BAD Error parsing vector similarity query: query vector blob size (3) does not match index's expected size (8)."},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "3", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Invalid argument count: 3 (must be a positive even number for key/value pairs)"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "2", "EF_RUNTIME", "5", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Missing required argument K"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "4", "K", "2", "EF_RUNTIME", "5", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_OPTION_INVALID Invalid option (EF_RUNTIME is only valid for HNSW indexes)"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "4", "K", "2", "K", "3", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARAM_DUP Duplicate K argument"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "KNN", "4", "K", "2", "SHARD_K_RATIO", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_QUERY_BAD Invalid shard k ratio value: Shard k ratio must be greater than 0 and at most 1 (got 2)"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "RANGE", "2", "EPSILON", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Missing required argument RADIUS"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "RANGE", "2", "RADIUS", "1", "FILTER", "3", "*", "POLICY", "ADHOC", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_HYBRID_ATTR_NON_HYBRID hybrid query attributes were sent for a non-hybrid query (HYBRID_POLICY is only valid for hybrid queries)"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "3", "*", "POLICY", "NOPE", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS POLICY: Invalid value for argument"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "5", "*", "POLICY", "ADHOC", "BATCH_SIZE", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_ADHOC_BATCH_SIZE_IRRELEVANT 'batch size' is irrelevant for the selected policy (BATCH_SIZE is irrelevant for the 'adhoc_bf' hybrid policy)"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FILTER", "@t:red=>{$weight:2}", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_WEIGHT_NOT_ALLOWED Weight attributes are not allowed in FT.HYBRID VSIM FILTER"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "YIELD_SCORE_AS", "t", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_INDEX_EXISTS Property `t` already exists in schema"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "*=>[KNN 2 @v $q]", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_VECTOR_NOT_ALLOWED Vector expressions are not allowed in FT.HYBRID SEARCH"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "@t:(", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Syntax error at offset 3 near t"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "SCORER", "NOPE", "VSIM", "@v", "$q", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_QUERY_BAD No such scorer NOPE"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "FOO", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS COMBINE: Invalid value for argument"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS RRF expects pairs of key value arguments, argument count must be an even number"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "2", "WINDOW", "0", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS WINDOW: Value below minimum"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "LINEAR", "2", "ALPHA", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_SYNTAX Missing value for BETA"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "2", "YIELD_SCORE_AS", "a", "YIELD_SCORE_AS", "b", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS YIELD_SCORE_AS specified more than once"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "COMBINE", "RRF", "0", "YIELD_SCORE_AS", "__key", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_FIELD_DUP Could not create score alias, name already exists in query, score alias: __key"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LIMIT", "1", "0", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_LIMIT_OVER The `offset` of the LIMIT must be 0 when `num` is 0"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LIMIT", "0", "2", "LIMIT", "0", "1", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS LIMIT: Argument specified multiple times"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "1", "n", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Missing prefix: name requires '@' prefix, JSON path require '$' prefix, got: n in SORTBY"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "1", "@nosuch", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PROP_NOT_FOUND Property `nosuch` not loaded nor in schema"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "SORTBY", "1", "@n", "NOSORT", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS NOSORT is not allowed with SORTBY"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Bad arguments for LOAD: Expected number of fields or `*`"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "LOAD", "1", "t", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Missing prefix: name requires '@' prefix, JSON path require '$' prefix, got: t in LOAD"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "@t", "AS", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PROP_NOT_FOUND Property not loaded nor in pipeline: `t`"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "APPLY", "1+", "AS", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_EXPR Syntax error at offset 1 near '1'"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "GROUPBY", "1", "g", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS Bad arguments for GROUPBY: Unknown property `g`. Did you mean `@g`?"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "GROUPBY", "1", "@g", "REDUCE", "NOPE", "0", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_REDUCER_NOT_FOUND No such reducer: NOPE"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "GROUPBY", "1", "@g", "EXPLAINSCORE", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS EXPLAINSCORE is not supported with GROUPBY"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "DIALECT", "2", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS DIALECT is not supported in FT.HYBRID or any of its subqueries. Please check the documentation on search-default-dialect configuration."},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "FORMAT", "x", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS FORMAT: Invalid value for argument"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "WITHSCORES", "PARAMS", "2", "q", hybridVec(0, 0)},
		"-SEARCH_PARSE_ARGS WITHSCORES: Unknown argument"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "1", "q"},
		"-SEARCH_ADD_ARGS Parameters must be specified in PARAM VALUE pairs"},
	{3, []string{"FT.HYBRID", "hyb_t", "SEARCH", "apple", "VSIM", "@v", "$q", "PARAMS", "4", "q", hybridVec(0, 0), "q", hybridVec(0, 0)},
		"-SEARCH_ADD_ARGS Duplicate parameter `q`"},
}

// hybrid812Cases are FT.HYBRID replies of Redis 8.12 the fuzzer found:
// every row a FILTER drops comes off the total; a LOAD's AS without its
// name is refused as the step is read; a filter of a stopword alone builds
// no vector iterator; equal distances rank by document id.
var hybrid812Cases = []struct {
	args []string
	want string
}{
	{[]string{"FT.HYBRID", "hyb_f", "SEARCH", "red", "SCORER", "DISMAX", "VSIM", "@v", "$q", "KNN", "2", "K", "5", "FILTER", "1", "-@t:red", "APPLY", "floor(@__score*1000)", "AS", "x", "SORTBY", "3", "@g", "DESC", "@u", "FILTER", "@n*2", "PARAMS", "2", "q", hybridVec(0, -1)}, "[+total_results :6 +results [[$__key $hyb_f:7 $__score $0.015873015873 $x $15 $g $b $u $apple apple $n $3]] +warnings [+SEARCH_VALUE_NOT_FOUND Could not find the value for a parameter name, consider using EXISTS if applicable for n (POST PROCESSING)] +execution_time <t>]"},
	{[]string{"FT.HYBRID", "hyb_f", "SEARCH", "red", "VSIM", "@v", "$q", "LOAD", "3", "@u", "@zz", "AS", "n", "PARAMS", "2", "q", hybridVec(0, 0)}, "-SEARCH_PARSE_ARGS LOAD path AS name - must be accompanied with NAME"},
	{[]string{"FT.HYBRID", "hyb_f", "SEARCH", "red", "VSIM", "@v", "$q", "FILTER", "'a'", "PARAMS", "2", "q", "abc"}, "[+total_results :2 +results [[$__key $hyb_f:2 $__score $0.016393442623] [$__key $hyb_f:4 $__score $0.0161290322581]] +warnings [] +execution_time <t>]"},
	{[]string{"FT.HYBRID", "hyb_f", "SEARCH", "red", "VSIM", "@v", "$q", "FILTER", "a", "PARAMS", "2", "q", "abc"}, "-SEARCH_QUERY_BAD Error parsing vector similarity query: query vector blob size (3) does not match index's expected size (8)."},
	{[]string{"FT.HYBRID", "hyb_f", "SEARCH", "zzz", "VSIM", "@v", "$q", "FILTER", "1", "@n:[1 3]", "YIELD_SCORE_AS", "d", "PARAMS", "2", "q", hybridVec(1, 1)}, "[+total_results :3 +results [[$__key $hyb_f:1 $__score $0.016393442623 $d $0.333333333333] [$__key $hyb_f:7 $__score $0.0161290322581 $d $0.333333333333] [$__key $hyb_f:8 $__score $0.015873015873 $d $0.333333333333]] +warnings [] +execution_time <t>]"},
	{[]string{"FT.HYBRID", "hyb_f", "SEARCH", "zzz", "VSIM", "@v", "$q", "FILTER", "3", "@n:[1 3]", "POLICY", "BATCHES", "YIELD_SCORE_AS", "d", "PARAMS", "2", "q", hybridVec(1, 1)}, "[+total_results :3 +results [[$__key $hyb_f:1 $__score $0.016393442623 $d $0.333333333333] [$__key $hyb_f:7 $__score $0.0161290322581 $d $0.333333333333] [$__key $hyb_f:8 $__score $0.015873015873 $d $0.333333333333]] +warnings [] +execution_time <t>]"},
	{[]string{"FT.HYBRID", "hyb_f", "SEARCH", "red", "VSIM", "@v", "$q", "FILTER", "3", "*", "POLICY", "ADHOC", "PARAMS", "2", "q", hybridVec(0, 0)}, "[+total_results :7 +results [[$__key $hyb_f:2 $__score $0.032522474881] [$__key $hyb_f:1 $__score $0.016393442623] [$__key $hyb_f:4 $__score $0.0161290322581] [$__key $hyb_f:7 $__score $0.015873015873] [$__key $hyb_f:8 $__score $0.015625] [$__key $hyb_f:5 $__score $0.0153846153846] [$__key $hyb_f:3 $__score $0.0151515151515]] +warnings [] +execution_time <t>]"},
}

// hyb812Setup builds the index hybrid812Cases run on.
func hyb812Setup(c *replClient) {
	c.do("FT.DROPINDEX", "hyb_f", "DD")
	c.do("FT.CREATE", "hyb_f", "PREFIX", "1", "hyb_f:", "SCHEMA", "t", "TEXT", "u", "TEXT", "n", "NUMERIC", "SORTABLE", "g", "TAG", "SORTABLE",
		"v", "VECTOR", "FLAT", "6", "TYPE", "FLOAT32", "DIM", "2", "DISTANCE_METRIC", "L2")
	for i, d := range [][]string{
		{"t", "running", "n", "10", "g", "a"},
		{"t", "runs", "n", "3", "g", "b", "v", hybridVec(0, 0)},
		{"t", "apples red blue apples", "n", "0", "g", "c", "v", hybridVec(0, .5)},
		{"t", "pie fast green running", "n", "0", "g", "A b", "v", hybridVec(3, 1)},
		{"t", "the apples red runs", "u", "apple car", "g", "b"},
		{"t", "fast", "u", "apples pie apple the", "n", "10", "g", "a", "v", hybridVec(2, 1)},
		{"n", "2", "g", "A b"},
		{"u", "apple apple", "n", "3", "g", "b", "v", hybridVec(0, 2)},
		{"t", "a", "n", "3", "g", "b", "v", hybridVec(0, 2)},
	} {
		c.do(append([]string{"HSET", "hyb_f:" + strconv.Itoa(i)}, d...)...)
	}
}

func TestFTHYBRID812(t *testing.T) {
	c := dialRepl(t, startReplServer(t, nil))
	hyb812Setup(c)
	for _, tc := range hybrid812Cases {
		if got := typedReply(c.do(tc.args...)); got != tc.want {
			t.Errorf("%q\n got %q\nwant %q", tc.args, got, tc.want)
		}
	}
}
