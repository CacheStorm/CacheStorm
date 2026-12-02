package command

import (
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
)

// hybridProfile is what FT.PROFILE ... HYBRID asks of FT.HYBRID.
type hybridProfile struct {
	limited bool
}

// profile describes an FT.HYBRID as RediSearch 8.12's FT.PROFILE does:
// each subquery is a pipeline of its own on the shard, its iterators
// then its processors up to a depleter the merger reads its window from,
// and the coordinator merges them and runs the tail.
func (run *hybridRun) profile(ctx *Context, resp3 bool, start time.Time) *resp.Value {
	h := run.h
	window := int(h.window)
	safe := searchWorkers() > 0
	elapsed := func() *resp.Value {
		return profileTime(resp3, float64(time.Since(start).Microseconds())/1000)
	}
	rp := func(name string, n int) *resp.Value {
		return profileMap(resp3, "Type", resp.SimpleString(name), "Time", profileTime(resp3, 0), "Results processed", resp.IntegerValue(int64(n)))
	}
	// The merger reads up to the window from each depleter, which
	// counts the reads that gave a result less one, as profiles do.
	depleted := func(n int) int {
		if n < window {
			return n
		}
		return window - 1
	}
	depleter := "Depleter"
	if safe {
		depleter = "Threadsafe-Depleter"
	}
	shard := func(iters *search.IterProfile, rps []*resp.Value) *resp.Value {
		return profileMap(resp3, profileHeader(resp3, elapsed(), profileTime(resp3, 0), safe,
			"Iterators profile", iterProfileValue(iters, resp3, run.prof.limited),
			"Result processors profile", resp.ArrayValue(rps))...)
	}
	// A subquery's LOAD steps are a loader each, of the fields it is
	// the first to load (the key and score without one) unless the index
	// keeps their values as they were.
	subLoader := func(loaders []loaderStep, n int, rps []*resp.Value) []*resp.Value {
		for _, st := range loaders {
			rps = append(rps, loaderProfile(resp3, safe, n, st.fields, n))
		}
		return rps
	}
	// The text subquery sorts its matches by score, keeping the window.
	n := run.textMatched
	sorted := min(n, window)
	textRPs := []*resp.Value{rp("Index", n), rp("Scorer", n), rp("Sorter", sorted)}
	textRPs = subLoader(run.textLoaders, sorted, textRPs)
	textRPs = append(textRPs, rp(depleter, depleted(sorted)))
	text := shard(run.idx.Profile(ctx.Store, run.textNode, run.textOpts, -1), textRPs)
	// The vector subquery yields its distances, normalized.
	v := len(run.vecHits)
	vecRPs := []*resp.Value{rp("Index", v), rp("Metrics Applier", v)}
	if h.explain {
		// EXPLAINSCORE scores the vector subquery too, for its explanation.
		vecRPs = append(vecRPs, rp("Scorer", v))
	}
	vecRPs = append(vecRPs, rp("Vector Normalizer", v))
	vecRPs = subLoader(run.vecLoaders, v, vecRPs)
	vecRPs = append(vecRPs, rp(depleter, depleted(v)))
	vec := shard(run.idx.Profile(ctx.Store, run.vecNode, run.vecOpts, -1), vecRPs)
	// The coordinator's tail, replayed over what its steps did.
	var steps []profileStep
	for _, ts := range run.steps {
		if len(ts.loadKeys) > 0 {
			fields := make([]string, len(ts.loadKeys))
			for i, k := range ts.loadKeys {
				fields[i] = k.name
			}
			steps = append(steps, profileStep{name: "Loader", fields: fields})
		}
		switch ts.kind {
		case hsApply:
			steps = append(steps, profileStep{name: "Projector - " + search.ProfileExprType(ts.expr)})
		case hsFilter:
			steps = append(steps, profileStep{name: "Filter - " + search.ProfileExprType(ts.expr)})
		case hsGroup:
			steps = append(steps, profileStep{name: "Grouper"})
		case hsArrange:
			if h.noRows {
				steps = append(steps, profileStep{name: "Counter"})
				break
			}
			steps = append(steps, profileStep{name: "Sorter", offset: int(ts.offset), limit: int(ts.limit)})
			if ts.offset > 0 {
				steps = append(steps, profileStep{name: "Pager/Limiter", offset: int(ts.offset), limit: int(ts.limit)})
			}
		}
	}
	counts, _, loaded := simulateProcessors(steps, &run.trace, false)
	coordRPs := []*resp.Value{rp("Hybrid Merger", counts[0])}
	for k, st := range steps {
		if st.name == "Loader" {
			coordRPs = append(coordRPs, loaderProfile(resp3, false, counts[k+1], st.fields, loaded[k]))
			continue
		}
		coordRPs = append(coordRPs, rp(st.name, counts[k+1]))
	}
	coord := profileMap(resp3, profileHeader(resp3, elapsed(), profileTime(resp3, 0), safe,
		"Result processors profile", resp.ArrayValue(coordRPs))...)
	shards := resp.ArrayValue([]*resp.Value{profileMap(resp3, "SEARCH", text, "VSIM", vec)})
	return profileMap(resp3, "Shards", shards, "Coordinator", coord)
}
