package command

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/cachestorm/cachestorm/internal/fpconv"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// The FT commands follow RediSearch, the search module built into Redis 8:
// an index covers the HASH or JSON keys under its prefixes and queries read
// those keys as they run. Replies were checked against Redis 8.2. FT.ADD,
// FT.DEL and FT.GET, which RediSearch 2 dropped, remain for old AOF files:
// FT.ADD writes the document as a hash, as FT.SAFEADD, its alias, does.

func RegisterSearchCommands(router *Router) {
	for name, handler := range map[string]func(*Context) error{
		"FT.CREATE": cmdFTCREATE, "FT.DROPINDEX": cmdFTDROPINDEX, "FT.INFO": cmdFTINFO,
		"FT.SEARCH": cmdFTSEARCH, "FT.AGGREGATE": cmdFTAGGREGATE, "FT._LIST": cmdFTLIST,
		"FT.TAGVALS": cmdFTTAGVALS, "FT.ALIASADD": cmdFTALIASADD, "FT.ALIASDEL": cmdFTALIASDEL,
		"FT.ALIASUPDATE": cmdFTALIASUPDATE, "FT.ALIASLIST": cmdFTALIASLIST, "FT.EXPLAIN": cmdFTEXPLAIN,
		"FT.ADD": cmdFTADD, "FT.SAFEADD": cmdFTADD, "FT.DEL": cmdFTDEL, "FT.GET": cmdFTGET, "FT.ALTER": cmdFTALTER,
		"FT.CURSOR": cmdFTCURSOR, "FT.SYNUPDATE": cmdFTSYNUPDATE, "FT.SYNDUMP": cmdFTSYNDUMP,
		"FT.SYNADD": cmdFTSYNADD, "FT.DICTADD": cmdFTDICTADD, "FT.DICTDEL": cmdFTDICTDEL,
		"FT.DICTDUMP": cmdFTDICTDUMP, "FT.SPELLCHECK": cmdFTSPELLCHECK,
		"FT.EXPLAINCLI": cmdFTEXPLAINCLI, "FT.CONFIG": cmdFTCONFIG, "FT.PROFILE": cmdFTPROFILE, "FT.MGET": cmdFTMGET, "FT.DROP": cmdFTDROPINDEX,
		"FT._DROPIFX": cmdFTDROPIFX, "FT._DROPINDEXIFX": cmdFTDROPIFX, "FT._CREATEIFNX": cmdFTCREATEIFNX,
		"FT._ALTERIFNX": cmdFTALTERIFNX, "FT._ALIASADDIFNX": cmdFTALIASADDIFNX, "FT._ALIASDELIFX": cmdFTALIASDELIFX,
		"FT.HYBRID": cmdFTHYBRID,
	} {
		switch name {
		case "FT.SEARCH", "FT.AGGREGATE", "FT.PROFILE", "FT.CURSOR", "FT.SPELLCHECK", "FT.HYBRID":
			handler = countSearchQuery(name, handler)
		}
		router.Register(&CommandDef{Name: name, Handler: handler})
	}
}

func searchIndexesFor(ctx *Context) *search.IndexManager {
	if r := ctx.dispatcher(); r != nil {
		if m := r.SearchIndexes(); m != nil {
			return m
		}
	}
	return search.GetIndexManager()
}

// errNoSuchIndex is RediSearch 8.12's error for an index name it does not
// know, in every FT command.
func errNoSuchIndex(name string) error {
	return search.CodedError("SEARCH_INDEX_NOT_FOUND ", "Index not found: "+name)
}

// ftArityError is RediSearch's arity error, which RediSearch 8.12 gives
// the command's own name (8.2 named its internal _FT command).
func ftArityError(_ *Context, name string) error {
	return errors.New("ERR wrong number of arguments for '" + name + "' command")
}

func cmdFTCREATE(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(ftArityError(ctx, "FT.CREATE"))
	}
	if ctx.DB != 0 {
		return ctx.WriteError(errors.New("Cannot create index on db != 0")) //nolint:staticcheck // RediSearch's reply text
	}
	args := make([]string, ctx.ArgCount()-1)
	for i := range args {
		args[i] = ctx.ArgString(i + 1)
	}
	// RediSearch refuses an existing name before it reads the arguments.
	if searchIndexesFor(ctx).Exists(ctx.ArgString(0)) {
		return ctx.WriteError(search.ErrIndexExists)
	}
	idx, err := search.ParseIndex(ctx.ArgString(0), args)
	if err != nil {
		return ctx.WriteError(err)
	}
	if err := searchIndexesFor(ctx).Create(idx); err != nil {
		return ctx.WriteError(err)
	}
	if idx.SkipInitialScan {
		idx.OpenEmpty(ctx.Store)
	} else {
		idx.Open(ctx.Store)
	}
	return ctx.WriteOK()
}

// indexDocuments returns the documents of idx in the current database that
// still hold, by key name; keys limits them when not nil.
func indexDocuments(ctx *Context, idx *search.Index, keys map[string]bool) []*search.Document {
	all, _ := idx.Documents(ctx.Store)
	docs := make([]*search.Document, 0, len(all))
	for _, d := range all {
		if keys != nil && !keys[d.Key] {
			continue
		}
		if d = idx.Fresh(ctx.Store, d); d != nil {
			docs = append(docs, d)
		}
	}
	search.SortByID(docs)
	return docs
}

// cmdFTALTER is FT.ALTER index [SKIPINITIALSCAN] SCHEMA ADD field options ...
func cmdFTALTER(ctx *Context) error {
	if ctx.ArgCount() < 4 {
		return ctx.WriteError(ftArityError(ctx, "FT.ALTER"))
	}
	manager := searchIndexesFor(ctx)
	idx, ok := manager.Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	i := 1
	skip := strings.EqualFold(ctx.ArgString(i), "SKIPINITIALSCAN")
	if skip {
		i++
	}
	if !strings.EqualFold(ctx.ArgString(i), "SCHEMA") {
		return ctx.WriteError(errors.New("ALTER must be followed by SCHEMA")) //nolint:staticcheck // RediSearch's reply text
	}
	if i+1 >= ctx.ArgCount() || !strings.EqualFold(ctx.ArgString(i+1), "ADD") {
		return ctx.WriteError(errors.New("Unknown action passed to ALTER SCHEMA")) //nolint:staticcheck // RediSearch's reply text
	}
	args := make([]string, 0, ctx.ArgCount()-i-2)
	for j := i + 2; j < ctx.ArgCount(); j++ {
		args = append(args, ctx.ArgString(j))
	}
	altered, err := idx.Alter(args, skip)
	if err != nil {
		return ctx.WriteError(err)
	}
	manager.Replace(altered)
	return ctx.WriteOK()
}

// cmdFTDROPINDEX is FT.DROPINDEX index [DD] and the older FT.DROP index
// [KEEPDOCS], which deletes the documents unless told to keep them.
func cmdFTDROPINDEX(ctx *Context) error {
	if ctx.ArgCount() < 1 || ctx.ArgCount() > 2 {
		if ctx.ArgCount() > 2 {
			// RediSearch 8.12 still names the internal command here.
			return ctx.WriteError(errors.New("ERR wrong number of arguments for '_" + ctx.Command + "' command"))
		}
		return ctx.WriteError(arityError(ctx.Command))
	}
	manager := searchIndexesFor(ctx)
	idx, ok := manager.Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	drop := ctx.Command == "FT.DROP"
	delDocs := drop
	if ctx.ArgCount() == 2 {
		switch arg := ctx.ArgString(1); {
		case strings.EqualFold(arg, "_FORCEKEEPDOCS"):
			delDocs = false
		case drop && strings.EqualFold(arg, "KEEPDOCS"):
			delDocs = false
		case !drop && strings.EqualFold(arg, "DD"):
			delDocs = true
		default:
			return ctx.WriteError(search.CodedError("SEARCH_ARG_UNRECOGNIZED ", "Unknown argument"))
		}
	}
	if delDocs {
		for _, doc := range indexDocuments(ctx, idx, nil) {
			ctx.Store.Delete(doc.Key)
		}
	}
	manager.Drop(idx.Name)
	return ctx.WriteOK()
}

// The _IFNX and _IFX variants, which RediSearch's coordinator sends to
// shards, succeed when there is nothing to do.
func cmdFTDROPIFX(ctx *Context) error {
	if ctx.ArgCount() >= 1 && ctx.ArgCount() <= 2 {
		if _, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0)); !ok {
			return ctx.WriteOK()
		}
	}
	return cmdFTDROPINDEX(ctx)
}

func cmdFTCREATEIFNX(ctx *Context) error {
	if ctx.ArgCount() >= 4 {
		if _, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0)); ok {
			return ctx.WriteOK()
		}
	}
	return cmdFTCREATE(ctx)
}

func cmdFTALTERIFNX(ctx *Context) error {
	if ctx.ArgCount() >= 4 {
		if idx, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0)); ok {
			at := 2
			if strings.EqualFold(ctx.ArgString(1), "SKIPINITIALSCAN") {
				at = 3
			}
			if at+1 < ctx.ArgCount() && strings.EqualFold(ctx.ArgString(at), "ADD") && idx.Field(ctx.ArgString(at+1)) != nil {
				return ctx.WriteOK()
			}
		}
	}
	return cmdFTALTER(ctx)
}

func cmdFTALIASADDIFNX(ctx *Context) error {
	if ctx.ArgCount() == 2 {
		m := searchIndexesFor(ctx)
		if target, ok := m.Get(ctx.ArgString(0)); ok {
			if idx, ok := m.Get(ctx.ArgString(1)); ok && idx == target {
				return ctx.WriteOK()
			}
		}
	}
	return cmdFTALIASADD(ctx)
}

func cmdFTALIASDELIFX(ctx *Context) error {
	if ctx.ArgCount() == 1 && !searchIndexesFor(ctx).HasAlias(ctx.ArgString(0)) {
		return ctx.WriteOK()
	}
	return cmdFTALIASDEL(ctx)
}

// cmdFTEXPLAINCLI is FT.EXPLAIN with the tree's lines as an array.
func cmdFTEXPLAINCLI(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	if _, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0)); !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	tree, err := explainQuery(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	lines := strings.Split(tree, "\n")
	vals := make([]*resp.Value, len(lines))
	for i, l := range lines {
		vals[i] = resp.SimpleString(l)
	}
	return ctx.WriteArray(vals)
}

// cmdFTMGET is FT.MGET index key [key ...]: each document's fields, or a
// null for a key the index does not hold.
func cmdFTMGET(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	idx, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	out := make([]*resp.Value, 0, ctx.ArgCount()-1)
	for i := 1; i < ctx.ArgCount(); i++ {
		key := ctx.ArgString(i)
		entry, exists := ctx.Store.Get(key)
		var doc *search.Document
		if exists && idx.Covers(key) {
			doc, _ = idx.Load(key, entry, true)
		}
		if doc == nil {
			out = append(out, resp.NullBulkString())
			continue
		}
		out = append(out, documentReply(idx, doc, &searchRequest{}, nil, nil, nil))
	}
	return ctx.WriteArray(out)
}

// cmdFTLIST is FT._LIST [WITHCLUSTERSTATE]. RediSearch 8.10's
// WITHCLUSTERSTATE answers each index with its state (always "ok" outside a
// cluster) and refuses any other argument.
func cmdFTLIST(ctx *Context) error {
	if ctx.ArgCount() > 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	names := searchIndexesFor(ctx).List()
	// WITHCLUSTERSTATE (RediSearch 8.10) adds each one's state; another
	// argument is refused.
	if ctx.ArgCount() == 1 && !strings.EqualFold(ctx.ArgString(0), "WITHCLUSTERSTATE") {
		return ctx.WriteError(search.CodedError("SEARCH_ARG_UNRECOGNIZED ", "Unknown argument"))
	}
	if ctx.ArgCount() == 1 {
		out := make([]*resp.Value, len(names))
		for i, n := range names {
			out[i] = resp.PairsValue([]*resp.Value{
				resp.SimpleString("index"), resp.BulkString(n),
				resp.SimpleString("status"), resp.SimpleString("ok"),
			})
		}
		return ctx.WriteArray(out)
	}
	out := make([]*resp.Value, len(names))
	for i, n := range names {
		out[i] = resp.SimpleString(n)
	}
	return ctx.WriteValue(resp.SetValue(out))
}

func cmdFTINFO(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	idx, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	resp3 := ctx.Writer.IsRESP3()
	keyType := "HASH"
	if idx.JSON {
		keyType = "JSON"
	}
	prefixes := make([]*resp.Value, len(idx.Prefixes))
	for i, p := range idx.Prefixes {
		prefixes[i] = resp.SimpleString(p)
	}
	ss := resp.SimpleString
	num := func(f float64) *resp.Value { return resp.DoubleValue(fpconv.D2string(f)) }
	attrs := make([]*resp.Value, 0, len(idx.Fields))
	for _, f := range idx.Fields {
		a := []*resp.Value{ss("identifier"), ss(f.Identifier), ss("attribute"), ss(f.Name), ss("type"), ss(f.Type.String())}
		switch f.Type {
		case search.FieldText:
			a = append(a, ss("WEIGHT"), num(f.Weight))
		case search.FieldVector:
			v := f.Vector
			a = append(a, ss("algorithm"), ss(v.Algorithm), ss("data_type"), ss(v.Type),
				ss("dim"), resp.IntegerValue(int64(v.Dim)), ss("distance_metric"), ss(v.Metric))
			param := func(name string, def int64) int64 {
				for _, p := range v.Params {
					if p[0] == name {
						if x, err := strconv.ParseInt(p[1], 10, 64); err == nil {
							return x
						}
					}
				}
				return def
			}
			switch v.Algorithm {
			case "HNSW":
				a = append(a, ss("M"), resp.IntegerValue(param("M", 16)), ss("ef_construction"), resp.IntegerValue(param("EF_CONSTRUCTION", 200)),
					ss("ef_runtime"), resp.IntegerValue(param("EF_RUNTIME", 10)))
			case "SVS-VAMANA":
				a = append(a, ss("graph_max_degree"), resp.IntegerValue(param("GRAPH_MAX_DEGREE", 32)),
					ss("construction_window_size"), resp.IntegerValue(param("CONSTRUCTION_WINDOW_SIZE", 200)))
				compressed := false
				for _, p := range v.Params {
					compressed = compressed || p[0] == "COMPRESSION"
				}
				if compressed {
					// Without Intel's LVQ the vector library quantizes
					// every compression to 8-bit scalars.
					a = append(a, ss("compression"), ss("GlobalSQ8"), ss("training_threshold"), resp.IntegerValue(param("TRAINING_THRESHOLD", 10240)))
				} else {
					a = append(a, ss("compression"), ss("NO_COMPRESSION"))
				}
			}
		case search.FieldTag:
			sep := ""
			if f.Separator != 0 {
				sep = string(f.Separator)
			}
			a = append(a, ss("SEPARATOR"), ss(sep))
		case search.FieldGeoShape:
			a = append(a, ss("coord_system"), ss(f.CoordSystem))
		}
		// The flags in RediSearch's order; a sortable NUMERIC, or TAG
		// kept as written, is unnormalised. RESP3 lists them under
		// "flags".
		var flags []*resp.Value
		if f.Type == search.FieldTag && f.CaseSensitive {
			flags = append(flags, ss("CASESENSITIVE"))
		}
		if f.Sortable {
			flags = append(flags, ss("SORTABLE"))
			if f.UNF || f.Type == search.FieldNumeric || f.Type == search.FieldTag && f.CaseSensitive {
				flags = append(flags, ss("UNF"))
			}
		}
		if f.NoStem {
			flags = append(flags, ss("NOSTEM"))
		}
		if f.NoIndex {
			flags = append(flags, ss("NOINDEX"))
		}
		if f.WithSuffixTrie {
			flags = append(flags, ss("WITHSUFFIXTRIE"))
		}
		if f.IndexEmpty {
			flags = append(flags, ss("INDEXEMPTY"))
		}
		if f.IndexMissing {
			flags = append(flags, ss("INDEXMISSING"))
		}
		if resp3 {
			if flags == nil {
				flags = []*resp.Value{}
			}
			attrs = append(attrs, resp.PairsValue(append(a, ss("flags"), resp.ArrayValue(flags))))
		} else {
			attrs = append(attrs, resp.ArrayValue(append(a, flags...)))
		}
	}
	in := idx.Info(ctx.Store)
	idle, total, own := searchIndexesFor(ctx).CursorStats(idx)
	records := in.TextRecords + in.TagRecords + in.NumericRecords
	// RediSearch's memory figures, estimated from what this index keeps:
	// its inverted lists (about a varint per record and a block header
	// per term or tag value), positions, the document and key tables and
	// the sortable values.
	const mb = 1 << 20
	blocks := in.Blocks
	inverted := float64(records*8 + blocks*48)
	offsets := float64(in.TextRecords)
	docTable := float64(in.Docs*96 + 16*1024)
	keyTable := float64(in.Docs * 48)
	sortable := 0.0
	for _, f := range idx.Fields {
		if f.Sortable {
			sortable += float64(in.Docs * 32)
		}
	}
	tagOverhead, textOverhead := float64(in.TagValues*64), float64(in.Terms*32)
	// RediSearch 8.12 divides in single precision and replies with a
	// double.
	num32 := func(a, b float64) *resp.Value {
		return resp.DoubleValue(fpconv.D2string(float64(float32(a) / float32(b))))
	}
	ratio := func(a, b float64) *resp.Value {
		if b == 0 {
			return resp.DoubleValue("nan")
		}
		return num32(a, b)
	}
	dialects := make([]*resp.Value, 0, 8)
	for d := 1; d <= 4; d++ {
		dialects = append(dialects, ss("dialect_"+strconv.Itoa(d)), resp.IntegerValue(int64(in.Dialects>>(d-1)&1)))
	}
	indexErrors := func(es search.IndexErrorStats, withStatus bool) *resp.Value {
		last, lastKey := "N/A", "N/A"
		if es.Count > 0 {
			last, lastKey = es.Last, es.LastKey
		}
		e := []*resp.Value{ss("indexing failures"), resp.IntegerValue(es.Count), ss("last indexing error"), ss(last),
			ss("last indexing error key"), resp.BulkString(lastKey)}
		if withStatus {
			e = append(e, ss("background indexing status"), ss("OK"))
		}
		return resp.PairsValue(e)
	}
	fieldStats := make([]*resp.Value, 0, len(idx.Fields))
	for i, f := range idx.Fields {
		st := []*resp.Value{ss("identifier"), ss(f.Identifier), ss("attribute"), ss(f.Name), ss("Index Errors"), indexErrors(idx.FieldErrors(i), false)}
		if f.Type == search.FieldVector {
			// A vector field's memory: its vectors and their graph.
			st = append(st, ss("memory"), resp.IntegerValue(int64(in.Vectors[i]*f.Vector.Dim*8)), ss("marked_deleted"), resp.IntegerValue(0),
				ss("direct_hnsw_insertions"), resp.IntegerValue(0), ss("flat_buffer_size"), resp.IntegerValue(0))
		}
		fieldStats = append(fieldStats, resp.PairsValue(st))
	}
	return ctx.WriteValue(resp.PairsValue([]*resp.Value{
		ss("index_name"), ss(idx.Name),
		ss("index_options"), resp.ArrayValue(indexOptions(idx)),
		ss("index_definition"), resp.PairsValue(indexDefinition(idx, keyType, prefixes, num)),
		ss("attributes"), resp.ArrayValue(attrs),
		ss("num_docs"), resp.IntegerValue(int64(in.Docs)),
		ss("max_doc_id"), resp.IntegerValue(in.MaxDocID),
		ss("num_terms"), resp.IntegerValue(int64(in.Terms)),
		ss("num_records"), resp.IntegerValue(int64(records)),
		ss("inverted_sz_mb"), num32(inverted, mb),
		ss("vector_index_sz_mb"), num(0),
		ss("total_inverted_index_blocks"), resp.IntegerValue(int64(blocks)),
		ss("offset_vectors_sz_mb"), num32(offsets, mb),
		ss("doc_table_size_mb"), num32(docTable, mb),
		ss("sortable_values_size_mb"), num32(sortable, mb),
		ss("key_table_size_mb"), num32(keyTable, mb),
		ss("tag_overhead_sz_mb"), num32(tagOverhead, mb),
		ss("text_overhead_sz_mb"), num32(textOverhead, mb),
		ss("total_index_memory_sz_mb"), num32(inverted+offsets+docTable+sortable+keyTable+tagOverhead+textOverhead, mb),
		ss("geoshapes_sz_mb"), num(0),
		ss("records_per_doc_avg"), ratio(float64(records), float64(in.Docs)),
		ss("bytes_per_record_avg"), ratio(inverted, float64(records)),
		ss("offsets_per_term_avg"), ratio(offsets, float64(records)),
		ss("offset_bits_per_record_avg"), ratio(offsets*8, float64(in.TextRecords)),
		ss("hash_indexing_failures"), resp.IntegerValue(idx.IndexErrors().Count),
		ss("total_indexing_time"), num(0),
		ss("indexing"), resp.IntegerValue(0),
		ss("percent_indexed"), num(1),
		ss("number_of_uses"), resp.IntegerValue(in.Uses),
		ss("number_of_admin_ops"), resp.IntegerValue(in.AdminOps),
		ss("cleaning"), resp.IntegerValue(0),
		ss("gc_stats"), resp.PairsValue([]*resp.Value{
			ss("bytes_collected"), num(0), ss("total_ms_run"), num(0), ss("total_cycles"), num(0),
			ss("average_cycle_time_ms"), resp.DoubleValue("nan"), ss("last_run_time_ms"), num(0),
			ss("gc_numeric_trees_missed"), num(0), ss("gc_blocks_denied"), num(0),
		}),
		ss("cursor_stats"), resp.PairsValue([]*resp.Value{
			ss("global_idle"), resp.IntegerValue(int64(idle)),
			ss("global_total"), resp.IntegerValue(int64(total)),
			ss("index_capacity"), resp.IntegerValue(int64(search.IndexCursorLimit())),
			ss("index_total"), resp.IntegerValue(int64(own)),
			ss("index_total_internal"), resp.IntegerValue(0),
		}),
		ss("dialect_stats"), resp.PairsValue(dialects),
		ss("Index Errors"), indexErrors(idx.IndexErrors(), true),
		ss("field statistics"), resp.ArrayValue(fieldStats),
	}))
}

func cmdFTSEARCH(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	idx, ok := searchIndexesFor(ctx).GetForQuery(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	req, err := searchRequestFor(ctx, idx, searchCommand)
	if err != nil {
		return ctx.WriteError(err)
	}
	query, err := search.ParseQuery(idx, ctx.ArgString(1), req.opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	if err := req.checkFilters(idx); err != nil {
		return ctx.WriteError(err)
	}

	if err := idx.CheckEmptyTags(query); err != nil {
		return ctx.WriteError(err)
	}

	type hit struct {
		doc     *search.Document
		score   float64
		explain *search.ScoreExplain
		yields  [][2]string
		sortKey string
		sortNum float64
		sortOK  bool
		isNum   bool
		// jv is a JSON document's sort value.
		jv search.JSONSortValue
	}
	found, err := idx.Search(ctx.Store, query, req.opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	var hits []hit
	for _, h := range found {
		if req.inKeys == nil || req.inKeys[h.Doc.Key] {
			hits = append(hits, hit{doc: h.Doc, score: h.Score, explain: h.Explain, yields: h.Yields})
		}
	}
	// The sorter is built after the query's iterators, with the steps
	// when there are some.
	var steps *stepSearch
	if req.hasSteps() {
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].doc.Before(hits[j].doc) })
		sh := make([]stepHit, 0, len(hits))
		for i := range hits {
			h := &hits[i]
			doc := idx.Content(ctx.Store, h.doc.Key)
			if doc == nil {
				doc = h.doc
			}
			sh = append(sh, stepHit{id: h.doc.ID(), doc: doc, score: h.score, yields: h.yields})
		}
		if steps, err = newStepSearch(idx, req, query, sh); err != nil {
			return ctx.WriteError(err)
		}
	} else if err := req.checkSortKey(idx, query); err != nil {
		return ctx.WriteError(err)
	}
	// The reply's steps are built after the query's iterators: a search
	// that sends no fields (NOCONTENT, LIMIT 0 0) builds none to check.
	if err := req.checkReply(idx); err != nil {
		return ctx.WriteError(err)
	}
	total := len(hits)
	// start is where the page begins in hits.
	start := req.offset
	if steps != nil {
		order, pipe, err := steps.run()
		if err != nil {
			return ctx.WriteError(err)
		}
		total = steps.total
		page := make([]hit, 0, len(order))
		for _, i := range order {
			page = append(page, hits[i])
		}
		hits, start, req.pipe = page, 0, pipe
	}
	jsonSorted := steps != nil
	if req.sortBy != "" && idx.JSON && !jsonSorted {
		// A JSON document's sort value is RediSearch's RSValue for it,
		// compared as RSValue_Cmp compares; a missing value sorts last.
		for i := range hits {
			h := &hits[i]
			if v, ok := yieldValue(h.yields, req.sortBy); ok {
				h.jv, h.sortOK = search.JSONSortValue{Kind: search.JSONSortStr, Str: v, Out: v}, true
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					h.jv = search.JSONSortValue{Kind: search.JSONSortNum, Num: f, Out: v}
				}
			} else if full := idx.Content(ctx.Store, h.doc.Key); full != nil {
				h.jv, h.sortOK = search.JSONSortOf(idx, full, req.sortBy, req.multi)
			}
		}
		var sortErr error
		if req.limit > 0 {
			// RediSearch's sorter takes the results in index order and
			// keeps offset+limit of them; its first failed comparison is
			// the error it replies.
			sort.SliceStable(hits, func(i, j int) bool { return hits[i].doc.Before(hits[j].doc) })
			asc := !req.sortDesc
			keep := len(hits)
			if req.offset < keep && req.limit < keep-req.offset {
				// (offset+limit may overflow a 32-bit int.)
				keep = req.offset + req.limit
			}
			order := search.HeapTopOrder(len(hits), keep, func(i, j int) int {
				a, b := &hits[i], &hits[j]
				if a.sortOK && b.sortOK {
					c, err := search.CompareJSONSort(a.jv, b.jv)
					if err != nil && sortErr == nil {
						sortErr = err
					}
					if c != 0 {
						if asc {
							return -c
						}
						return c
					}
				} else if a.sortOK {
					return 1
				} else if b.sortOK {
					return -1
				}
				rc := 1
				if i < j {
					rc = -1
				}
				if asc {
					return -rc
				}
				return rc
			})
			sorted := make([]hit, 0, len(hits))
			taken := make([]bool, len(hits))
			for _, k := range order {
				sorted = append(sorted, hits[k])
				taken[k] = true
			}
			for k := range hits {
				if !taken[k] {
					sorted = append(sorted, hits[k])
				}
			}
			hits = sorted
		}
		if sortErr != nil {
			return ctx.WriteError(sortErr)
		}
		jsonSorted = true
	}
	if jsonSorted {
		// Sorted above.
	} else if req.sortBy != "" {
		for i := range hits {
			h := &hits[i]
			h.sortKey, h.sortOK = yieldValue(h.yields, req.sortBy)
			if !h.sortOK {
				h.sortKey, h.sortOK = search.FieldValue(idx, h.doc, req.sortBy)
			}
			if !h.sortOK {
				// Only SORTABLE fields are kept in the index; others are
				// read from the key.
				if full := idx.Content(ctx.Store, h.doc.Key); full != nil {
					h.sortKey, h.sortOK = search.FieldValue(idx, full, req.sortBy)
				}
			}
			if f, err := strconv.ParseFloat(h.sortKey, 64); err == nil {
				h.sortNum, h.isNum = f, true
			}
		}
		sort.Slice(hits, func(i, j int) bool {
			a, b := &hits[i], &hits[j]
			if a.sortOK != b.sortOK {
				return a.sortOK
			}
			c := 0
			switch {
			case a.isNum && b.isNum:
				if a.sortNum < b.sortNum {
					c = -1
				} else if a.sortNum > b.sortNum {
					c = 1
				}
			default:
				c = strings.Compare(a.sortKey, b.sortKey)
			}
			if c == 0 {
				// Ties go by document id, the later first when descending.
				return a.doc.Before(b.doc) != req.sortDesc
			}
			if req.sortDesc {
				return c > 0
			}
			return c < 0
		})
	} else {
		sort.SliceStable(hits, func(i, j int) bool {
			// As RediSearch compares: scores neither below nor above
			// each other, NaNs among them, tie and go by document id.
			if si, sj := hits[i].score, hits[j].score; si > sj || si < sj {
				return si > sj
			}
			return hits[i].doc.Before(hits[j].doc)
		})
	}
	if req.pageTotal {
		total = req.totalOfPage(total)
		if steps == nil && req.sortBy == "" && !search.QueryNeedsScore(query) && !search.FindsNearest(query) {
			// Without a scorer or sorter the results come as the index
			// reads them.
			sort.SliceStable(hits, func(i, j int) bool { return hits[i].doc.Before(hits[j].doc) })
		}
	}
	resp3 := ctx.Writer.IsRESP3()
	var entries [][]*resp.Value
	order := &fieldOrder{}
	for _, name := range search.Yields(query) {
		order.add(name)
	}
	if req.pipe != nil {
		// The keys the steps made come before those the documents load.
		for _, name := range req.pipe.order {
			order.add(name)
		}
	}
	columns := newSentColumns(idx, req, search.Yields(query))
	for i := start; i < len(hits) && i-start < req.limit; i++ {
		h := hits[i]
		key := h.doc.Key
		cached := h.doc
		// The documents returned are read again if their key changed in a
		// way no command reported.
		if h.doc = idx.Content(ctx.Store, key); h.doc == nil {
			continue
		}
		var fields []*resp.Value
		add := func(name string, v *resp.Value) {
			if resp3 {
				fields = append(fields, resp.SimpleString(name))
			}
			fields = append(fields, v)
		}
		add("id", resp.BulkString(key))
		if req.withScores {
			score := h.score
			if math.IsNaN(score) {
				// RediSearch's NaN scores print as "nan".
				score = math.NaN()
			}
			v := resp.DoubleValue(fpconv.D2string(score))
			if req.opts.ExplainScore {
				// [score, explanation]; a score nothing explains has none.
				v = resp.ArrayValue([]*resp.Value{v})
				if h.explain != nil {
					v.Array = append(v.Array, explainNodeOf(h.explain).reply())
				}
			}
			add("score", v)
		}
		if req.withPayloads {
			if p, ok := h.doc.Payload(); ok {
				add("payload", resp.BulkString(p))
			} else {
				add("payload", resp.NullBulkString())
			}
		}
		var hl *search.DocHighlighter
		if !req.noContent && req.hl.active() {
			hl = idx.Highlighter(ctx.Store, query, req.opts, cached)
		}
		// The highlighter wrote the row's values before they reply.
		text := replyText(idx, h.doc, req, h.yields, hl)
		rewrite := func(c sentColumn) func(string) string {
			return func(v string) string {
				if c.kept() {
					return v
				}
				if h.doc.JSON != nil {
					if _, single := search.JSONText(idx, h.doc, cmp.Or(columns.source[c.name], c.name)); !single {
						return v
					}
				}
				return text(c.name, v)
			}
		}
		var row *search.Row
		if columns != nil {
			row = columns.row(idx, h.doc, h.yields)
		}
		if req.withSortKeys {
			add("sortkey", sentReply(columns.sort.value(row).Rewrite(rewrite(columns.sort))))
		}
		if required := req.requiredNames(); len(required) > 0 {
			var pairs []*resp.Value
			for _, name := range required {
				column := columns.keys.column(name)
				v := sentReply(column.required(row).Rewrite(rewrite(column)))
				if resp3 {
					pairs = append(pairs, resp.BulkString(name), v)
				} else {
					fields = append(fields, v)
				}
			}
			if resp3 {
				add("required_fields", resp.PairsValue(pairs))
			}
		}
		if !req.noContent {
			doc := documentReply(idx, h.doc, req, order, h.yields, hl)
			if !req.returnSet {
				doc.Array = append(doc.Array, columns.joinedFields(idx, h.doc)...)
			}
			if resp3 {
				doc = resp.PairsValue(doc.Array)
			}
			add("extra_attributes", doc)
		}
		if resp3 {
			add("values", resp.ArrayValue([]*resp.Value{}))
			fields = []*resp.Value{resp.PairsValue(fields)}
		}
		entries = append(entries, fields)
	}
	results := &searchResults{entries: entries, total: total, expand: req.expand}
	if !req.cursor.on {
		reply, _, err := results.chunk(ctx, math.MaxInt)
		if err != nil {
			return ctx.WriteError(err)
		}
		return ctx.WriteValue(reply)
	}
	manager := searchIndexesFor(ctx)
	c, err := manager.ReserveCursor(idx, req.cursor.maxIdle, results)
	if err != nil {
		return ctx.WriteError(err)
	}
	c.Chunk = req.cursor.count
	return readCursor(ctx, manager, c, 0)
}

// searchResults holds an FT.SEARCH's sorted documents, each one's reply
// entries ready; a cursor sends them in chunks, the total with the first.
type searchResults struct {
	entries [][]*resp.Value
	total   int
	// expand marks FORMAT EXPAND's reply.
	expand bool
	next   int
	sent   bool
}

func (s *searchResults) chunk(ctx *Context, n int) (*resp.Value, bool, error) {
	total := 0
	if !s.sent {
		total = s.total
	}
	s.sent = true
	to := s.next + min(n, len(s.entries)-s.next)
	var results []*resp.Value
	for _, e := range s.entries[s.next:to] {
		results = append(results, e...)
	}
	full := to-s.next == n
	s.next = to
	return expandFormat(searchReply(ctx.Writer.IsRESP3(), total, results), s.expand), full, nil
}

type cursorState interface {
	chunk(ctx *Context, n int) (*resp.Value, bool, error)
}

// searchReply is FT.SEARCH's and FT.AGGREGATE's reply: the total and the
// results, flat for RESP2 and as RediSearch's map for RESP3.
func searchReply(resp3 bool, total int, results []*resp.Value, warnings ...string) *resp.Value {
	if !resp3 {
		return resp.ArrayValue(append([]*resp.Value{resp.IntegerValue(int64(total))}, results...))
	}
	if results == nil {
		results = []*resp.Value{}
	}
	warn := []*resp.Value{}
	for _, w := range warnings {
		warn = append(warn, resp.SimpleString(w))
	}
	return resp.PairsValue([]*resp.Value{
		resp.SimpleString("attributes"), resp.ArrayValue([]*resp.Value{}),
		resp.SimpleString("format"), resp.SimpleString("STRING"),
		resp.SimpleString("results"), resp.ArrayValue(results),
		resp.SimpleString("total_results"), resp.IntegerValue(int64(total)),
		resp.SimpleString("warning"), resp.ArrayValue(warn),
	})
}

// yieldValue returns a field a vector query yielded.
func yieldValue(yields [][2]string, name string) (string, bool) {
	for _, y := range yields {
		if y[0] == name {
			return y[1], true
		}
	}
	return "", false
}

// fieldOrder is the order a search's replies give fields in: RediSearch
// lists a result's fields in the order the query first met them, the
// SORTBY field first.
type fieldOrder struct {
	names []string
	seen  map[string]bool
}

func (o *fieldOrder) add(name string) {
	if o.seen == nil {
		o.seen = make(map[string]bool)
	}
	if !o.seen[name] {
		o.seen[name] = true
		o.names = append(o.names, name)
	}
}

// documentReply is a result's fields: RETURN's, or every hash field, or
// the JSON document as "$", in the order o keeps.
func documentReply(idx *search.Index, doc *search.Document, req *searchRequest, o *fieldOrder, yields [][2]string, hl *search.DocHighlighter) *resp.Value {
	if o == nil {
		o = &fieldOrder{}
	}
	// A vector query's distance fields are made before any other.
	for _, y := range yields {
		o.add(y[0])
	}
	if req.sortBy != "" {
		o.add(req.sortBy)
	}
	// The fields HIGHLIGHT and SUMMARIZE name are looked up when the reply
	// is built, before the document loads the others.
	if !req.returnSet && req.hl.active() {
		for _, f := range req.hl.fields {
			if _, ok := req.hl.specFor(f.name); ok {
				o.add(f.name)
			}
		}
	}
	if req.pipe != nil && !req.returnSet {
		// The keys LOAD * made loading the rows, after those the reply's
		// steps made (RETURN's among them).
		for _, name := range req.pipe.loadedOrder {
			o.add(name)
		}
	}
	value := replyText(idx, doc, req, yields, hl)
	if doc.JSON != nil {
		value = func(_, v string) string { return v }
	}
	var out []*resp.Value
	// From dialect 3 on a JSON document's values are every match of their
	// path, and FORMAT EXPAND sends them as RESP3 values.
	fieldValue := search.FieldValue
	if req.multi {
		fieldValue = search.FieldValueMulti
	}
	switch {
	case req.returnSet:
		values := make(map[string]string, len(req.returns))
		expanded := make(map[string]*resp.Value)
		for _, r := range req.returns {
			o.add(r[1])
			if f := idx.NamedField(req.sortBy); f != nil && (idx.JSON || !f.Sortable) && r[1] == req.sortBy {
				// The SORTBY loaded it already.
				r[0] = req.sortBy
			}
			if req.pipe != nil && req.pipe.owned[r[1]] {
				// A key the steps wrote or loaded, which RETURN does not
				// load again.
				if v, null, ok := req.pipe.value(doc.Key, r[1]); ok {
					if null {
						expanded[r[1]] = resp.NullBulkString()
					} else if ms := req.pipe.loadedMatches(doc.Key, r[1]); ms != nil && req.expand {
						expanded[r[1]] = expandJSONMatches(ms)
					} else if f, ok := req.pipe.rows[doc.Key].PlainNumber(r[1]); ok && req.expand {
						expanded[r[1]] = expandNumber(f)
					} else {
						values[r[1]] = v
					}
				}
				continue
			}
			if v, ok := yieldValue(yields, r[0]); ok {
				values[r[1]] = v
				continue
			}
			if doc.JSON != nil && hl != nil {
				// A summarized text replies as it is in every dialect.
				if text, ok := search.JSONText(idx, doc, r[0]); ok {
					if out, changed := summarized(req, hl, r[1], text); changed {
						expanded[r[1]] = resp.BulkString(out)
						continue
					}
				}
			}
			if req.expand {
				if ms, ok := search.JSONMatches(idx, doc, r[0]); ok {
					if len(ms) > 0 {
						expanded[r[1]] = expandJSONMatches(ms)
					}
					continue
				}
				if doc.JSON != nil {
					// A SORTABLE field's single value, from its sorting
					// vector: a number replies as one.
					if v, ok := search.JSONSortOf(idx, doc, r[0], true); ok && v.Kind == search.JSONSortNum {
						expanded[r[1]] = expandNumber(v.Num)
						continue
					}
				}
			}
			if !req.multi && doc.JSON != nil && r[1] == r[0] && (r[0] == req.sortBy || req.pipe.read(r[0])) {
				// Before dialect 3 a SORTABLE field the SORTBY or a step
				// read keeps the value it was read as: an array's first
				// value, nothing for a null.
				if f := idx.NamedField(r[0]); f != nil && f.Sortable {
					if v := sortedReply(idx, doc, f, req); v != nil {
						expanded[r[1]] = v
					}
					continue
				}
			}
			if !req.multi && search.JSONNull(idx, doc, r[0]) {
				expanded[r[1]] = resp.NullBulkString()
				continue
			}
			if v, ok := fieldValue(idx, doc, r[0]); ok {
				values[r[1]] = v
			}
		}
		for _, name := range o.names {
			if v, ok := expanded[name]; ok {
				out = append(out, resp.BulkString(name), v)
			} else if v, ok := values[name]; ok {
				out = append(out, resp.BulkString(name), resp.BulkString(value(name, v)))
			}
		}
	case doc.JSON != nil:
		for _, y := range yields {
			v := resp.BulkString(y[1])
			if f, err := strconv.ParseFloat(y[1], 64); err == nil && req.expand {
				v = expandNumber(f)
			}
			out = append(out, resp.BulkString(y[0]), v)
		}
		if req.pipe != nil {
			// The steps' keys: a JSON document loads none of its fields
			// again, but "$".
			if r := req.pipe.rows[doc.Key]; r != nil {
				for _, name := range req.pipe.order {
					if _, ok := yieldValue(yields, name); ok {
						continue
					}
					if v, ok := r.Value(name); ok {
						if r.IsNull(name) {
							out = append(out, resp.BulkString(name), resp.NullBulkString())
						} else if ms := req.pipe.loadedMatches(doc.Key, name); ms != nil && req.expand {
							out = append(out, resp.BulkString(name), expandJSONMatches(ms))
						} else if f, ok := r.PlainNumber(name); ok && req.expand {
							out = append(out, resp.BulkString(name), expandNumber(f))
						} else {
							out = append(out, resp.BulkString(name), resp.BulkString(v))
						}
					}
				}
			}
		} else if req.sortBy != "" && req.limit > 0 {
			// The SORTBY field RediSearch loaded comes before the document.
			if _, ok := yieldValue(yields, req.sortBy); !ok {
				if f := idx.NamedField(req.sortBy); f != nil {
					if v := sortedReply(idx, doc, f, req); v != nil {
						out = append(out, resp.BulkString(req.sortBy), v)
					}
				}
			}
		}
		switch {
		case req.expand:
			out = append(out, resp.BulkString("$"), expandJSONMatches([]*store.JNode{doc.JSON}))
		case req.multi:
			out = append(out, resp.BulkString("$"), resp.BulkBytes(append(store.AppendJSON([]byte{'['}, doc.JSON), ']')))
		default:
			out = append(out, resp.BulkString("$"), resp.BulkBytes(store.AppendJSON(nil, doc.JSON)))
		}
	default:
		values := make(map[string]string, len(doc.Fields))
		for _, y := range yields {
			values[y[0]] = y[1]
		}
		for _, kv := range doc.Fields {
			o.add(kv[0])
			values[kv[0]] = kv[1]
		}
		// A field a SORTBY or a step read under a name the hash does not
		// have replies too, as it was read.
		for _, name := range slices.Concat([]string{req.sortBy}, req.pipe.readNames()) {
			if _, ok := values[name]; ok {
				continue
			}
			if f := idx.NamedField(name); f != nil && f.Name != f.Identifier {
				if f.Sortable {
					if v, ok := idx.Kept(doc, f).Reply(); ok {
						values[name] = v
					}
				} else if v, ok := doc.HashField(f.Identifier); ok {
					values[name] = v
				}
			}
		}
		// The keys an APPLY wrote keep their values; a field the steps only
		// read or LOAD loaded loads again from the document.
		nulls := make(map[string]bool)
		if req.pipe != nil {
			for _, name := range req.pipe.order {
				if _, inDoc := doc.HashField(name); inDoc && req.pipe.loaded[name] {
					continue
				}
				if v, null, ok := req.pipe.value(doc.Key, name); ok {
					values[name], nulls[name] = v, null
				} else if req.pipe.owned[name] {
					// A key the steps own the document does not fill.
					delete(values, name)
				}
			}
		}
		for _, name := range o.names {
			if v, ok := values[name]; ok {
				if nulls[name] {
					out = append(out, resp.BulkString(name), resp.NullBulkString())
					continue
				}
				out = append(out, resp.BulkString(name), resp.BulkString(value(name, v)))
			}
		}
	}
	return resp.ArrayValue(out)
}

// replyText is a field's text as a search's reply sends it: highlighted
// or summarized when asked. A query's yields are numbers to RediSearch.
func replyText(idx *search.Index, doc *search.Document, req *searchRequest, yields [][2]string, hl *search.DocHighlighter) func(name, v string) string {
	return func(name, v string) string {
		if hl == nil {
			return v
		}
		if _, ok := yieldValue(yields, name); ok {
			return v
		}
		if req.pipe != nil {
			if prop, ok := req.pipe.copyOf[name]; ok {
				// A reference to the property's value, which the
				// highlighter changed.
				name = prop
			}
		}
		// A value a step wrote is summarized when it was loaded, or is
		// text an APPLY made.
		if req.pipe != nil && req.pipe.owned[name] && !req.pipe.summarized(doc.Key, name) {
			return v
		}
		// A NUMERIC field RETURN names is loaded as a number, unless a
		// LOAD * loaded it as text first.
		if req.returnSet && (req.pipe == nil || !req.pipe.loadAll) {
			for _, r := range req.returns {
				if r[1] == name {
					if f := idx.Field(r[0]); f != nil && f.Type == search.FieldNumeric {
						return v
					}
				}
			}
		}
		if out, changed := summarized(req, hl, name, v); changed {
			return out
		}
		return v
	}
}

// summarized is the text of the returned field name as the search's
// HIGHLIGHT and SUMMARIZE clauses have it, false when they leave it.
func summarized(req *searchRequest, hl *search.DocHighlighter, name, text string) (string, bool) {
	spec, ok := req.hl.specFor(name)
	if !ok {
		return "", false
	}
	return hl.Summarize(name, text, spec)
}

// readCursor sends a cursor's next chunk; a count other than 0 becomes the
// cursor's chunk size, and a negative one sends every row left.
func readCursor(ctx *Context, manager *search.IndexManager, c *search.Cursor, count int64) error {
	if count != 0 {
		c.Chunk = int(max(count, -1))
	}
	n := c.Chunk
	if n < 0 {
		n = math.MaxInt
	}
	reply, more, err := c.State.(cursorState).chunk(ctx, n)
	if err != nil {
		manager.FreeCursor(c)
		return ctx.WriteError(err)
	}
	id := int64(c.ID)
	if more {
		manager.PauseCursor(c)
	} else {
		manager.FreeCursor(c)
		id = 0
	}
	return ctx.WriteValue(resp.ArrayValue([]*resp.Value{reply, resp.IntegerValue(id)}))
}

// cmdFTCURSOR reads and closes FT.AGGREGATE's cursors. Any existing index
// may name a cursor, as in RediSearch, whose cursors are global.
func cmdFTCURSOR(ctx *Context) error {
	if ctx.ArgCount() == 0 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	sub := strings.ToUpper(ctx.ArgString(0))
	switch sub {
	case "READ", "DEL", "GC":
	default:
		return ctx.WriteError(errUnknownSubcommand(ctx.ArgString(0), "FT.CURSOR"))
	}
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(errors.New("ERR wrong number of arguments for 'FT.CURSOR|" + sub + "' command"))
	}
	manager := searchIndexesFor(ctx)
	if _, ok := manager.Peek(ctx.ArgString(1)); !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(1)))
	}
	cid, ok := search.ParseDecimal(ctx.ArgString(2))
	if !ok {
		return ctx.WriteError(errors.New("Bad cursor ID")) //nolint:staticcheck // RediSearch's reply text
	}
	notFound := func() error {
		return ctx.WriteError(fmt.Errorf("Cursor not found, id: %d", cid)) //nolint:staticcheck // RediSearch's reply text
	}
	switch sub {
	case "READ":
		var count int64
		if ctx.ArgCount() > 4 {
			if !strings.EqualFold(ctx.ArgString(3), "COUNT") {
				return ctx.WriteError(search.CodedError("", "Unknown argument `"+ctx.ArgString(3)+"`"))
			}
			if count, ok = search.ParseDecimal(ctx.ArgString(4)); !ok {
				return ctx.WriteError(fmt.Errorf("Bad value for COUNT: `%s`", ctx.ArgString(4))) //nolint:staticcheck // RediSearch's reply text
			}
		}
		c := manager.TakeCursor(uint64(cid))
		if c == nil {
			return notFound()
		}
		if !manager.CursorIndexAlive(c) {
			manager.FreeCursor(c)
			return ctx.WriteError(search.CodedError("SEARCH_INDEX_DROPPED_BG ", "The index was dropped while the cursor was idle"))
		}
		manager.CountCursorQuery(c)
		return readCursor(ctx, manager, c, count)
	case "DEL":
		if !manager.PurgeCursor(uint64(cid)) {
			return ctx.WriteError(errors.New("Cursor does not exist")) //nolint:staticcheck // RediSearch's reply text
		}
		return ctx.WriteOK()
	}
	return ctx.WriteInteger(int64(manager.CollectCursors()))
}

// cmdFTSYNUPDATE is FT.SYNUPDATE index group [SKIPINITIALSCAN] term ...
func cmdFTSYNUPDATE(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(ftArityError(ctx, "FT.SYNUPDATE"))
	}
	idx, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	skip := strings.EqualFold(ctx.ArgString(2), "SKIPINITIALSCAN")
	from := 2
	if skip {
		from = 3
	}
	terms := make([]string, 0, ctx.ArgCount()-from)
	for i := from; i < ctx.ArgCount(); i++ {
		terms = append(terms, ctx.ArgString(i))
	}
	if skip {
		// RediSearch indexes a document when it is written; this index
		// does at its next query. The documents written so far take the
		// synonyms as they were.
		idx.Open(ctx.Store)
	}
	if err := idx.UpdateSynonyms(ctx.ArgString(1), terms, skip); err != nil {
		return ctx.WriteError(err)
	}
	return ctx.WriteOK()
}

// cmdFTSYNDUMP replies with each synonym term and its groups, in the order
// the terms were added; RediSearch lists them in its hash table's order.
func cmdFTSYNDUMP(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	idx, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	terms, groups := idx.Synonyms()
	out := make([]*resp.Value, 0, 2*len(terms))
	for i, t := range terms {
		ids := make([]*resp.Value, len(groups[i]))
		for j, g := range groups[i] {
			ids[j] = resp.BulkString(g)
		}
		out = append(out, resp.BulkString(t), resp.ArrayValue(ids))
	}
	if ctx.Writer.IsRESP3() {
		return ctx.WriteValue(resp.PairsValue(out))
	}
	return ctx.WriteArray(out)
}

func cmdFTSYNADD(ctx *Context) error {
	return ctx.WriteError(errors.New("No longer supported, use FT.SYNUPDATE")) //nolint:staticcheck // RediSearch's reply text
}

func cmdFTDICTADD(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ftArityError(ctx, "FT.DICTADD"))
	}
	return ctx.WriteInteger(int64(searchIndexesFor(ctx).DictAdd(ctx.ArgString(0), argStrings(ctx)[1:])))
}

func cmdFTDICTDEL(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(ftArityError(ctx, "FT.DICTDEL"))
	}
	return ctx.WriteInteger(int64(searchIndexesFor(ctx).DictDel(ctx.ArgString(0), argStrings(ctx)[1:])))
}

func cmdFTDICTDUMP(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	terms := searchIndexesFor(ctx).DictDump(ctx.ArgString(0))
	out := make([]*resp.Value, len(terms))
	for i, t := range terms {
		out[i] = resp.BulkString(t)
	}
	if ctx.Writer.IsRESP3() {
		return ctx.WriteValue(resp.SetValue(out))
	}
	return ctx.WriteArray(out)
}

// argIndex is RMUtil_ArgExists: the first argument from start that equals
// name, ignoring case, or 0.
func argIndex(ctx *Context, name string, start int) int {
	for i := max(start, 1); i <= ctx.ArgCount(); i++ {
		if strings.EqualFold(ctx.ArgString(i-1), name) {
			return i
		}
	}
	return 0
}

// cmdFTSPELLCHECK is FT.SPELLCHECK index query [DISTANCE d] [TERMS
// INCLUDE|EXCLUDE dict]... [DIALECT n] [PARAMS ...]. Arguments are found
// anywhere after the query, as RediSearch looks them up.
func cmdFTSPELLCHECK(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	manager := searchIndexesFor(ctx)
	idx, ok := manager.GetForQuery(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	n := ctx.ArgCount() + 1 // argv positions as RediSearch counts them, the command at 0
	arg := func(i int) string { return ctx.ArgString(i - 1) }
	// RediSearch parses the query without a stop word list, so stop words
	// are checked too.
	opts := search.QueryOptions{Params: map[string]string{}, NoStopwords: true}
	// DIALECT and PARAMS are read as RediSearch reads them, over
	// RedisModuleStrings.
	rargs := make([]string, ctx.ArgCount())
	for i := range rargs {
		rargs[i] = ctx.ArgString(i)
	}
	if p := argIndex(ctx, "DIALECT", 3); p > 0 {
		c := search.NewArguments(rargs)
		c.Seek(p)
		if c.Left() == 0 {
			return ctx.WriteError(search.CodedError("SEARCH_PARSE_ARGS ", "Need an argument for DIALECT"))
		}
		d, rc := c.Integer(1, math.MaxUint32)
		if rc != "" || d > 4 {
			return ctx.WriteError(search.CodedError("SEARCH_PARSE_ARGS ", "DIALECT requires a non negative integer >=1 and <= 4"))
		}
		opts.Dialect = int(d)
	}
	if p := argIndex(ctx, "PARAMS", 3); p > 0 {
		c := search.NewArguments(rargs)
		c.Seek(p)
		params, rc := c.List()
		if rc != "" {
			return ctx.WriteError(badArgs("PARAMS", rc))
		}
		if len(params) == 0 || len(params)%2 != 0 {
			return ctx.WriteError(search.CodedError("SEARCH_ADD_ARGS ", "Parameters must be specified in PARAM VALUE pairs"))
		}
		for j := 0; j < len(params); j += 2 {
			name := cString(params[j])
			if _, dup := opts.Params[name]; dup {
				return ctx.WriteError(search.CodedError("SEARCH_ADD_ARGS ", "Duplicate parameter `"+name+"`"))
			}
			opts.Params[name] = params[j+1]
		}
	}
	query, err := search.ParseQuery(idx, ctx.ArgString(1), opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	distance := 1
	if p := argIndex(ctx, "DISTANCE", 0); p > 0 {
		if p+1 >= n {
			return ctx.WriteError(errors.New("DISTANCE arg is given but no DISTANCE comes after"))
		}
		d, ok := search.ParseDecimal(arg(p + 1))
		if !ok || d < 1 || d > 4 {
			return ctx.WriteError(errors.New("bad distance given, distance must be a natural number between 1 to 4"))
		}
		distance = int(d)
	}
	var include, exclude []string
	for p := argIndex(ctx, "TERMS", 1); p > 0; p = argIndex(ctx, "TERMS", p+1) {
		if p+2 >= n {
			return ctx.WriteError(errors.New("TERM arg is given but no TERM params comes after"))
		}
		switch strings.ToUpper(arg(p + 1)) {
		case "INCLUDE":
			include = append(include, arg(p+2))
		case "EXCLUDE":
			exclude = append(exclude, arg(p+2))
		default:
			return ctx.WriteError(errors.New("bad format, exclude/include operation was not given"))
		}
	}
	full := argIndex(ctx, "FULLSCOREINFO", 0) > 0
	for _, name := range append(append([]string(nil), include...), exclude...) {
		if !manager.DictExists(name) {
			return ctx.WriteError(errors.New("Dict does not exist: " + name)) //nolint:staticcheck // RediSearch's reply text
		}
	}
	terms, total := manager.SpellCheck(idx, ctx.Store, query, distance, include, exclude, full)
	resp3 := ctx.Writer.IsRESP3()
	score := func(f float64) *resp.Value {
		if resp3 {
			return resp.DoubleValue(fpconvDtoa(f))
		}
		return resp.BulkString(fpconvDtoa(f))
	}
	var results []*resp.Value
	for _, t := range terms {
		if t.Found {
			if resp3 {
				results = append(results, resp.BulkString(t.Term), resp.ErrorValue("term exists in index"))
			} else {
				results = append(results, resp.ArrayValue([]*resp.Value{resp.SimpleString("TERM"), resp.BulkString(t.Term), resp.SimpleString("term exists in index")}))
			}
			continue
		}
		suggestions := make([]*resp.Value, len(t.Suggestions))
		for i, s := range t.Suggestions {
			if resp3 {
				suggestions[i] = resp.PairsValue([]*resp.Value{resp.BulkString(s), score(t.Scores[i])})
			} else {
				suggestions[i] = resp.ArrayValue([]*resp.Value{score(t.Scores[i]), resp.BulkString(s)})
			}
		}
		if resp3 {
			results = append(results, resp.BulkString(t.Term), resp.ArrayValue(suggestions))
		} else {
			results = append(results, resp.ArrayValue([]*resp.Value{resp.SimpleString("TERM"), resp.BulkString(t.Term), resp.ArrayValue(suggestions)}))
		}
	}
	if results == nil {
		results = []*resp.Value{}
	}
	if resp3 {
		var root []*resp.Value
		if full {
			root = append(root, resp.SimpleString("total_docs"), resp.IntegerValue(int64(total)))
		}
		root = append(root, resp.SimpleString("results"), resp.PairsValue(results))
		return ctx.WriteValue(resp.PairsValue(root))
	}
	if full {
		results = append([]*resp.Value{resp.IntegerValue(int64(total))}, results...)
	}
	return ctx.WriteArray(results)
}

// cmdFTCONFIG is FT.CONFIG GET|SET|HELP option [value].
func cmdFTCONFIG(ctx *Context) error {
	if ctx.ArgCount() == 0 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	// RediSearch 8.12 registers GET, SET and HELP as subcommands.
	sub := strings.ToUpper(ctx.ArgString(0))
	switch sub {
	case "GET", "SET", "HELP":
	default:
		return ctx.WriteError(errUnknownSubcommand(ctx.ArgString(0), "FT.CONFIG"))
	}
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(errors.New("ERR wrong number of arguments for 'FT.CONFIG|" + sub + "' command"))
	}
	resp3 := ctx.Writer.IsRESP3()
	value := func(v *string) *resp.Value {
		if v == nil {
			return resp.NullBulkString()
		}
		return resp.BulkString(*v)
	}
	switch strings.ToUpper(ctx.ArgString(0)) {
	case "GET", "HELP":
		help := strings.EqualFold(ctx.ArgString(0), "HELP")
		var items []*resp.Value
		for _, o := range search.ConfigGet(ctx.ArgString(1)) {
			v := value(o.Value)
			if help {
				desc := []*resp.Value{resp.SimpleString("Description"), resp.SimpleString(o.Help), resp.SimpleString("Value"), v}
				if resp3 {
					v = resp.PairsValue(desc)
				} else {
					v = resp.ArrayValue(append([]*resp.Value{resp.SimpleString(o.Name)}, desc...))
				}
			}
			switch {
			case resp3:
				items = append(items, resp.SimpleString(o.Name), v)
			case help:
				items = append(items, v)
			default:
				items = append(items, resp.ArrayValue([]*resp.Value{resp.SimpleString(o.Name), v}))
			}
		}
		if items == nil {
			items = []*resp.Value{}
		}
		if resp3 {
			return ctx.WriteValue(resp.PairsValue(items))
		}
		return ctx.WriteArray(items)
	case "SET":
		excess, err := search.ConfigSet(ctx.ArgString(1), argStrings(ctx)[2:])
		if err != nil {
			return ctx.WriteError(err)
		}
		if excess {
			return ctx.WriteSimpleString("EXCESSARGS")
		}
		return ctx.WriteOK()
	}
	return nil
}

func cmdFTTAGVALS(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		// Redis' own arity check (3) answers first.
		return ctx.WriteError(arityError(ctx.Command))
	}
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ftArityError(ctx, "FT.TAGVALS"))
	}
	idx, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	f := idx.Field(ctx.ArgString(1))
	if f == nil {
		return ctx.WriteError(search.CodedError("SEARCH_ATTR_BAD ", "No such field"))
	}
	if f.Type != search.FieldTag {
		return ctx.WriteError(search.CodedError("SEARCH_ATTR_BAD ", "Not a tag field"))
	}
	tags := idx.TagValues(ctx.Store, f)
	out := make([]*resp.Value, len(tags))
	for i, t := range tags {
		out[i] = resp.BulkString(t)
	}
	return ctx.WriteValue(resp.SetValue(out))
}

func cmdFTALIASADD(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	// RediSearch checks the index before the alias.
	if _, ok := searchIndexesFor(ctx).Get(ctx.ArgString(1)); !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(1)))
	}
	if err := searchIndexesFor(ctx).AddAlias(ctx.ArgString(0), ctx.ArgString(1), false); err != nil {
		return ctx.WriteError(err)
	}
	return ctx.WriteOK()
}

func cmdFTALIASUPDATE(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	// RediSearch checks the index before the alias.
	if _, ok := searchIndexesFor(ctx).Get(ctx.ArgString(1)); !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(1)))
	}
	if err := searchIndexesFor(ctx).AddAlias(ctx.ArgString(0), ctx.ArgString(1), true); err != nil {
		return ctx.WriteError(err)
	}
	return ctx.WriteOK()
}

// cmdFTALIASLIST is RediSearch 8.10's FT.ALIASLIST index: the index's
// aliases in RediSearch's order (an alias given in place of the index is not
// resolved, as in RediSearch); a set in RESP3.
func cmdFTALIASLIST(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(moduleArityError(ctx))
	}
	aliases, ok := searchIndexesFor(ctx).Aliases(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	out := make([]*resp.Value, len(aliases))
	for i, a := range aliases {
		out[i] = resp.BulkString(a)
	}
	return ctx.WriteValue(resp.SetValue(out))
}

func cmdFTALIASDEL(ctx *Context) error {
	if ctx.ArgCount() != 1 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if err := searchIndexesFor(ctx).DelAlias(ctx.ArgString(0)); err != nil {
		return ctx.WriteError(err)
	}
	return ctx.WriteOK()
}

func cmdFTEXPLAIN(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	tree, err := explainQuery(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	return ctx.WriteBulkString(tree)
}

func explainQuery(ctx *Context) (string, error) {
	idx, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0))
	if !ok {
		return "", errNoSuchIndex(ctx.ArgString(0))
	}
	req, err := searchRequestFor(ctx, idx, explainCommand)
	if err != nil {
		return "", err
	}
	// The tree does not show INFIELDS.
	req.opts.InFields = nil
	query, err := search.ParseQuery(idx, ctx.ArgString(1), req.opts)
	if err != nil {
		return "", err
	}
	if err := req.checkFilters(idx); err != nil {
		return "", err
	}
	if err := idx.CheckSuffixScope(query); err != nil {
		return "", err
	}
	// RediSearch 8.12 builds the query's iterators before it describes
	// them, and a vector iterator checks its query vector and parameters.
	if err := idx.CheckVectors(ctx.Store, query, req.opts); err != nil {
		return "", err
	}
	if err := req.checkSteps(ctx.Store, idx, query); err != nil {
		return "", err
	}
	return idx.Explain(query, ctx.Store), nil
}

// cmdFTADD is RediSearch's FT.ADD (and FT.SAFEADD) index docId score
// [REPLACE] [PARTIAL] [NOCREATE] [IF expr] [LANGUAGE l] [PAYLOAD p] FIELDS
// field value ...: the document is written as a hash at docId, with the
// score (unless 1), language and payload as __score, __language and
// __payload, which the index's rule takes from then on. REPLACE writes over
// a document (PARTIAL keeps its other fields), IF only when the expression
// holds for it (NOADD otherwise), NOCREATE only when it exists. As
// RediSearch 8.12's document_add.c, errors and all.
func cmdFTADD(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	manager := searchIndexesFor(ctx)
	idx, ok := manager.Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	addArgs := func(msg string) error { return search.CodedError("SEARCH_ADD_ARGS ", msg) }
	scoreStr := ctx.ArgString(2)
	score, ok := search.ParseNumber(scoreStr)
	if !ok {
		return ctx.WriteError(addArgs("Could not parse document score"))
	}
	if score < 0 || score > 1 {
		return ctx.WriteError(addArgs("Score must be between 0 and 1"))
	}
	var replace, partial, nocreate bool
	var language, payload, cond *string
	fieldsAt := -1
	for i := 3; i < ctx.ArgCount() && fieldsAt < 0; i++ {
		word := ctx.ArgString(i)
		switch strings.ToUpper(word) {
		case "REPLACE":
			replace = true
		case "PARTIAL":
			partial = true
		case "NOCREATE":
			nocreate = true
		case "PAYLOAD", "LANGUAGE", "IF":
			if i+1 >= ctx.ArgCount() {
				return ctx.WriteError(addArgs("Parsing error for document option " + strings.ToUpper(word) + ": " + string(search.ArgMissing)))
			}
			i++
			v := ctx.ArgString(i)
			switch strings.ToUpper(word) {
			case "PAYLOAD":
				payload = &v
			case "LANGUAGE":
				language = &v
			default:
				cond = &v
			}
		case "FIELDS":
			if (ctx.ArgCount()-i-1)%2 != 0 {
				return ctx.WriteError(addArgs("Fields must be specified in FIELD VALUE pairs"))
			}
			fieldsAt = i + 1
		default:
			return ctx.WriteError(addArgs("Unknown keyword `" + word + "` provided"))
		}
	}
	if fieldsAt < 0 {
		return ctx.WriteError(addArgs("No field list found"))
	}
	if language != nil && !search.KnownLanguage(*language) {
		return ctx.WriteError(addArgs("Unsupported language"))
	}
	key := ctx.ArgString(1)
	exists := false
	if entry, found := ctx.Store.Peek(key); found {
		if entry.Value.Type() != store.DataTypeHash {
			return ctx.WriteError(search.CodedError("SEARCH_REDIS_KEY_TYPE_BAD ", "Invalid Redis key"))
		}
		exists = true
	}
	switch {
	case !exists && nocreate:
		return ctx.WriteError(search.CodedError("SEARCH_DOC_NOT_FOUND ", "Document does not exist"))
	case exists && !replace:
		return ctx.WriteError(search.CodedError("SEARCH_DOCUMENT_EXISTS ", "Document already exists"))
	}
	if exists && cond != nil {
		added, err := ftAddCondition(ctx, idx, key, *cond)
		if err != nil {
			return ctx.WriteError(err)
		}
		if !added {
			return ctx.WriteSimpleString("NOADD")
		}
	}
	if exists && !partial {
		ctx.Store.Delete(key)
	}
	pairs := append([][]byte(nil), ctx.Args[fieldsAt:]...)
	if score != 1 || partial {
		pairs = append(pairs, []byte("__score"), []byte(scoreStr))
	}
	if language != nil {
		pairs = append(pairs, []byte("__language"), []byte(*language))
	}
	if payload != nil {
		pairs = append(pairs, []byte("__payload"), []byte(*payload))
	}
	if patched := idx.WithAddFields(score != 1 || partial, language != nil, payload != nil); patched != nil {
		manager.Replace(patched)
	}
	if _, err := ctx.Store.ApplyHashPairs(key, false, pairs); err != nil {
		return ctx.WriteError(err)
	}
	touchSearchKey(ctx, key)
	return ctx.WriteOK()
}

// ftAddCondition evaluates FT.ADD's IF expression on the document at key,
// as Document_EvalExpression does: it reads the schema's fields only, and
// a value the document lacks makes it false.
func ftAddCondition(ctx *Context, idx *search.Index, key, cond string) (bool, error) {
	expr, err := search.ParseExpr(cond)
	if err != nil {
		return false, err
	}
	var names []string
	err = expr.Lookup(func(name string) error {
		if idx.Field(name) == nil {
			return search.CodedError("SEARCH_PROP_NOT_FOUND ", "Property not loaded nor in pipeline: `"+name+"`")
		}
		names = append(names, name)
		return nil
	})
	if err != nil {
		return false, err
	}
	entry, ok := ctx.Store.Peek(key)
	if !ok {
		return false, nil
	}
	doc, ok := idx.Load(key, entry, true)
	if !ok {
		return false, nil
	}
	row := idx.NewRow(doc)
	row.Load(names)
	state := &search.EvalState{}
	keep, ok := expr.Keep(row, state)
	if !ok {
		if err := state.Err(); err != nil && !strings.HasPrefix(err.Error(), "Could not find the value") {
			return false, err
		}
		return false, nil
	}
	return keep, nil
}

func cmdFTDEL(ctx *Context) error {
	if ctx.ArgCount() < 2 || ctx.ArgCount() > 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	if _, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0)); !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	if ctx.Store.Delete(ctx.ArgString(1)) {
		touchSearchKey(ctx, ctx.ArgString(1))
		return ctx.WriteInteger(1)
	}
	return ctx.WriteInteger(0)
}

func cmdFTGET(ctx *Context) error {
	if ctx.ArgCount() != 2 {
		return ctx.WriteError(ftArityError(ctx, "FT.GET"))
	}
	idx, ok := searchIndexesFor(ctx).Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	entry, exists := ctx.Store.Get(ctx.ArgString(1))
	if !exists || !idx.Covers(ctx.ArgString(1)) {
		// A key outside the index is no document of it.
		return ctx.WriteNullBulkString()
	}
	doc, ok := idx.Load(ctx.ArgString(1), entry, true)
	if !ok {
		return ctx.WriteNullBulkString()
	}
	return ctx.WriteValue(documentReply(idx, doc, &searchRequest{}, nil, nil, nil))
}

// touchSearchKey marks key changed for every index of the server, which
// reindexes it (FT.ADD) or drops it (FT.DEL).
func touchSearchKey(ctx *Context, key string) {
	for _, idx := range searchIndexesFor(ctx).All() {
		idx.Touch(ctx.Store, key)
		idx.Indexed(ctx.Store, key)
	}
}

// TouchSearchKey marks a key the store removed (expired, evicted) as
// changed for the router's indexes.
func (r *Router) TouchSearchKey(st *store.Store, key string) {
	m := r.SearchIndexes()
	if m == nil {
		m = search.GetIndexManager()
	}
	for _, idx := range m.All() {
		idx.Touch(st, key)
	}
}
