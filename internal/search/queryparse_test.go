package search

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

var parseParams = map[string]string{"w": "Hello", "n": "3", "ex": "(5", "bad": "abc", "b": "AAAA", "two": "Foo bar"}

func parseIndex(t testing.TB) *Index {
	t.Helper()
	idx, err := ParseIndex("i", strings.Fields("ON HASH PREFIX 1 d: SCHEMA t TEXT b TEXT x TEXT NOINDEX "+
		"g TAG n NUMERIC l GEO s GEOSHAPE FLAT v VECTOR FLAT 6 TYPE FLOAT32 DIM 1 DISTANCE_METRIC L2 m TEXT INDEXMISSING"))
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

// tree writes a parsed query on one line.
func (n *qnode) tree() string {
	if n == nil {
		return "nothing"
	}
	list := func(open, sep string) string {
		out := make([]string, len(n.children))
		for i, c := range n.children {
			out[i] = c.tree()
		}
		return open + strings.Join(out, sep) + ")"
	}
	var s string
	switch n.typ {
	case qToken:
		s = n.str
	case qPhrase:
		if s = list("(", " "); n.exact {
			s = list("exact(", " ")
		}
	case qUnion:
		s = list("(", "|")
	case qNot:
		s = list("not(", " ")
	case qOptional:
		s = list("maybe(", " ")
	case qPrefix:
		if s = n.str; n.suffix {
			s = "*" + s
		}
		if n.prefix {
			s += "*"
		}
	case qFuzzy:
		s = fmt.Sprintf("fuzzy%d(%s)", n.dist, n.str)
	case qWildcard:
		s = "*"
	case qWildcardQuery:
		s = "pattern(" + n.str + ")"
	case qMissing:
		s = "missing(" + n.field + ")"
	case qTag:
		s = n.field + list("{", "|")
	case qNumeric:
		s = fmt.Sprintf("%s[%v %v %v %v]", n.field, n.lo, n.loIncl, n.hi, n.hiIncl)
	case qGeo:
		s = fmt.Sprintf("%s[%v %v %v %s]", n.field, n.lon, n.lat, n.radius, n.unit)
	case qGeoShape:
		s = fmt.Sprintf("%s[%d %s]", n.field, n.dist, n.str)
	case qVector:
		s = fmt.Sprintf("%s[knn=%v k=%d r=%v %s %s %v]", n.field, n.knn, n.k, n.radius, n.blob, n.yield, n.vecAttrs)
		if len(n.children) > 0 {
			s += list("(", " ")
		}
	}
	if n.mask != allFields {
		s += fmt.Sprintf("@%d", n.mask)
	}
	if n.weight != 1 {
		s += fmt.Sprintf("^%v", n.weight)
	}
	return s
}

func parsed(idx *Index, dialect int, q string) string {
	n, err := parseQueryText(idx, q, QueryOptions{Dialect: dialect, Params: parseParams})
	if err != nil {
		return err.Error()
	}
	return n.tree()
}

// The groupings and the errors are those FT.EXPLAIN gives in Redis 8.12.
func TestParseQuery(t *testing.T) {
	idx := parseIndex(t)
	for _, c := range []struct {
		dialect int
		q, want string
	}{
		{1, "a1 b1|c1", "((a1 b1)|c1)"},
		{1, "-a1 b1", "not((a1 b1))"},
		{1, "~a1 b1", "maybe((a1 b1))"},
		{1, "@t:a1 b1", "(a1@1 b1@1)@1"},
		{1, "a1 the b1 c1", "(a1 (b1 c1))"},
		{1, "\"a1 b1 the c1\"", "exact(a1 b1 c1)"},
		{1, "\"the a1\"", "Syntax error at offset 1 near the"},
		{1, "@g:{a1 b1|c1", "g{(a1 b1)|c1)"},
		{1, "@g:{a1}|q1", "g{a1|q1)"},
		{1, "@n:[(1 inf]", "n[1 false +Inf true]"},
		{1, "$w", "Syntax error at offset 0 near w"},
		{1, "* a1", "Syntax error at offset 2 near a1"},
		{1, "q1=>{$weight: 2}", "q1^2"},

		{2, "a1 b1|c1", "((a1 b1)|c1)"},
		{2, "-a1 b1", "(not(a1) b1)"},
		{2, "@t:a1 b1", "(a1@1 b1)"},
		{2, "@t|b:(a1 b1)", "(a1@3 b1@3)@3"},
		{2, "@x:q1", "q1@4"},
		{2, "a1 (b1 c1)", "(b1 c1 a1)"},
		{2, "a1|b1 @g:{k}", "(a1|(b1 g{k)))"},
		{2, "a1|b1|c1 @g:{k}", "((a1|b1|c1) g{k))"},
		{2, "a1|b1|c1 d1 @g:{k}", "((a1|b1|(c1 d1)) g{k))"},
		{2, "a1|b1|c1 @g:{k}|d1", "(((a1|b1|c1) g{k))|d1)"},
		{2, "@g:{k}|a1|b1|c1", "(g{k)|a1|(b1|c1))"},
		{2, "@g:{k} a1|b1|c1 @n>1", "((g{k) a1)|b1|(c1 n[1 false +Inf true]))"},
		{2, "a1|b1|@g:{k}", "Syntax error at offset 6 near g"},
		{2, "a1|b1|c1 (@g:{k})", "Syntax error at offset 10 near g"},
		{2, "a1|b1|ismissing", "(a1|b1|ismissing)"},
		{2, "ismissing(@m)", "missing(m)"},
		{2, "ismissing", "Syntax error at offset 0 near ismissing"},
		{2, "$w $two *$w w'$w'", "(*hello pattern(Hello) foo bar hello)"},
		{2, "$none", "Parameter not found `none`"},
		{2, "@n:[$n $ex]", "n[3 true 5 false]"},
		{2, "@n:[$bad 1]", "Invalid numeric value (abc) for parameter `bad`"},
		{2, "@n:[$bad 1] )", "Syntax error at offset 12 near 1"},
		{2, "@n==-$n", "n[-3 true -3 true]"},
		{2, "@n != 3", "not(n[3 true 3 true])"},
		{2, "q1 @n>1 )", "Syntax error at offset 8 near q1"},
		{2, "\"the a1\"", "exact(the a1)"},
		{2, "\"a1\n\"", "exact(a1)"},
		{2, "\"$p\"", "exact($p)"},
		{2, `"\"`, `exact(\)`},
		{2, `w'\'a'`, "pattern(\\'a)"},
		{2, "%%a1%%", "fuzzy2(a1)"},
		{2, "@none:a1", "Unknown field at offset 0 near none"},
		{2, "@g:a1", "Expected a TEXT field at offset 0 near g"},
		{2, "@l:[1 2 3 km]", "l[1 2 3 km]"},
		{2, "@l:[1 2 3 parsec]", "Invalid GeoFilter unit"},
		{2, "@s:[within $w]", "s[2 Hello]"},
		{2, "@v:[VECTOR_RANGE 2 $b]", "v[knn=false k=0 r=2 AAAA  []]"},
		{2, "(@t:a1)=>[KNN 5 @v $b EF 7 AS d]", "v[knn=true k=5 r=0 AAAA d [[EF 7]]](a1@1)"},
		{2, "a1 b1=>[KNN 5 @v $b]", "Syntax error at offset 7 near >["},
		{2, "*=>[FOO 5 @v $b]", "Syntax error: Expecting Vector Similarity command at offset 4 near FOO"},
		{2, "a1=>{$foo: 1}", "Invalid attribute foo"},
		{2, "", "nothing"},
	} {
		if got := parsed(idx, c.dialect, c.q); got != c.want {
			t.Errorf("dialect %d %q:\n got %s\nwant %s", c.dialect, c.q, got, c.want)
		}
	}
}

func TestParseDeepQuery(t *testing.T) {
	idx := parseIndex(t)
	for dialect := 1; dialect <= 2; dialect++ {
		opts := QueryOptions{Dialect: dialect}
		for _, c := range []struct{ open, end string }{{"(", ")"}, {"-", ""}, {"~", ""}, {"@n:[1 2]|@n:[1 2]|q1|", ""}} {
			if _, err := parseQueryText(idx, strings.Repeat(c.open, 200)+"q1"+strings.Repeat(c.end, 200), opts); err != nil {
				t.Errorf("dialect %d, 200 of %q: %v", dialect, c.open, err)
			}
			_, err := parseQueryText(idx, strings.Repeat(c.open, 100_000)+"q1"+strings.Repeat(c.end, 100_000), opts)
			if err == nil && c.end != "" {
				t.Errorf("dialect %d, 100,000 of %q parsed", dialect, c.open)
			}
		}
	}
}

func TestParseRandomBytes(t *testing.T) {
	idx := parseIndex(t)
	r := rand.New(rand.NewSource(1))
	parts := []string{"q1", "the", "as", "@t", "@g", "@n", "@v", "@", ":", "{", "}", "[", "]", "(", ")", "|", "-", "~", "%", "*", "=>", "$w", "$n",
		"$", "KNN", "ismissing", "5", "inf", "1e", "\"", "'", "w'", "\\", ">", "==", "\x00", "é", " ", ";", "weight"}
	for range 200_000 {
		var b strings.Builder
		for range 1 + r.Intn(12) {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		q := b.String()
		for dialect := 1; dialect <= 2; dialect++ {
			func() {
				defer func() {
					if e := recover(); e != nil {
						t.Fatalf("dialect %d %q: %v", dialect, q, e)
					}
				}()
				_, _ = ParseQuery(idx, q, QueryOptions{Dialect: dialect, Params: parseParams})
			}()
		}
	}
}
