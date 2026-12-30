package command

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/search"
)

func numberFlow(n int) *flow {
	idx := &search.Index{}
	f := &flow{}
	at := 0
	f.from("Index", func() (*search.Row, error) {
		if at == n {
			return nil, nil
		}
		r := idx.NewRow(nil)
		r.SetFloat("n", float64(at))
		at++
		f.total++
		return r, nil
	})
	return f
}

func parsedExpr(t *testing.T, text string) *search.Expr {
	t.Helper()
	expr, err := search.ParseExpr(text)
	if err != nil {
		t.Fatal(err)
	}
	return expr
}

func rowNumbers(rows []*search.Row) []float64 {
	var out []float64
	for _, r := range rows {
		n, _ := r.Number("n")
		out = append(out, n)
	}
	return out
}

func TestFlowStopsAtAFullPage(t *testing.T) {
	f := numberFlow(5)
	f.load(nil, false, func(*search.Row) {})
	f.filter(parsedExpr(t, "@n!=0 && @n!=2"))
	f.page(1, 1)
	rows, err := f.read(math.MaxInt)
	if err != nil || !slices.Equal(rowNumbers(rows), []float64{3}) {
		t.Fatalf("rows %v, %v", rowNumbers(rows), err)
	}
	if got := givenRows(f.stages); !slices.Equal(got, []int{3, 3, 1, 1}) {
		t.Errorf("stages gave %v", got)
	}
	if f.total != 2 {
		t.Errorf("total %d: four rows read, two dropped", f.total)
	}
}

func TestFlowLoaderReadsAhead(t *testing.T) {
	for _, c := range []struct {
		offset, limit, read, total int
	}{
		{0, 2, math.MaxInt, 10},
		{0, 2, 1, 1},
		{3, 2, math.MaxInt, 5},
		{3, 2, 1, 4},
	} {
		f := numberFlow(10)
		f.load(nil, true, func(*search.Row) {})
		f.page(c.offset, c.limit)
		if _, err := f.read(c.read); err != nil || f.total != c.total {
			t.Errorf("LIMIT %d %d read %d: total %d, %v, want %d", c.offset, c.limit, c.read, f.total, err, c.total)
		}
	}
}

// A loader before a page fills only the rows that page takes. What is counted and
// given is what a loader that fills them all, one that names no fields, has.
func TestFlowLoadsWhatThePageTakes(t *testing.T) {
	apply := func(f *flow) { f.apply(parsedExpr(t, "@n + 1"), "m") }
	filter := func(f *flow) { f.filter(parsedExpr(t, "@n > 4")) }
	for _, c := range []struct {
		offset, limit, read int
		steps               func(f *flow)
		filled              int
	}{
		{0, 2, math.MaxInt, nil, 2},
		{3, 2, math.MaxInt, nil, 5},
		{0, 3, 1, nil, 3},
		{2, 3, 2, nil, 5},
		{0, 20, math.MaxInt, nil, 9},
		{0, 2, math.MaxInt, apply, 2},
		{0, 2, math.MaxInt, filter, 9},
	} {
		run := func(fields []string) (filled int, seen []string) {
			f := numberFlow(10)
			f.gone = func(r *search.Row) bool { n, _ := r.Number("n"); return n == 1 }
			f.load(fields, true, func(*search.Row) { filled++ })
			if c.steps != nil {
				c.steps(f)
			}
			f.page(c.offset, c.limit)
			for {
				rows, err := f.read(c.read)
				if err != nil {
					t.Fatal(err)
				}
				seen = append(seen, fmt.Sprint(rowNumbers(rows), f.total, givenRows(f.stages), f.stages[1].loaded))
				if len(rows) < c.read {
					return filled, seen
				}
			}
		}
		filled, got := run([]string{"n"})
		_, want := run(nil)
		if filled != c.filled || !slices.Equal(got, want) {
			t.Errorf("LIMIT %d %d read %d: %d filled, want %d; %v, want %v", c.offset, c.limit, c.read, filled, c.filled, got, want)
		}
	}
}

func TestFlowGathersOnceAcrossReads(t *testing.T) {
	f := numberFlow(4)
	gathered := 0
	f.gather("Sorter", func(rows []*search.Row) ([]*search.Row, error) {
		gathered++
		slices.Reverse(rows)
		return rows, nil
	})
	for _, want := range [][]float64{{3, 2, 1}, {0}} {
		if rows, err := f.read(3); err != nil || !slices.Equal(rowNumbers(rows), want) {
			t.Errorf("read %v, %v, want %v", rowNumbers(rows), err, want)
		}
	}
	if gathered != 1 {
		t.Errorf("gathered %d times", gathered)
	}
}

func TestFlowErrorEndsTheRead(t *testing.T) {
	f := numberFlow(5)
	f.each("", func(r *search.Row) error {
		if n, _ := r.Number("n"); n == 2 {
			return errNotEvaluated
		}
		return nil
	})
	rows, err := f.read(math.MaxInt)
	if !errors.Is(err, errNotEvaluated) || !slices.Equal(rowNumbers(rows), []float64{0, 1}) {
		t.Errorf("rows %v, %v", rowNumbers(rows), err)
	}
}

// The replies are Redis 8.12's.
func TestAggregateCursorTotals(t *testing.T) {
	searchDialect1(t)
	h := newCursorHarness(t)
	for _, c := range []struct {
		steps string
		want  []string
	}{
		{"WITHCOUNT SORTBY 1 @n FILTER @n!=3", []string{"5/2", "4/2", "4/0"}},
		{"SORTBY 1 @n FILTER @n!=3", []string{"5/2", "0/2", "0/0"}},
		{"WITHCOUNT", []string{"5/2", "5/2", "5/1"}},
		{"FILTER @n>1 LOAD * LIMIT 1 3", []string{"3/2", "1/1"}},
		{"LOAD 1 @t FILTER @n!=1 LOAD *", []string{"2/2", "2/2", "0/0"}},
		{"LIMIT 0 0", []string{"5/0"}},
		{"WITHCOUNT APPLY log(@g) AS x", []string{"error"}},
	} {
		args := append([]string{"FT.AGGREGATE", "i", "*"}, strings.Fields(c.steps)...)
		if got := readCounts(h, append(args, "WITHCURSOR", "COUNT", "2")); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.steps, got, c.want)
		}
	}
}

// readCounts reads a cursor to its end and gives each reply's total and
// rows.
func readCounts(h *cursorHarness, args []string) []string {
	var out []string
	for {
		reply := h.do(args...)
		m := chunkHead.FindStringSubmatch(reply)
		if m == nil {
			return append(out, "error")
		}
		rows, _ := strconv.Atoi(m[1])
		out = append(out, m[2]+"/"+strconv.Itoa(rows-1))
		if !strings.HasSuffix(reply, "<cid>\r\n") {
			return out
		}
		args = []string{"FT.CURSOR", "READ", "i", "$C"}
	}
}

var chunkHead = regexp.MustCompile(`^\*2\r\n\*(\d+)\r\n:(\d+)\r\n`)

func TestAggregateCursorOverChangedDocuments(t *testing.T) {
	searchDialect1(t)
	for _, c := range []struct {
		name, steps string
		change      []string
		want        []string
	}{
		{"another field", "LOAD 1 @t", []string{"HSET", "d:3", "other", "x"}, []string{"2/2", "2/2", "1/1"}},
		{"written", "LOAD 1 @t", []string{"HSET", "d:3", "t", "x"}, []string{"2/2", "2/2", "0/0"}},
		{"deleted once sorted", "WITHCOUNT SORTBY 1 @n LOAD 1 @t", []string{"DEL", "d:3"}, []string{"5/2", "4/2", "4/0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newCursorHarness(t)
			got := []string{}
			args := append([]string{"FT.AGGREGATE", "i", "*"}, strings.Fields(c.steps)...)
			first := chunkHead.FindStringSubmatch(h.do(append(args, "WITHCURSOR", "COUNT", "2")...))
			rows, _ := strconv.Atoi(first[1])
			got = append(got, first[2]+"/"+strconv.Itoa(rows-1))
			h.do(c.change...)
			got = append(got, readCounts(h, []string{"FT.CURSOR", "READ", "i", "$C"})...)
			if !slices.Equal(got, c.want) {
				t.Errorf("%v, want %v", got, c.want)
			}
		})
	}
}
