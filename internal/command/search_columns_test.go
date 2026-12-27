package command

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// A first step that runs over columns replies what the same step does row by
// row, as FT.PROFILE runs it, whatever happened to the documents before.
func TestColumnsAnswerAsRowsDo(t *testing.T) {
	h := newSearchHarness(t)
	RegisterStringCommands(h.router)
	h.do("FT.CREATE", "i", "SCHEMA", "t", "TEXT", "SORTABLE", "n", "NUMERIC", "SORTABLE", "g", "TAG", "SORTABLE",
		"u", "TAG", "SORTABLE", "UNF", "m", "NUMERIC", "h", "AS", "tag", "TAG", "geo", "GEO", "SORTABLE")
	r := rand.New(rand.NewPCG(3, 4))
	pick := func(from ...string) string { return from[r.IntN(len(from))] }
	write := func() {
		key := fmt.Sprint("d", r.IntN(80))
		args := []string{"HSET", key}
		for _, f := range [][]string{
			{"t", "Foo", "foo bar", "10", "9", ""}, {"n", "1", "2.5", "-3", "0", "-0", "inf", "1e20"}, {"g", "A", "a", "b,C", "7", ""},
			{"u", "X", "x", "Y", fmt.Sprint("own", r.IntN(1000))}, {"m", "1", "2", "3"}, {"h", "P", "p", "Q", "8"}, {"geo", "1,2", "2,3"},
		} {
			if r.IntN(5) > 0 {
				args = append(args, f[0], pick(f[1:]...))
			}
		}
		switch r.IntN(12) {
		case 0:
			h.do("DEL", key)
		case 1:
			h.do("PEXPIRE", key, "1")
			time.Sleep(3 * time.Millisecond)
		case 2:
			h.do("EXPIRE", key, "1000")
		case 3:
			h.do("RENAME", key, fmt.Sprint("d", r.IntN(80)))
		default:
			if len(args) > 2 {
				h.do(args...)
			}
		}
	}
	names := []string{"t", "n", "g", "u", "m", "tag"}
	reducers := [][]string{
		{"COUNT", "0"}, {"SUM", "1"}, {"AVG", "1"}, {"MIN", "1"}, {"MAX", "1"}, {"STDDEV", "1"}, {"COUNT_DISTINCT", "1"},
		{"COUNT_DISTINCTISH", "1"}, {"TOLIST", "1"}, {"QUANTILE", "2"}, {"FIRST_VALUE", "4"},
	}
	failed, replied := 0, 0
	compare := func(kind string, args ...string) {
		t.Helper()
		plain := h.do(append([]string{"FT." + kind}, args...)...)
		profiled := h.do(append([]string{"FT.PROFILE", args[0], kind, "QUERY"}, args[1:]...)...)
		if strings.HasPrefix(plain, "-") {
			failed++
			if plain != profiled {
				t.Fatalf("%v:\n%q\n%q", args, plain, profiled)
			}
			return
		}
		replied++
		if !strings.HasPrefix(profiled, "*2\r\n"+plain) {
			t.Fatalf("%v:\n%q\n%q", args, plain, profiled)
		}
	}
	for i := range 1500 {
		for range r.IntN(4) {
			write()
		}
		switch i {
		case 500:
			h.do("FT.ALTER", "i", "SCHEMA", "ADD", "x", "NUMERIC", "SORTABLE")
			names = append(names, "x")
		case 1000:
			h.do("FT.ALTER", "i", "SKIPINITIALSCAN", "SCHEMA", "ADD", "y", "TAG", "SORTABLE")
			names = append(names, "y")
		case 1200:
			h.do("HPEXPIRE", "d1", "100000", "FIELDS", "1", "n")
		}
		query := pick("*", "foo", "@n:[0 3]", "@tag:{p|q}", "-foo", "nothing")
		name := func() string { return names[r.IntN(len(names))] }
		if r.IntN(3) == 0 {
			compare("SEARCH", "i", query, "NOCONTENT", "WITHSORTKEYS", "SORTBY", name(), pick("ASC", "DESC"), "LIMIT", pick("0", "3"), pick("1", "5", "500"))
			continue
		}
		args := []string{"i", query}
		if r.IntN(3) == 0 {
			as := pick("z", "g")
			args = append(args, "LOAD", "3", "@"+name(), "AS", as)
			if r.IntN(3) == 0 {
				compare("AGGREGATE", append(args, "GROUPBY", "1", "@"+as, "REDUCE", "TOLIST", "1", "@"+as, "AS", "l")...)
			}
		}
		names := names
		if r.IntN(2) == 0 {
			names = append(names[:len(names):len(names)], "a")
			query = pick(query, "@n:[-5 100] @m:[0 5]", "@n:[1 3] @g:{a} @u:{x|y}")
			args[1] = query
			args = append(args, "LOAD", "2", "@m", "@h", "APPLY", pick("@n * 2 + 1", "@n + @m", "@n", "@g", "abs(@n) % 2", "@m / (@m - 1)", "upper(@g)", "floor(@n / 2)",
				"@n > 1 && @m < 3", "!(@n == 2.5) || @u == 'X'", "sqrt(@n)", "exists(@n)", "log(@m)", "'b' <= @g", "@t != 'foo'", "@n ^ @m", "@n == '1'"), "AS", "a")
			if r.IntN(2) == 0 {
				args = append(args, "FILTER", pick("@a > 1", "@a", "@g == 'a'", "@m != 2", "@n >= @m", "'x' < @u", "!@a", "@a == @a"))
			}
		}
		if r.IntN(3) > 0 {
			props := r.Perm(len(names))[:r.IntN(4)]
			args = append(args, "GROUPBY", fmt.Sprint(len(props)))
			for _, p := range props {
				args = append(args, "@"+names[p])
			}
			for k := range r.IntN(4) {
				red := reducers[r.IntN(len(reducers))]
				args = append(args, "REDUCE", red[0], red[1])
				if red[1] != "0" {
					args = append(args, "@"+name())
				}
				switch red[1] {
				case "2":
					args = append(args, "0.5")
				case "4":
					args = append(args, "BY", "@"+name(), pick("ASC", "DESC"))
				}
				args = append(args, "AS", fmt.Sprint("r", k))
			}
		} else {
			args = append(args, "SORTBY", "4", "@"+names[0], pick("ASC", "DESC"), "@"+name(), pick("ASC", "DESC"))
			args = append(args, pick("MAX", "LIMIT"))
			if args[len(args)-1] == "LIMIT" {
				args = append(args, pick("0", "2"))
			}
			args = append(args, pick("1", "5", "300"))
		}
		if r.IntN(4) == 0 {
			args = append(args, "DIALECT", pick("1", "2", "3", "4"))
		}
		compare("AGGREGATE", args...)
	}
	if failed > replied/2 {
		t.Errorf("%d requests failed, %d did not", failed, replied)
	}
}
