package command

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
)

// cmdFTPROFILE is FT.PROFILE index SEARCH|AGGREGATE|HYBRID [LIMITED] QUERY query
// [args]: the command's reply and RediSearch's profile of it, its iterators
// (with their read counts) and result processors. Times are measured
// here; per-iterator and per-processor times are not, and read 0.
func cmdFTPROFILE(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	idx, ok := searchIndexesFor(ctx).Peek(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	kind := strings.ToUpper(ctx.ArgString(1))
	if kind != "SEARCH" && kind != "AGGREGATE" && kind != "HYBRID" {
		return ctx.WriteError(errors.New("No `SEARCH`, `AGGREGATE`, or `HYBRID` provided")) //nolint:staticcheck // RediSearch's reply text
	}
	at := 2
	limited := strings.EqualFold(ctx.ArgString(at), "LIMITED")
	if limited {
		at++
	}
	if at >= ctx.ArgCount() || !strings.EqualFold(ctx.ArgString(at), "QUERY") || at+1 >= ctx.ArgCount() {
		return ctx.WriteError(search.CodedError("", "The QUERY keyword is expected"))
	}
	for i := at + 2; i < ctx.ArgCount(); i++ {
		if strings.EqualFold(ctx.ArgString(i), "WITHCURSOR") {
			return ctx.WriteError(errors.New("FT.PROFILE does not support cursor"))
		}
	}
	start := time.Now()
	if kind == "HYBRID" {
		hargs := make([]string, ctx.ArgCount()-at-1)
		for i := range hargs {
			hargs[i] = ctx.ArgString(at + 1 + i)
		}
		return runHybrid(ctx, ctx.ArgString(0), hargs, &hybridProfile{limited: limited}, start)
	}
	args := append([][]byte{ctx.Arg(0)}, ctx.Args[at+1:]...)
	var out bytes.Buffer
	w := resp.NewWriter(&out)
	resp3 := ctx.Writer.IsRESP3()
	w.SetRESP3(resp3)
	inner := NewContext("FT."+kind, args, ctx.Store, w)
	inner.router = ctx.router
	ran := &profiledFlow{}
	inner.profiled = ran
	handler := cmdFTSEARCH
	if kind == "AGGREGATE" {
		handler = cmdFTAGGREGATE
	}
	if err := handler(inner); err != nil {
		return err
	}
	w.Flush()
	results, err := resp.NewReader(&out).ReadValue()
	if err != nil {
		return err
	}
	if results.Type == resp.TypeError {
		// The query's error is the profile's, and counts as its.
		ctx.lastError = inner.lastError
		return ctx.WriteValue(results)
	}
	parsed := time.Since(start)
	command := searchCommand
	if kind == "AGGREGATE" {
		command = aggregateCommand
	}
	req, err := searchRequestFor(inner, idx, command)
	if err != nil {
		return ctx.WriteError(err)
	}
	// With search-workers on, RediSearch 8.12's loaders are safe loaders.
	safeLoader := searchWorkers() > 0
	query, err := search.ParseQuery(idx, inner.ArgString(1), req.opts)
	// An aggregation may have stopped before the query's last document.
	readLimit := -1
	if ran.aggregation != nil && !ran.docs.done {
		readLimit = ran.docs.at
	}
	var iters *search.IterProfile
	// A query whose vector nodes yield distances has them applied to its
	// results right after the index reads them.
	metrics := false
	if err == nil {
		iters = idx.Profile(ctx.Store, query, req.opts, readLimit)
		metrics = search.YieldsMetrics(query)
	} else {
		iters = &search.IterProfile{Type: "EMPTY", Estimate: -1}
	}
	matched := iters.Results
	rows := countReplyRows(results, resp3, req)
	var rps []*resp.Value
	rp := func(name string, n int) {
		rps = append(rps, profileMap(resp3, "Type", resp.SimpleString(name), "Time", profileTime(resp3, 0), "Results processed", resp.IntegerValue(int64(n))))
	}
	// loader is a loader's entry: a safe loader's, with the time it held
	// Redis' lock and, when it loads named fields, each field's loads.
	loader := func(n int, fields []string, loaded int) {
		rps = append(rps, loaderProfile(resp3, safeLoader, n, fields, loaded))
	}
	if kind == "SEARCH" {
		// RediSearch scores unless sorting by a field without WITHSCORES,
		// loads a sort field that is not SORTABLE before sorting, keeps the
		// top offset+num results and pages them when there is an offset.
		rp("Index", matched)
		if metrics {
			rp("Metrics Applier", matched)
		}
		if req.sortBy == "" && req.limit != 0 || req.withScores {
			rp("Scorer", matched)
		}
		if req.limit == 0 {
			rp("Counter", 1)
		} else {
			if req.sortBy != "" {
				if f := idx.Field(req.sortBy); f == nil || !f.Sortable {
					loader(matched, []string{req.sortBy}, matched)
				}
			}
			sorted := min(matched, req.offset+req.limit)
			rp("Sorter", processed(sorted, req.offset > 0 && matched >= req.offset+req.limit))
			if req.offset > 0 {
				rp("Pager/Limiter", min(max(sorted-req.offset, 0), req.limit))
			}
			if !req.noContent {
				loader(rows, nil, rows)
			}
		}
	} else {
		given := givenRows(ran.stages)
		for i, st := range ran.stages {
			switch st.name {
			case "":
			case loaderStage:
				loader(given[i], st.fields, st.loaded)
			default:
				rp(st.name, given[i])
			}
		}
	}
	total := profileTime(resp3, float64(time.Since(start).Microseconds())/1000)
	shard := profileMap(resp3, profileHeader(resp3, total, profileTime(resp3, float64(parsed.Microseconds())/1000), safeLoader,
		"Iterators profile", iterProfileValue(iters, resp3, limited),
		"Result processors profile", resp.ArrayValue(rps))...)
	profile := profileMap(resp3, "Shards", resp.ArrayValue([]*resp.Value{shard}), "Coordinator", emptyProfileMap(resp3))
	if resp3 {
		return ctx.WriteValue(resp.PairsValue([]*resp.Value{resp.SimpleString("Results"), results, resp.SimpleString("Profile"), profile}))
	}
	return ctx.WriteArray([]*resp.Value{results, profile})
}

// profileHeader is a profile's times and warnings, then rest: the time
// the query held Redis' lock only when search-workers run it (RediSearch
// 8.12 leaves it out otherwise).
func profileHeader(resp3 bool, total, parsing *resp.Value, workers bool, rest ...any) []any {
	kv := []any{"Total profile time", total, "Parsing time", parsing, "Workers queue time", profileTime(resp3, 0), "Pipeline creation time", profileTime(resp3, 0)}
	if workers {
		kv = append(kv, "Total GIL time", total)
	}
	kv = append(kv, "Warning", resp.ArrayValue([]*resp.Value{resp.SimpleString("None")}))
	return append(kv, rest...)
}

// loaderProfile is a loader's entry: RediSearch 8.12's safe loader's
// with search-workers, with the time it held Redis' lock, and, when it
// loads named fields, each field's loads.
func loaderProfile(resp3, safe bool, n int, fields []string, loaded int) *resp.Value {
	kv := []any{"Type", resp.SimpleString("Loader"), "Time", profileTime(resp3, 0), "Results processed", resp.IntegerValue(int64(n))}
	if safe {
		kv = []any{"Type", resp.SimpleString("Threadsafe-Loader"), "GIL-Time", profileTime(resp3, 0), "Time", profileTime(resp3, 0), "Results processed", resp.IntegerValue(int64(n))}
	}
	if len(fields) > 0 {
		per := make([]*resp.Value, len(fields))
		for i, f := range fields {
			per[i] = profileMap(resp3, "Field", resp.BulkString(f), "Time", profileTime(resp3, 0), "Results processed", resp.IntegerValue(int64(loaded)))
		}
		kv = append(kv, "Field loads profile", resp.ArrayValue(per))
	}
	return profileMap(resp3, kv...)
}

func profileMap(resp3 bool, kv ...any) *resp.Value {
	vals := make([]*resp.Value, 0, len(kv))
	for _, x := range kv {
		switch v := x.(type) {
		case string:
			vals = append(vals, resp.SimpleString(v))
		case *resp.Value:
			vals = append(vals, v)
		}
	}
	if resp3 {
		return resp.PairsValue(vals)
	}
	return resp.ArrayValue(vals)
}

func emptyProfileMap(resp3 bool) *resp.Value {
	if resp3 {
		return resp.PairsValue([]*resp.Value{})
	}
	return resp.ArrayValue([]*resp.Value{})
}

func profileTime(resp3 bool, ms float64) *resp.Value {
	if resp3 {
		return resp.DoubleValue(fpconvDtoa(ms))
	}
	return resp.BulkString(fpconvDtoa(ms))
}

func iterProfileValue(p *search.IterProfile, resp3, limited bool) *resp.Value {
	if p.Null {
		return resp.NullBulkString()
	}
	kv := []any{"Type", resp.SimpleString(p.Type)}
	if p.QueryType != "" {
		// RediSearch 8.12 sends a union of a term's expansions, which
		// names the term, as a bulk string.
		qt := resp.SimpleString(p.QueryType)
		if strings.Contains(p.QueryType, " - ") {
			qt = resp.BulkString(p.QueryType)
		}
		kv = append(kv, "Query type", qt)
	}
	if p.HasTerm {
		// RediSearch 8.12 sends a text or tag term as a bulk string.
		term := resp.SimpleString(p.Term)
		if p.Type == "TEXT" || p.Type == "TAG" {
			term = resp.BulkString(p.Term)
		}
		kv = append(kv, "Term", term)
	}
	kv = append(kv, "Time", profileTime(resp3, 0), "Number of reading operations", resp.IntegerValue(int64(p.Reads)))
	if p.Mode != "" {
		kv = append(kv, "Vector search mode", resp.SimpleString(p.Mode))
	}
	if len(p.Batches) == 3 {
		kv = append(kv, "Batches number", resp.IntegerValue(p.Batches[0]), "Largest batch size", resp.IntegerValue(p.Batches[1]), "Largest batch iteration (zero based)", resp.IntegerValue(p.Batches[2]))
	}
	switch {
	case p.Container && p.Type == "UNION" && limited && p.QueryType != "UNION" && !strings.HasPrefix(p.QueryType, "GEO"):
		kv = append(kv, "Child iterators", resp.SimpleString("The number of iterators in the union is "+strconv.Itoa(len(p.Children))))
	case p.Container:
		children := make([]*resp.Value, len(p.Children))
		for i, c := range p.Children {
			children[i] = iterProfileValue(c, resp3, limited)
		}
		kv = append(kv, "Child iterators", resp.ArrayValue(children))
	case p.Child != nil:
		kv = append(kv, "Child iterator", iterProfileValue(p.Child, resp3, limited))
	}
	if p.Estimate >= 0 {
		kv = append(kv, "Estimated number of matches", resp.IntegerValue(int64(p.Estimate)))
	}
	return profileMap(resp3, kv...)
}

// countReplyRows counts the rows of an FT.SEARCH or FT.AGGREGATE reply.
func countReplyRows(v *resp.Value, resp3 bool, req *searchRequest) int {
	if resp3 {
		if r := pairsField(v, "results"); r != nil {
			return len(r.Array)
		}
		return 0
	}
	if v.Type != resp.TypeArray || len(v.Array) == 0 {
		return 0
	}
	n := len(v.Array) - 1
	width := max(0, len(req.required)-requiredFrom(req.withSortKeys))
	for _, on := range []bool{req.searching, req.withScores, req.withPayloads, req.withSortKeys, !req.noContent} {
		if on {
			width++
		}
	}
	return n / max(width, 1)
}

// processed is a result processor's "Results processed": what it yielded,
// less one when the processor after it stopped asking before its end, as
// RediSearch counts the calls that returned a result.
func processed(n int, stoppedEarly bool) int {
	if stoppedEarly && n > 0 {
		return n - 1
	}
	return n
}

// profiledFlow is where FT.PROFILE finds the aggregation it describes.
type profiledFlow struct{ *aggregation }
