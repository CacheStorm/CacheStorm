package command

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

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
	if _, err := checkCreateArgs(ctx.ArgString(0), args); err != nil {
		return ctx.WriteError(err)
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
	if err := alterSchemaCheck(idx).fields(&hcur{args: args, end: len(args), rstr: true}); err != nil {
		return ctx.WriteError(err)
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
			// RediSearch 8.12 keeps an indexing error with its code.
			last, lastKey = searchErrorText(es.Last), es.LastKey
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

// countedArgs reads the n arguments after a count at args[i], as
// RediSearch's AC_GetVarArgs does; it returns them and the index of the
// last one.
func countedArgs(ctx *Context, i int) ([]string, int, error) {
	c := searchArgCursor(ctx)
	c.pos = i
	list, rc := c.varArgs()
	if rc != acOK {
		return nil, i, badArgs(strings.ToUpper(ctx.ArgString(i)), rc)
	}
	return append([]string(nil), list...), c.pos, nil
}

//nolint:staticcheck // RediSearch's reply texts
var (
	errLimitArity  = errors.New("LIMIT requires two arguments")
	errLimitNumber = errors.New("LIMIT needs two numeric arguments")
	errLimitOffset = errors.New("The `offset` of the LIMIT must be 0 when `num` is 0")
)

// parseDialect reads a DIALECT argument; anything but a number is the
// default dialect.
func parseDialect(s string) int {
	c := &hcur{args: []string{s}, end: 1, rstr: true}
	if d, rc := c.unsigned(true); rc == acOK && d <= 4 {
		return int(d)
	}
	return 1
}

// parseLimit reads the offset and count after LIMIT at args[i].
func parseLimit(ctx *Context, i int) (offset, num int, err error) {
	c := searchArgCursor(ctx)
	c.pos = i
	if c.remaining() < 2 {
		return 0, 0, errLimitArity
	}
	off, rc1 := c.ulonglong()
	cnt, rc2 := c.ulonglong()
	if rc1 != acOK || rc2 != acOK {
		return 0, 0, errLimitNumber
	}
	if err := checkLimit(uint64(off), uint64(cnt), ctx.Command == "FT.SEARCH"); err != nil {
		return 0, 0, err
	}
	return int(min(off, math.MaxInt32)), int(min(cnt, math.MaxInt32)), nil
}

type searchRequest struct {
	// highlight is set by HIGHLIGHT or SUMMARIZE.
	highlight                           bool
	noContent, withScores, withSortKeys bool
	withPayloads                        bool
	opts                                search.QueryOptions
	filters                             []search.Node
	inKeys                              map[string]bool
	returns                             [][2]string
	returnSet                           bool
	// hl holds HIGHLIGHT's and SUMMARIZE's settings.
	hl fieldList
	// multi replies a JSON document's values as dialect 3 does, expand
	// as FORMAT EXPAND does (RESP3 values).
	multi, expand bool
	// compiled is what compileSearchArgs read.
	compiled *compiledArgs
	// filterFields are FILTER's and GEOFILTER's fields, numeric first.
	filterFields  []legacyFilterField
	sortBy        string
	sortAt        int
	limitSet      bool
	sortDesc      bool
	offset, limit int
	cursor        cursorSettings
	// pipe is what the search's APPLY, LOAD and FILTER steps left, and
	// stepKeys the keys they made.
	pipe     *searchPipe
	stepKeys *pipelineKeys
	// sortKeyField is the schema field of the sorter's key, when the
	// steps' sorter found one (sortKeySet).
	sortKeyField *search.Field
	sortKeySet   bool
}

func parseSearchRequest(ctx *Context) (*searchRequest, error) {
	comp, err := compileSearchArgs(ctx, modeSearch)
	if err != nil {
		return nil, err
	}
	r := &searchRequest{limit: 10, opts: search.QueryOptions{Params: map[string]string{}}, compiled: comp}
	noRows := false
	n := ctx.ArgCount()
	for i := 2; i < n; i++ {
		// compileSearchArgs has checked the arguments and knows where
		// each option ends; a step (APPLY, LOAD, FILTER after one) is not
		// read here.
		last, ok := comp.spans[i]
		if !ok || comp.steps[i] {
			// FT.SEARCH's APPLY, LOAD and FILTER steps are not run.
			continue
		}
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "NOCONTENT":
			r.noContent = true
		case "VERBATIM":
			r.opts.Verbatim = true
		case "NOSTOPWORDS":
			r.opts.NoStopwords = true
		case "WITHSCORES":
			r.withScores = true
		case "WITHSORTKEYS":
			r.withSortKeys = true
		case "WITHPAYLOADS":
			r.withPayloads = true
		case "INORDER":
			r.opts.InOrder = true
		case "EXPLAINSCORE":
			r.opts.ExplainScore = true
		case "FILTER":
			// compileSearchArgs has checked the bounds.
			if i+3 >= n {
				return nil, errors.New("FILTER requires 3 arguments") //nolint:staticcheck // RediSearch's reply text
			}
			lo, loIncl, _ := parseLegacyRange(cString(ctx.ArgString(i+2)), true)
			hi, hiIncl, _ := parseLegacyRange(cString(ctx.ArgString(i+3)), false)
			r.filters = append(r.filters, search.NumericFilter(cString(ctx.ArgString(i+1)), lo, hi, loIncl, hiIncl))
			r.filterFields = append(r.filterFields, legacyFilterField{name: cString(ctx.ArgString(i + 1))})
		case "GEOFILTER":
			if i+5 >= n {
				return nil, errors.New("GEOFILTER requires 5 arguments") //nolint:staticcheck // RediSearch's reply text
			}
			var v [3]float64
			for k := range v {
				v[k], _ = cStrtod(ctx.ArgString(i + 2 + k))
			}
			f, err := search.GeoFilter(cString(ctx.ArgString(i+1)), v[0], v[1], v[2], cString(ctx.ArgString(i+5)))
			if err != nil {
				return nil, err
			}
			r.filters = append(r.filters, f)
			r.filterFields = append(r.filterFields, legacyFilterField{name: cString(ctx.ArgString(i + 1)), geo: true})
		case "INKEYS":
			keys := spanArgs(ctx, i, last)
			r.inKeys = make(map[string]bool)
			for _, k := range keys {
				r.inKeys[k] = true
			}
			// The query reads the keys as RediSearch's id list.
			r.opts.InKeys = append([]string{}, keys...)
		case "INFIELDS":
			fields := spanArgs(ctx, i, last)
			r.opts.InFields = fields
		case "RETURN":
			fields := spanArgs(ctx, i, last)
			r.returnSet, r.returns = true, nil
			for j := 0; j < len(fields); j++ {
				name, as := fields[j], fields[j]
				if j+1 < len(fields) && strings.EqualFold(fields[j+1], "AS") {
					if j+2 >= len(fields) {
						return nil, errors.New("RETURN path AS name - must be accompanied with NAME") //nolint:staticcheck // RediSearch's reply text
					}
					if as = fields[j+2]; strings.EqualFold(as, "AS") {
						return nil, errors.New("Alias for RETURN cannot be `AS`") //nolint:staticcheck // RediSearch's reply text
					}
					j += 2
				}
				r.returns = append(r.returns, [2]string{name, as})
			}
			if len(fields) == 0 {
				r.noContent = true
			}
		case "SORTBY":
			if i+1 >= n {
				return nil, errors.New("Bad arguments for SORTBY: Expected an argument, but none provided") //nolint:staticcheck // RediSearch's reply text
			}
			// FT.SEARCH's SORTBY names a property as it is, '@' included.
			r.sortBy = ctx.ArgString(i + 1)
			r.sortAt = i
			r.sortDesc = last == i+2 && strings.EqualFold(cString(ctx.ArgString(last)), "DESC")
		case "LIMIT":
			off, num, err := parseLimit(ctx, i)
			if err != nil {
				return nil, err
			}
			r.offset, r.limit, r.limitSet = off, num, true
			// LIMIT 0 0 makes the search count only, whatever LIMIT
			// follows: RediSearch's NOROWS flag stays set.
			noRows = noRows || num == 0
		case "PARAMS":
			params := spanArgs(ctx, i, last)
			for j := 0; j+1 < len(params); j += 2 {
				r.opts.Params[params[j]] = params[j+1]
			}
		case "SUMMARIZE", "HIGHLIGHT":
			r.highlight = true
			if _, err := r.hl.parseSummarize(ctx, i, strings.EqualFold(ctx.ArgString(i), "HIGHLIGHT")); err != nil {
				return nil, err
			}
		case "DIALECT":
			r.opts.Dialect = comp.dialect
		case "WITHCURSOR":
			if _, err := parseCursorSettings(ctx, i, &r.cursor); err != nil {
				return nil, err
			}
		case "SCORER":
			// AREQ_ApplyContext refuses an unknown scorer.
			if scorer, err := search.ParseScorer(ctx.ArgString(i + 1)); err == nil {
				r.opts.Scorer = scorer
			}
		case "PAYLOAD":
			payload := cString(ctx.ArgString(i + 1))
			r.extra().Payload = &payload
		case "SLOP":
			slopOption(ctx, i, &r.opts)
		}
		i = last
	}
	if r.opts.ExplainScore && !r.withScores {
		return nil, errors.New("EXPLAINSCORE must be accompanied with WITHSCORES") //nolint:staticcheck // RediSearch's reply text
	}
	if noRows {
		r.limit = 0
	}
	comp.withLanguage(&r.opts)
	if r.returnSet {
		// RETURN's fields come after those HIGHLIGHT and SUMMARIZE named,
		// which it keeps only if it returns them too.
		r.hl.restrictReturn(r.returns)
		r.returns = r.returns[:0]
		for _, f := range r.hl.fields {
			r.returns = append(r.returns, [2]string{f.path, f.name})
		}
	}
	return r, nil
}

// placeFilters gives the query its FILTER and GEOFILTER nodes, which
// RediSearch puts in front of it, numeric ones first; in dialect 1 one on
// a field the schema lacks, or of another type, matches nothing.
func (r *searchRequest) placeFilters(idx *search.Index) {
	if f := legacyFilterNodes(idx, r.compiled.dialect, r.filterFields, r.filters); len(f) > 0 {
		r.extra().Filters = f
	}
}

func legacyFilterNodes(idx *search.Index, dialect int, fields []legacyFilterField, nodes []search.Node) []search.Node {
	if dialect == 0 {
		dialect = search.DefaultDialect()
	}
	var out []search.Node
	for _, geo := range []bool{false, true} {
		for k, f := range fields {
			if f.geo != geo {
				continue
			}
			n := nodes[k]
			if dialect == 1 {
				var fs *search.Field
				for i := range idx.Fields {
					if idx.Fields[i].Name == f.name {
						fs = &idx.Fields[i]
						break
					}
				}
				if fs == nil || (geo && fs.Type != search.FieldGeo) || (!geo && fs.Type != search.FieldNumeric) {
					n = search.EmptyNode()
				}
			}
			out = append(out, n)
		}
	}
	return out
}

// extra returns the request's QueryExtras, made on first use.
func (r *searchRequest) extra() *search.QueryExtras {
	if r.opts.Extra == nil {
		r.opts.Extra = &search.QueryExtras{}
	}
	return r.opts.Extra
}

func cmdFTSEARCH(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	idx, ok := searchIndexesFor(ctx).GetForQuery(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	req, err := parseSearchRequest(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	if err := req.compiled.applyContext(idx, ctx.Writer.IsRESP3()); err != nil {
		return ctx.WriteError(err)
	}
	req.multi, req.expand = req.compiled.multiValues(), req.compiled.expand
	req.placeFilters(idx)
	query, err := search.ParseQuery(idx, ctx.ArgString(1), req.opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	if err := req.checkLegacyFilters(idx); err != nil {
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
	var stepPlan *searchStepPlan
	if req.hasSteps(ctx) {
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].doc.Before(hits[j].doc) })
		sh := make([]stepHit, 0, len(hits))
		for i := range hits {
			h := &hits[i]
			doc := idx.Content(ctx.Store, h.doc.Key)
			if doc == nil {
				doc = h.doc
			}
			sh = append(sh, stepHit{doc: doc, score: h.score, yields: h.yields})
		}
		if stepPlan, err = buildSearchSteps(ctx, idx, req, query, sh); err != nil {
			return ctx.WriteError(err)
		}
	} else if err := req.checkSortKey(ctx, idx, query); err != nil {
		return ctx.WriteError(err)
	}
	// The reply's steps are built after the query's iterators: a search
	// that sends no fields (NOCONTENT, LIMIT 0 0) builds none to check.
	if !req.noContent && req.limit > 0 && req.hl.active() {
		if err := req.hl.checkSummarized(idx, req, searchSortName(idx, req)); err != nil {
			return ctx.WriteError(err)
		}
	}
	total := len(hits)
	// start is where the page begins in hits.
	start := req.offset
	if stepPlan != nil {
		order, pipe, err := stepPlan.run(req)
		if err != nil {
			return ctx.WriteError(err)
		}
		total -= stepPlan.drops
		page := make([]hit, 0, len(order))
		for _, i := range order {
			page = append(page, hits[i])
		}
		hits, start, req.pipe = page, 0, pipe
	}
	jsonSorted := stepPlan != nil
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
	if req.compiled.optimize && stepPlan == nil {
		var indexOrder bool
		total, indexOrder = optimizedTotal(req, query, len(hits))
		if indexOrder {
			// Without a scorer or sorter the results come as the index
			// reads them.
			sort.SliceStable(hits, func(i, j int) bool { return hits[i].doc.Before(hits[j].doc) })
		}
	}
	resp3 := ctx.Writer.IsRESP3()
	var entries [][]*resp.Value
	order := &fieldOrder{}
	if req.pipe != nil {
		// The keys the steps made come before those the documents load.
		for _, name := range req.pipe.order {
			order.add(name)
		}
	}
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
			v := resp.DoubleValue(fpconvDtoa(score))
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
			hl = idx.Highlighter(ctx.Store, query, cached)
		}
		// The highlighter wrote the row's values before they reply.
		text := replyText(idx, h.doc, req, h.yields, hl)
		if req.withSortKeys {
			add("sortkey", replyKeyValue(searchReplyKey(idx, req, h.doc, h.yields, req.sortBy, true, text)))
		}
		if required := req.compiled.required; len(required) > requiredFrom(req.withSortKeys) {
			var pairs []*resp.Value
			for _, name := range required[requiredFrom(req.withSortKeys):] {
				v := replyKeyValue(searchReplyKey(idx, req, h.doc, h.yields, name, false, text))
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

// searchSortName is the name SORTBY's field takes in a search's reply.
func searchSortName(idx *search.Index, req *searchRequest) string {
	if req.sortBy == "" {
		return ""
	}
	if f := idx.Field(req.sortBy); f != nil && !idx.JSON {
		return f.Identifier
	}
	return req.sortBy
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
	if sortName := searchSortName(idx, req); sortName != "" {
		o.add(sortName)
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
			if req.pipe != nil && req.pipe.owned[r[1]] {
				// A key the steps wrote or loaded, which RETURN does not
				// load again.
				if v, null, ok := req.pipe.value(doc.Key, r[1]); ok {
					if null {
						expanded[r[1]] = resp.NullBulkString()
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
			if !req.multi && doc.JSON != nil && r[0] == req.sortBy && r[1] == r[0] {
				// Before dialect 3 the SORTBY field, returned under its own
				// name, keeps the value the sorter read: a SORTABLE field's
				// sorting vector value (an array's first value, nothing for
				// a null).
				if f := idx.Field(r[0]); f != nil && f.Name == r[0] && f.Sortable {
					if v, ok := search.JSONSortOf(idx, doc, r[0], false); ok && v.Kind != search.JSONSortNull {
						values[r[1]] = v.Out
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
			out = append(out, resp.BulkString(y[0]), resp.BulkString(y[1]))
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
				// A null RediSearch loaded (a field not SORTABLE) replies as
				// one.
				if v, ok := search.JSONSortOf(idx, doc, req.sortBy, req.multi); ok && v.Kind == search.JSONSortNull {
					out = append(out, resp.BulkString(req.sortBy), resp.NullBulkString())
				} else if ok {
					out = append(out, resp.BulkString(req.sortBy), resp.BulkString(v.Out))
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
		if fields := requiredJSONFields(idx, req, yields); len(fields) > 0 {
			// They reply as RETURN would send them.
			sub := *req
			sub.returns, sub.returnSet, sub.pipe, sub.sortBy = fields, true, nil, ""
			out = append(out, documentReply(idx, doc, &sub, nil, nil, nil).Array...)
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
		if spec, ok := req.hl.specFor(name); ok {
			if out, changed := hl.Summarize(name, v, spec); changed {
				return out
			}
		}
		return v
	}
}

func cmdFTAGGREGATE(ctx *Context) error {
	if ctx.ArgCount() < 2 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	idx, ok := searchIndexesFor(ctx).GetForQuery(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	comp, err := compileSearchArgs(ctx, modeAggregate)
	if err != nil {
		return ctx.WriteError(err)
	}
	ctx.searchArgs = comp
	if err := comp.applyContext(idx, ctx.Writer.IsRESP3()); err != nil {
		return ctx.WriteError(err)
	}
	opts := search.QueryOptions{Params: map[string]string{}}
	var cursor cursorSettings
	n := ctx.ArgCount()
	for i := 2; i < n; i++ {
		last, ok := comp.spans[i]
		if !ok {
			continue
		}
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "WITHCURSOR":
			if _, err := parseCursorSettings(ctx, i, &cursor); err != nil {
				return ctx.WriteError(err)
			}
		case "VERBATIM":
			opts.Verbatim = true
		case "SLOP":
			slopOption(ctx, i, &opts)
		case "INORDER":
			opts.InOrder = true
		case "PAYLOAD":
			payload := cString(ctx.ArgString(i + 1))
			opts.Extra = &search.QueryExtras{Payload: &payload}
		case "SCORER":
			if scorer, err := search.ParseScorer(ctx.ArgString(i + 1)); err == nil {
				opts.Scorer = scorer
			}
		case "DIALECT":
			opts.Dialect = comp.dialect
		case "PARAMS":
			params := spanArgs(ctx, i, last)
			for j := 0; j+1 < len(params); j += 2 {
				opts.Params[params[j]] = params[j+1]
			}
			i = last
		case "INKEYS", "INFIELDS":
			list := spanArgs(ctx, i, last)
			if strings.EqualFold(ctx.ArgString(i), "INKEYS") {
				opts.InKeys = append([]string{}, list...)
			} else {
				opts.InFields = list
			}
			i = last
		}
	}
	// RediSearch builds the whole pipeline before a row runs through it,
	// so an error in a step wins over what an earlier step does to rows.
	// RediSearch parses the steps' arguments before the query, and builds
	// the steps after it: the steps run without rows twice first, once
	// only reading their arguments (syntax), once checking what they read.
	var query search.Node
	run := func(found []search.Hit, trace *aggregateTrace, syntax bool) (*aggregation, error) {
		addScores := comp.addScores
		var rows []*search.Row
		// read is how many documents the query had read when a row came from
		// each: RediSearch's total counts the documents read before the first
		// row it sends, unless a GROUPBY or SORTBY read them all first.
		read := make(map[*search.Row]int)
		docs := make(map[*search.Row]*search.Document)
		for i, h := range found {
			if d := idx.Content(ctx.Store, h.Doc.Key); d != nil {
				r := idx.NewRow(d)
				if comp.multiValues() {
					r.SetMulti(comp.expand)
				}
				r.SetDocID(int64(i + 1))
				r.SetScore(h.Score)
				if opts.MatchedTerms {
					r.SetMatchedTerms(h.Terms)
				}
				for _, y := range h.Yields {
					r.Set(y[0], y[1])
				}
				if addScores {
					r.SetFloat("__score", h.Score)
				}
				rows = append(rows, r)
				read[r] = i + 1
				docs[r] = h.Doc
			}
		}
		if trace != nil {
			trace.matched = len(rows)
		}
		pipeline := newPipelineKeys(idx)
		if query != nil {
			for _, y := range search.Yields(query) {
				pipeline.write(y)
			}
		}
		if addScores {
			pipeline.write("__score")
		}
		grouped, sorted, arranged, groups := false, false, false, 0
		// countOnly marks a page of no rows: no step after it runs.
		countOnly := false
		offset, limit := 0, -1
		// readCap is how many documents the query read before a LIMIT
		// that pages rows mid-pipeline filled its page, or -1.
		readCap := -1
		// failed holds the rows an APPLY or FILTER could not evaluate. The
		// rows stream through the steps, so an error stops the reply where
		// the row comes, unless a GROUPBY or SORTBY needs every row first.
		failed := make(map[*search.Row]error)
		// RediSearch's evaluator keeps its first error from row to row; a
		// query replies with it when it is set once the first row comes out,
		// or once a GROUPBY or SORTBY has read every row. statusAt holds the
		// error set after each row's last evaluation.
		state := &search.EvalState{}
		statusAt := make(map[*search.Row]error)
		// rowErr holds the error each row's own evaluation set: RediSearch
		// 8.12 clears its status after each cursor read, which then replies
		// with an error a row it read set.
		rowErr := make(map[*search.Row]rowStatus)
		var lastRow *search.Row
		lastHits, lastClears := 0, 0
		settle := func() {
			if lastRow == nil {
				return
			}
			hits := state.Hits()
			clears, atClear := state.Clears()
			st := rowStatus{cleared: clears > lastClears}
			if st.cleared && hits > atClear || !st.cleared && hits > lastHits {
				st.err = state.LastErr()
			}
			// A row the steps after a GROUPBY or SORTBY ran on is read
			// with the page it is on; one before them, with the first.
			st.afterArrange = grouped || sorted
			if st.cleared || st.err != nil {
				rowErr[lastRow] = st
			}
			lastRow = nil
		}
		// failedAfter are the failed rows the steps after a GROUPBY or
		// SORTBY failed on: a cursor reads them with their page.
		failedAfter := make(map[*search.Row]bool)
		// dropped are the rows a FILTER dropped.
		dropped := make(map[*search.Row]bool)
		evalFailed := func(r *search.Row) {
			err := state.Err()
			if err == nil {
				err = errors.New("Generic error evaluating expression") //nolint:staticcheck // RediSearch's reply text
			}
			failed[r] = err
			if grouped || sorted {
				failedAfter[r] = true
			}
		}
		barrier := func() error {
			for _, r := range rows {
				if err, ok := failed[r]; ok {
					return err
				}
			}
			if err := state.Err(); err != nil {
				return err
			}
			clear(statusAt)
			return nil
		}
		// consumed are the steps a streamed run took in, by the index of
		// their first argument, with that of their last; pageDropped are
		// rows a FILTER after a streamed page dropped.
		consumed := make(map[int]int)
		pageDropped := make(map[*search.Row]bool)
		// dropsAt are, by row that passed its steps, the rows the FILTERs
		// had dropped by then; arrangeDrops those dropped before the last
		// GROUPBY (none, as the groups count) or SORTBY.
		dropsAt := make(map[*search.Row]int)
		arrangeDrops := 0
		// pager is the last page an arrange step cut with steps after it:
		// the rows that reached it, and its offset and limit.
		var pager struct {
			rows          []*search.Row
			offset, limit int
		}
		// RediSearch 8.12 serializes every row before it replies; its total
		// is the documents its index read then, less the rows a FILTER
		// dropped (after the last GROUPBY, which sets it to its groups).
		// With search-workers on, a LOAD buffers every row before it.
		drops, loads := 0, false
		for i := 2; i < n; i++ {
			if last, ok := consumed[i]; ok {
				i = last
				continue
			}
			word := strings.ToUpper(ctx.ArgString(i))
			if last, ok := comp.spans[i]; ok {
				switch word {
				case "LOAD", "GROUPBY", "APPLY", "FILTER", "SORTBY", "LIMIT":
				default:
					// The query's options, read before the steps.
					i = last
					continue
				}
			} else {
				continue
			}
			switch word {
			case "LOAD":
				if !syntax {
					if err := checkLoadStep(ctx, i, grouped); err != nil {
						return nil, err
					}
				}
				if i+1 < n && ctx.ArgString(i+1) == "*" {
					loads = true
					// The query's keys are made before a row loads, so
					// LOAD * leaves those a later APPLY writes too.
					pipeline.prepareLoadAll(ctx, i)
					for _, r := range pagedRows(rows, offset, limit) {
						pipeline.loadRow(r)
					}
					i++
					continue
				}
				fields, last, err := countedArgs(ctx, i)
				if err != nil {
					return nil, err
				}
				for j := 0; j < len(fields); j++ {
					name := strings.TrimPrefix(fields[j], "@")
					as := name
					if j+2 < len(fields) && strings.EqualFold(fields[j+1], "AS") {
						as = fields[j+2]
						j += 2
					}
					if !pipeline.loadKey(name, as) {
						continue
					}
					loads = loads || loadReadsDocument(idx, name)
					for _, r := range rows {
						r.LoadAs(name, as)
					}
				}
				i = last
			case "GROUPBY":
				props, last, err := countedArgs(ctx, i)
				if err != nil {
					return nil, err
				}
				for _, prop := range props {
					if !strings.HasPrefix(prop, "@") {
						return nil, errors.New("Bad arguments for GROUPBY: Unknown property `" + prop + "`. Did you mean `@" + prop + "`?") //nolint:staticcheck // RediSearch's reply text
					}
				}
				i = last
				var reducers []search.Reducer
				for i+1 < n && strings.EqualFold(ctx.ArgString(i+1), "REDUCE") {
					if i+2 >= n {
						return nil, errors.New("Bad arguments for REDUCE: Expected an argument, but none provided") //nolint:staticcheck // RediSearch's reply text
					}
					fn := ctx.ArgString(i + 2)
					args, last, err := countedArgs(ctx, i+2)
					if err != nil {
						return nil, err
					}
					red := search.Reducer{Fn: fn, Args: args}
					i = last
					for j := i + 1; j < n; j++ {
						red.Tail = append(red.Tail, ctx.ArgString(j))
					}
					if i+2 < n && strings.EqualFold(ctx.ArgString(i+1), "AS") {
						red.As, red.AsSet = ctx.ArgString(i+2), true
						i += 2
					}
					reducers = append(reducers, red)
				}
				if syntax {
					arranged = false
					continue
				}
				if err := pipeline.group(rows, props, reducers); err != nil {
					return nil, err
				}
				if err := barrier(); err != nil {
					return nil, err
				}
				if rows, err = search.Group(rows, props, reducers); err != nil {
					return nil, err
				}
				grouped, arranged, groups = true, false, len(rows)
				drops, arrangeDrops = 0, 0
				if trace != nil {
					trace.groups = append(trace.groups, len(rows))
				}
			case "SORTBY", "LIMIT":
				last := aggregateStepEnd(ctx, i)
				if word == "SORTBY" {
					if _, end, err := countedArgs(ctx, i); err == nil {
						last = end
						if end+2 < n && strings.EqualFold(ctx.ArgString(end+1), "MAX") {
							last = end + 2
						}
					}
				} else {
					last = i + 2
				}
				if arranged {
					i = last
					continue
				}
				arranged = true
				arr, err := scanArrange(ctx, i)
				if err != nil {
					return nil, err
				}
				i = last
				if arr.sorted && !syntax {
					if err := pipeline.sortBy(rows, arr.keys); err != nil {
						return nil, err
					}
					if err := barrier(); err != nil {
						return nil, err
					}
					keep := len(rows)
					if max := arr.offset + arr.limit; !arr.limited || arr.limit != 0 {
						keep = max
						if keep == 0 {
							keep = 10
						}
					}
					var sortErr error
					if rows, sortErr = search.SortRowsTopErr(rows, arr.keys, keep); sortErr != nil {
						return nil, sortErr
					}
					sorted, arrangeDrops = true, drops
				}
				switch {
				case arr.limited && arr.limit == 0 && !arr.last:
					// A page of no rows lets no row on to the next GROUPBY.
					rows = rows[:0]
				case arr.limited && arr.limit == 0:
					// A page of no rows only counts them: the steps after
					// it get none.
					offset, limit = 0, 0
					countOnly = true
				case arr.offset == 0 && (arr.limit == 0 || arr.sorted):
				case arr.last && !arr.filterAfter:
					offset, limit = arr.offset, arr.limit
				default:
					if !grouped {
						pager.rows = append(pager.rows[:0], rows...)
						pager.offset, pager.limit = arr.offset, arr.limit
					}
					from := min(arr.offset, len(rows))
					to := min(from+arr.limit, len(rows))
					// The rows the page skips still came through the
					// steps before it: an error there ends the query.
					for _, r := range rows[:from] {
						if _, ok := failed[r]; ok {
							from, to = 0, 1
							rows = []*search.Row{r}
							break
						}
					}
					// A full page stops the query: RediSearch reads no
					// document after the page's last row.
					if !grouped && to > from && to-from == arr.limit {
						if at, ok := read[rows[to-1]]; ok && (readCap < 0 || at < readCap) {
							readCap = at
						}
					}
					if from < to {
						search.PageDocID(rows[:from], rows[from])
					}
					rows = rows[from:to]
				}
				if len(pageDropped) > 0 {
					kept := rows[:0]
					for _, r := range rows {
						if !pageDropped[r] {
							kept = append(kept, r)
						}
					}
					rows = kept
					clear(pageDropped)
				}
			case "APPLY", "FILTER":
				// A run of APPLY, FILTER and LOAD steps, with a LIMIT among
				// them that only pages rows, streams each row through all
				// of them before the next row, as RediSearch's result
				// processors do: the evaluator's error status carries from
				// row to row, and the page stops pulling rows once full.
				// The loop skips the steps the run takes in when it gets to
				// them; the LIMIT it does not skip: the page is cut there.
				var ops []*streamOp
				paged := false
				j := i
			collect:
				for j < n {
					w := strings.ToUpper(ctx.ArgString(j))
					switch w {
					case "APPLY", "FILTER":
						if j+1 >= n {
							return nil, errors.New("Bad arguments for APPLY/FILTER: Expected an argument, but none provided") //nolint:staticcheck // RediSearch's reply text
						}
						// An APPLY without AS names its value after the
						// expression.
						text, name, next := ctx.ArgString(j+1), ctx.ArgString(j+1), j+2
						if w == "APPLY" && next < n && strings.EqualFold(ctx.ArgString(next), "AS") {
							if next+1 >= n {
								return nil, errors.New("AS needs argument")
							}
							name, next = ctx.ArgString(next+1), next+2
						}
						consumed[j] = next - 1
						j = next
						if syntax {
							continue
						}
						expr, err := search.ParseExpr(text)
						if err != nil {
							return nil, err
						}
						if err := pipeline.readExpr(rows, expr); err != nil {
							return nil, err
						}
						op := &streamOp{kind: opEval, expr: expr, filter: w == "FILTER", trace: filterTrace{failAt: -1}}
						if !op.filter {
							op.name = name
							pipeline.write(name)
						}
						ops = append(ops, op)
					case "LOAD":
						if j+1 < n && ctx.ArgString(j+1) == "*" {
							consumed[j] = j + 1
							pipeline.prepareLoadAll(ctx, j)
							ops = append(ops, &streamOp{kind: opLoadAll, buffers: true})
							loads = true
							j += 2
							continue
						}
						fields, last, err := countedArgs(ctx, j)
						if err != nil {
							return nil, err
						}
						consumed[j] = last
						j = last + 1
						op := &streamOp{kind: opLoad}
						for k := 0; k < len(fields); k++ {
							name := strings.TrimPrefix(fields[k], "@")
							as := name
							if k+2 < len(fields) && strings.EqualFold(fields[k+1], "AS") {
								as = fields[k+2]
								k += 2
							}
							if pipeline.loadKey(name, as) {
								op.loads = append(op.loads, [2]string{name, as})
								op.buffers = op.buffers || loadReadsDocument(idx, name)
								loads = loads || op.buffers
							}
						}
						ops = append(ops, op)
					case "LIMIT":
						// A segment's later LIMITs only set its page.
						if arranged || paged {
							j += 3
							continue
						}
						arr, err := scanArrange(ctx, j)
						if err != nil {
							return nil, err
						}
						if arr.sorted || arr.limit <= 0 {
							break collect
						}
						paged = true
						ops = append(ops, &streamOp{kind: opPage, offset: arr.offset, limit: arr.limit})
						j += 3
					case "SORTBY":
						// A SORTBY after the segment's first SORTBY or
						// LIMIT joins that step: nothing runs here.
						if !arranged && !paged {
							break collect
						}
						last := j
						if _, end, err := countedArgs(ctx, j); err == nil {
							last = end
							if end+2 < n && strings.EqualFold(ctx.ArgString(end+1), "MAX") {
								last = end + 2
							}
						}
						j = last + 1
					case "GROUPBY":
						break collect
					default:
						j = aggregateStepEnd(ctx, j) + 1
					}
				}
				i = consumed[i]
				if syntax {
					continue
				}
				// A row a FILTER drops leaves its document id in the result
				// RediSearch passes on, which a grouped row after it keeps.
				var carry search.DocIDCarry
				// removed are the rows a FILTER dropped before a page:
				// those it dropped after one the page cut counted.
				removed := make(map[*search.Row]bool)
				afterPage := make(map[*search.Row]bool)
				ri := 0
				// Rows a LIMIT the reply applies at its end drops, and
				// every row after a page of none, never reach the steps.
				src := func() (*search.Row, rpCode) {
					for ri < len(rows) {
						r := rows[ri]
						ri++
						if countOnly || limit > 0 && (ri-1 < offset || ri-1 >= offset+limit) {
							continue
						}
						carry.Take(r)
						if _, ok := failed[r]; ok {
							for _, op := range ops {
								if op.filter && op.trace.failAt < 0 {
									op.trace.failAt = op.in
								}
							}
							continue
						}
						return r, rpOK
					}
					return nil, rpEOF
				}
				begin := func(r *search.Row) {
					if lastRow != r {
						settle()
						lastRow, lastHits = r, state.Hits()
						lastClears, _ = state.Clears()
					}
				}
				p := &rowPuller{src: src, fail: func(r, from *search.Row) {
					failed[r] = failed[from]
					if grouped || sorted {
						failedAfter[r] = true
					}
				}}
				for _, op := range ops {
					switch op.kind {
					case opPage:
						p.steps = append(p.steps, pullStep{kind: rpPage, offset: op.offset, limit: op.limit, run: func(r *search.Row) rpCode {
							afterPage[r] = true
							return rpOK
						}})
					case opLoad, opLoadAll:
						step := pullStep{run: func(r *search.Row) rpCode {
							if op.kind == opLoadAll {
								pipeline.loadRow(r)
								return rpOK
							}
							for _, l := range op.loads {
								r.LoadAs(l[0], l[1])
							}
							return rpOK
						}}
						if op.buffers && searchWorkers() > 0 {
							step.kind = rpBuffer
						}
						p.steps = append(p.steps, step)
					case opEval:
						p.steps = append(p.steps, pullStep{run: func(r *search.Row) rpCode {
							begin(r)
							pos := op.in
							op.in++
							if !op.filter {
								if !op.expr.Apply(r, op.name, state) {
									evalFailed(r)
									return rpErr
								}
								statusAt[r] = state.Err()
								return rpOK
							}
							keep, ok := op.expr.Keep(r, state)
							if !ok {
								evalFailed(r)
								if op.trace.failAt < 0 {
									op.trace.failAt = pos
								}
								return rpErr
							}
							statusAt[r] = state.Err()
							if !keep {
								drops++
								dropped[r] = true
								carry.Drop(r)
								// The page counted the row: it goes once
								// the page is cut.
								if afterPage[r] {
									pageDropped[r] = true
								} else {
									removed[r] = true
								}
								return rpGone
							}
							op.trace.passed = append(op.trace.passed, pos)
							return rpOK
						}})
					}
				}
				// A GROUPBY or SORTBY after the run reads every row; else
				// the reply reads as many as a cursor read sends.
				chunk := math.MaxInt
				if cursor.on && j >= n {
					chunk = cursor.count
				}
				p.drain(chunk, false, func(r *search.Row) { dropsAt[r] = drops })
				kept := rows[:0]
				for _, r := range rows {
					if !removed[r] {
						kept = append(kept, r)
					}
				}
				settle()
				rows = kept
				if trace != nil {
					for _, op := range ops {
						if op.filter {
							trace.filters = append(trace.filters, op.trace)
						}
					}
				}
			case "PARAMS":
				_, last, err := countedArgs(ctx, i)
				if err != nil {
					return nil, err
				}
				i = last
			case "TIMEOUT", "DIALECT":
				i++
			case "WITHCURSOR":
				last, err := parseCursorSettings(ctx, i, &cursor)
				if err != nil {
					return nil, err
				}
				i = last
			}
		}
		hits := make([]*search.Document, len(found))
		for i, h := range found {
			hits[i] = h.Doc
		}
		if len(comp.required) > 0 && len(rows) > 0 {
			// RediSearch looks the names up as it sends the first row: a
			// SORTABLE field it finds in the schema joins the row.
			for _, name := range comp.required {
				if !pipeline.known[name] && !pipeline.loadedSet[name] {
					pipeline.read(rows, name, false)
				}
			}
		}
		agg := &aggregation{idx: idx, hits: hits, order: pipeline.replyOrder(), rows: rows, read: read, docs: docs, failed: failed, failedAfter: failedAfter, dropped: dropped, statusAt: statusAt, rowErr: rowErr, finalStatus: state.Err(), found: len(found), next: offset, end: len(rows), limitEnd: -1, withScores: comp.withScores, expand: comp.expand}
		agg.dropsAt, agg.arrangeDrops = dropsAt, arrangeDrops
		if len(comp.required) > 0 {
			agg.required = comp.required
			agg.requiredKey = aggregateRequiredKey(idx, pipeline, docs)
		}
		if limit >= 0 {
			agg.end, agg.limitEnd = min(len(rows), offset+limit), offset+limit
		}
		if readCap >= 0 && readCap < agg.found {
			agg.found = readCap
		}
		if grouped || sorted {
			agg.ranked, agg.total = true, len(found)
			if grouped {
				agg.total = groups
			}
		}
		buffered := loads && searchWorkers() > 0
		if buffered && !grouped && !sorted && limit < 0 && pager.limit > 0 {
			// The page stands before steps that dropped some of its rows:
			// the loader read as far as the page needed, and the rows a
			// FILTER after it dropped come off the total.
			after := make(map[*search.Row]bool)
			for _, r := range pager.rows {
				if dropped[r] {
					after[r] = true
				}
			}
			agg.fixedTotal = newLoaderReads(len(found), pager.offset, pager.limit, pager.rows, read, after).next(math.MaxInt)
			agg.loader = newLoaderReads(len(found), pager.offset, pager.limit, pager.rows, read, after)
		} else {
			agg.fixedTotal = aggregateTotal812(len(found), groups, drops, readCap, grouped, sorted, buffered, offset, limit, rows, read, pageDropped)
			if buffered && !grouped && !sorted && readCap < 0 {
				agg.loader = newLoaderReads(len(found), offset, limit, rows, read, pageDropped)
			}
		}
		return agg, nil
	}
	if _, err := run(nil, nil, true); err != nil {
		return ctx.WriteError(err)
	}
	comp.withLanguage(&opts)
	query, err = search.ParseQuery(idx, ctx.ArgString(1), opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	for i := 2; i < n; i++ {
		if w := strings.ToUpper(ctx.ArgString(i)); (w == "APPLY" || w == "FILTER") && i+1 < n &&
			strings.Contains(strings.ToLower(ctx.ArgString(i+1)), "matched_terms") {
			opts.MatchedTerms = true
		}
	}
	found, err := idx.Search(ctx.Store, query, opts)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !search.NearestFirst(query) {
		sort.Slice(found, func(i, j int) bool { return found[i].Doc.Before(found[j].Doc) })
	}
	if _, err := run(nil, nil, false); err != nil {
		return ctx.WriteError(err)
	}
	agg, err := run(found, ctx.aggTrace, false)
	if err != nil {
		return ctx.WriteError(err)
	}
	if !cursor.on {
		reply, _, err := agg.chunk(ctx, math.MaxInt)
		if err != nil {
			return ctx.WriteError(err)
		}
		return ctx.WriteValue(reply)
	}
	manager := searchIndexesFor(ctx)
	c, err := manager.ReserveCursor(idx, cursor.maxIdle, agg)
	if err != nil {
		return ctx.WriteError(err)
	}
	c.Chunk = cursor.count
	return readCursor(ctx, manager, c, 0)
}

// aggregation holds an FT.AGGREGATE's rows; a cursor sends them in
// chunks. RediSearch streams rows that no GROUPBY or SORTBY gathers, and
// each reply's total counts the documents the query read for it: in RESP2
// until its first row, in RESP3 until its last row, or all that were left
// once the query ran out of documents. A gathered reply sends its total
// once.
type aggregation struct {
	idx    *search.Index
	order  []string
	rows   []*search.Row
	docs   map[*search.Row]*search.Document
	hits   []*search.Document
	read   map[*search.Row]int
	failed map[*search.Row]error
	// failedAfter are the failed rows a step after a GROUPBY or SORTBY
	// failed on.
	failedAfter map[*search.Row]bool
	// dropped are the rows a FILTER dropped.
	dropped map[*search.Row]bool
	// rowErr are, by row, whether its evaluation cleared the status and the
	// error it set after that.
	rowErr map[*search.Row]rowStatus
	// statusAt and finalStatus are the evaluator's error after each row
	// and at the end, which the first reply sends instead of rows.
	statusAt    map[*search.Row]error
	finalStatus error
	found       int
	next        int
	end         int
	limitEnd    int
	pos         int
	ranked      bool
	total       int
	sent        bool
	// withScores sends each row's score before it (WITHSCORES).
	withScores bool
	// fixedTotal is the total a reply of every row sends (RediSearch
	// 8.12's, counted once the rows are serialized).
	fixedTotal int
	// expand marks FORMAT EXPAND's reply.
	expand bool
	// required are the names _REQUIRED_FIELDS gave, whose values each
	// row sends before its fields; requiredKey reads one.
	required    []string
	requiredKey func(r *search.Row, name string) search.ReplyKey
	// dropsAt are, by row, the rows the FILTERs had dropped when it
	// passed them, and arrangeDrops those before the last GROUPBY or
	// SORTBY: a cursor's first read stops the pipeline at its last row.
	dropsAt      map[*search.Row]int
	arrangeDrops int
	// loader follows the safe loader's reads when a LOAD buffers rows.
	loader *loaderReads
}

// chunk replies with up to n rows and reports whether rows remain.
func (a *aggregation) chunk(ctx *Context, n int) (*resp.Value, bool, error) {
	resp3 := ctx.Writer.IsRESP3()
	first := !a.sent
	a.sent = true
	if !first && !a.ranked {
		a.dropStale(ctx.Store, n)
	}
	from := min(a.next, a.end)
	to := max(from, min(a.end, from+min(n, a.end)))
	cursor := n != math.MaxInt
	if !cursor {
		// RediSearch 8.12 runs every row through the steps before it
		// replies, so a step that failed on any is the reply.
		for _, r := range a.rows {
			if err, ok := a.failed[r]; ok {
				return nil, false, err
			}
		}
	}
	if first && !cursor && a.finalStatus != nil {
		// RediSearch 8.12 serializes the rows before it replies: an error
		// any of them set is the reply.
		return nil, false, a.finalStatus
	}
	if first && !cursor && to > from && a.statusAt[a.rows[from]] != nil {
		return nil, false, a.statusAt[a.rows[from]]
	}
	full := to-from == n
	pos := a.pos
	switch {
	case to > from && (full || to == a.limitEnd):
		a.pos = a.read[a.rows[to-1]]
	case to == from && !first && from >= a.limitEnd && a.limitEnd >= 0:
	default:
		a.pos = a.found
	}
	if cursor {
		// A cursor read replies with an error any row it read set, its
		// own (RediSearch 8.12 clears the status between reads), or one
		// a step failed with.
		lo, hi := pos, a.pos
		if a.ranked {
			lo, hi = -1, math.MaxInt
			if !first {
				hi = -1
			}
		}
		for _, r := range a.rows[from:to] {
			if err, ok := a.failed[r]; ok {
				return nil, false, err
			}
		}
		var failAt *search.Row
		for r := range a.failed {
			if a.ranked && a.failedAfter[r] {
				continue
			}
			if at, ok := a.read[r]; ok && at > lo && at <= hi && (failAt == nil || at < a.read[failAt]) {
				failAt = r
			}
		}
		if failAt != nil {
			return nil, false, a.failed[failAt]
		}
		// The status the read's rows left: exists() clears it. Rows the
		// steps after a GROUPBY or SORTBY ran on count on their page.
		var inRead []*search.Row
		onPage := make(map[*search.Row]int, to-from)
		for i, r := range a.rows[from:to] {
			onPage[r] = i
		}
		for r, st := range a.rowErr {
			if at, ok := a.read[r]; ok && at > lo && at <= hi && (!a.ranked || !st.afterArrange) {
				inRead = append(inRead, r)
			} else if _, ok := onPage[r]; ok && st.afterArrange {
				inRead = append(inRead, r)
			}
		}
		key := func(r *search.Row) int {
			if i, ok := onPage[r]; ok && a.rowErr[r].afterArrange {
				return math.MaxInt32 + i
			}
			return a.read[r]
		}
		sort.Slice(inRead, func(i, j int) bool { return key(inRead[i]) < key(inRead[j]) })
		var status error
		for _, r := range inRead {
			st := a.rowErr[r]
			if st.cleared {
				status = nil
			}
			if st.err != nil && (status == nil || st.cleared) {
				status = st.err
			}
		}
		if status != nil {
			return nil, false, status
		}
	}
	// Documents written or deleted since the query are skipped unread.
	read := func(lo, hi int) int {
		if first || hi <= lo {
			return hi - lo
		}
		n := 0
		for _, live := range a.idx.Current(ctx.Store, a.hits[lo:hi]) {
			if live {
				n++
			}
		}
		return n
	}
	var total int
	if !a.ranked {
		total = read(pos, a.pos)
		if cursor {
			// RediSearch 8.12 counts a cursor read's documents read less
			// those a FILTER dropped.
			for r := range a.dropped {
				if at, ok := a.read[r]; ok && at > pos && at <= a.pos {
					total--
				}
			}
		} else if !resp3 && to > from {
			total = read(pos, a.read[a.rows[from]])
		}
	}
	if a.ranked && first {
		total = a.total
		if cursor {
			// RediSearch 8.12's total is less the rows a FILTER after the
			// GROUPBY or SORTBY dropped: those before the read's last row
			// when the read is full, as the pipeline stops there.
			total = a.fixedTotal
			if to > from && to-from == n {
				if d, ok := a.dropsAt[a.rows[to-1]]; ok {
					total = a.total - max(d, a.arrangeDrops)
				}
			}
		}
	}
	if first && n == math.MaxInt {
		total = a.fixedTotal
	}
	if cursor && a.loader != nil {
		total = a.loader.next(n)
	}
	a.next = to
	results := make([]*resp.Value, 0, to-from)
	for _, r := range a.rows[from:to] {
		if a.withScores && !resp3 {
			results = append(results, resp.DoubleValue(fpconvDtoa(r.Score())))
		}
		var required []*resp.Value
		for _, name := range a.required {
			v := replyKeyValue(a.requiredKey(r, name))
			if resp3 {
				required = append(required, resp.BulkString(name), v)
			} else {
				results = append(results, v)
			}
		}
		row := aggregateRowReply(r, resp3, a.expand, a.order)
		if resp3 && len(a.required) > 0 {
			row.Array = append([]*resp.Value{resp.SimpleString("required_fields"), resp.PairsValue(required)}, row.Array...)
		}
		if a.withScores && resp3 {
			row.Array = append([]*resp.Value{resp.SimpleString("score"), resp.DoubleValue(fpconvDtoa(r.Score()))}, row.Array...)
		}
		results = append(results, row)
	}
	return expandFormat(searchReply(resp3, total, results), a.expand), full, nil
}

// dropStale removes, from the next n rows, those whose document was
// written or deleted since the query: RediSearch's index iterator skips
// deleted documents, and a written one is indexed again under a new id.
func (a *aggregation) dropStale(st *store.Store, n int) {
	from := a.next
	for kept := 0; kept < n && from < len(a.rows); {
		window := a.rows[from:min(len(a.rows), from+min(n-kept, len(a.rows)))]
		docs := make([]*search.Document, len(window))
		for i, r := range window {
			docs[i] = a.docs[r]
		}
		live := a.idx.Current(st, docs)
		j := from
		for i, r := range window {
			if live[i] {
				a.rows[j] = r
				j++
			}
		}
		kept += j - from
		a.rows = append(a.rows[:j], a.rows[from+len(window):]...)
		from = j
	}
	a.end = len(a.rows)
	if a.limitEnd >= 0 {
		a.end = min(a.end, a.limitEnd)
	}
}

// listReply is a list value's reply, its items lists in turn.
func listReply(items []search.ListItem, expand bool) *resp.Value {
	list := make([]*resp.Value, 0, len(items))
	for _, item := range items {
		switch {
		case item.List:
			list = append(list, listReply(item.Items, expand))
		case item.Null:
			list = append(list, resp.NullBulkString())
		case item.Num && expand:
			list = append(list, expandNumber(item.F))
		default:
			list = append(list, resp.BulkString(item.Value))
		}
	}
	return resp.ArrayValue(list)
}

// aggregateRowReply sends a row's fields in the order of the pipeline's
// lookup keys, then the fields LOAD * read.
func aggregateRowReply(r *search.Row, resp3, expand bool, order []string) *resp.Value {
	fields := make([]*resp.Value, 0, 2*len(r.Names))
	names := make([]string, 0, len(r.Names))
	listed := make(map[string]bool, len(order))
	for _, name := range order {
		if _, ok := r.Value(name); ok {
			names = append(names, name)
			listed[name] = true
		}
	}
	for _, name := range r.Names {
		if !listed[name] {
			names = append(names, name)
		}
	}
	for _, name := range names {
		v, _ := r.Value(name)
		ms, expanded := r.Expanded(name)
		switch {
		case expanded:
			fields = append(fields, resp.BulkString(name), expandJSONMatches(ms))
		case r.IsNull(name):
			fields = append(fields, resp.BulkString(name), resp.NullBulkString())
		case r.IsList(name):
			fields = append(fields, resp.BulkString(name), listReply(r.ListItems(name), expand))
		default:
			if f, ok := r.PlainNumber(name); ok && expand {
				fields = append(fields, resp.BulkString(name), expandNumber(f))
				continue
			}
			fields = append(fields, resp.BulkString(name), resp.BulkString(v))
		}
	}
	if !resp3 {
		return resp.ArrayValue(fields)
	}
	return resp.PairsValue([]*resp.Value{
		resp.SimpleString("extra_attributes"), resp.PairsValue(fields),
		resp.SimpleString("values"), resp.ArrayValue([]*resp.Value{}),
	})
}

type cursorSettings struct {
	on      bool
	count   int
	maxIdle time.Duration
}

// parseCursorSettings reads WITHCURSOR's MAXIDLE and COUNT after args[i]
// and returns the index of the last argument they use.
func parseCursorSettings(ctx *Context, i int, cs *cursorSettings) (int, error) {
	cs.on = true
	for i+1 < ctx.ArgCount() {
		name := strings.ToUpper(ctx.ArgString(i + 1))
		if name != "MAXIDLE" && name != "COUNT" {
			break
		}
		if i+2 >= ctx.ArgCount() {
			return i, errors.New("Bad arguments for " + name + ": Expected an argument, but none provided") //nolint:staticcheck // RediSearch's reply text
		}
		c := &hcur{args: []string{ctx.ArgString(i + 2)}, end: 1, rstr: true}
		v, rc := c.unsigned(true)
		if rc != acOK {
			return i, badArgs(name, rc)
		}
		if name == "COUNT" {
			cs.count = int(min(v, math.MaxInt32))
		} else {
			cs.maxIdle = time.Duration(v) * time.Millisecond
		}
		i += 2
	}
	if cs.maxIdle == 0 || cs.maxIdle > search.CursorMaxIdle() {
		cs.maxIdle = search.CursorMaxIdle()
	}
	if cs.count == 0 {
		cs.count = search.CursorReadSize
	}
	return i, nil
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
	cid, err := strconv.ParseInt(ctx.ArgString(2), 10, 64)
	if err != nil {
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
			if count, err = strconv.ParseInt(ctx.ArgString(4), 10, 64); err != nil {
				return ctx.WriteError(fmt.Errorf("Bad value for COUNT: `%s`", ctx.ArgString(4))) //nolint:staticcheck // RediSearch's reply text
			}
		}
		c := manager.TakeCursor(uint64(cid))
		if c == nil {
			return notFound()
		}
		if !manager.CursorIndexAlive(c) {
			manager.FreeCursor(c)
			return ctx.WriteError(errors.New("The index was dropped while the cursor was idle")) //nolint:staticcheck // RediSearch's reply text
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
		c := &hcur{args: rargs, pos: p, end: len(rargs), rstr: true}
		if c.atEnd() {
			return ctx.WriteError(errors.New("Need an argument for DIALECT")) //nolint:staticcheck // RediSearch's reply text
		}
		d, rc := c.unsigned(true)
		if rc != acOK || d > 4 {
			return ctx.WriteError(errors.New("DIALECT requires a non negative integer >=1 and <= 4")) //nolint:staticcheck // RediSearch's reply text
		}
		opts.Dialect = int(d)
	}
	if p := argIndex(ctx, "PARAMS", 3); p > 0 {
		c := &hcur{args: rargs, pos: p, end: len(rargs), rstr: true}
		params, rc := c.varArgs()
		if rc != acOK {
			return ctx.WriteError(badArgs("PARAMS", rc))
		}
		if len(params) == 0 || len(params)%2 != 0 {
			return ctx.WriteError(errors.New("Parameters must be specified in PARAM VALUE pairs")) //nolint:staticcheck // RediSearch's reply text
		}
		for j := 0; j < len(params); j += 2 {
			name := cString(params[j])
			if _, dup := opts.Params[name]; dup {
				return ctx.WriteError(errors.New("Duplicate parameter `" + name + "`")) //nolint:staticcheck // RediSearch's reply text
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
		d, ok := search.RedisString2ll(arg(p + 1))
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
	// RediSearch reads FT.EXPLAIN's arguments as a request's.
	comp, err := compileSearchArgs(ctx, modeExplain)
	if err != nil {
		return "", err
	}
	if err := comp.applyContext(idx, ctx.Writer.IsRESP3()); err != nil {
		return "", err
	}
	opts := search.QueryOptions{Params: map[string]string{}, Dialect: comp.dialect}
	var nodes []search.Node
	var fields []legacyFilterField
	for i := 2; i < ctx.ArgCount(); i++ {
		last, ok := comp.spans[i]
		if !ok || comp.steps[i] {
			continue
		}
		switch strings.ToUpper(ctx.ArgString(i)) {
		case "VERBATIM":
			opts.Verbatim = true
		case "NOSTOPWORDS":
			opts.NoStopwords = true
		case "SLOP":
			slopOption(ctx, i, &opts)
		case "INORDER":
			opts.InOrder = true
		case "INKEYS":
			opts.InKeys = spanArgs(ctx, i, last)
		case "PARAMS":
			params := spanArgs(ctx, i, last)
			for j := 0; j+1 < len(params); j += 2 {
				opts.Params[params[j]] = params[j+1]
			}
		case "FILTER":
			// A FILTER of a request a HIGHLIGHT, SUMMARIZE or RETURN made
			// a search's.
			lo, loIncl, _ := parseLegacyRange(cString(ctx.ArgString(i+2)), true)
			hi, hiIncl, _ := parseLegacyRange(cString(ctx.ArgString(i+3)), false)
			nodes = append(nodes, search.NumericFilter(cString(ctx.ArgString(i+1)), lo, hi, loIncl, hiIncl))
			fields = append(fields, legacyFilterField{name: cString(ctx.ArgString(i + 1))})
		case "GEOFILTER":
			var v [3]float64
			for k := range v {
				v[k], _ = cStrtod(ctx.ArgString(i + 2 + k))
			}
			if f, err := search.GeoFilter(cString(ctx.ArgString(i+1)), v[0], v[1], v[2], cString(ctx.ArgString(i+5))); err == nil {
				nodes = append(nodes, f)
				fields = append(fields, legacyFilterField{name: cString(ctx.ArgString(i + 1)), geo: true})
			}
		}
		i = last
	}
	if f := legacyFilterNodes(idx, comp.dialect, fields, nodes); len(f) > 0 {
		opts.Extra = &search.QueryExtras{Filters: f}
	}
	comp.withLanguage(&opts)
	query, err := search.ParseQuery(idx, ctx.ArgString(1), opts)
	if err != nil {
		return "", err
	}
	if err := idx.CheckSuffixScope(query); err != nil {
		return "", err
	}
	// RediSearch 8.12 builds the query's iterators before it describes
	// them, and a vector iterator checks its query vector and parameters.
	if err := idx.CheckVectors(ctx.Store, query, opts); err != nil {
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
	score, ok := search.RedisString2d(scoreStr)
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
				return ctx.WriteError(addArgs("Parsing error for document option " + strings.ToUpper(word) + ": " + acStrerror(acNoArg)))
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
	if language != nil && !rsLanguages[strings.ToLower(*language)] {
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

// slopOption reads the value of the SLOP at i into opts; a negative slop
// is no slop.
func slopOption(ctx *Context, i int, opts *search.QueryOptions) {
	c := &hcur{args: []string{ctx.ArgString(i + 1)}, end: 1, rstr: true}
	v, _ := c.coalescedInt()
	opts.Slop, opts.HasSlop = int(v), v >= 0
}

// aggregateTotal812 is the total RediSearch 8.12 replies an aggregation
// with, once its rows are serialized: the groups of the last GROUPBY, or
// the documents its index read, less the rows a FILTER dropped since. A
// SORTBY reads every document; a buffering loader (LOAD with search
// workers) reads them all too, or as many as a page with an offset asks
// for; else the index stops where the last page filled.
func aggregateTotal812(found, groups, drops, readCap int, grouped, sorted, buffered bool, offset, limit int, rows []*search.Row, read map[*search.Row]int, pageDropped map[*search.Row]bool) int {
	switch {
	case grouped:
		return groups - drops
	case sorted:
		return found - drops
	}
	n := found
	switch {
	case buffered:
		// LIMIT 0 0 only counts: the query reads every document.
		if limit > 0 {
			return newLoaderReads(found, offset, limit, rows, read, pageDropped).next(math.MaxInt)
		}
	case readCap >= 0:
		n = readCap
	case limit >= 0 && offset+limit <= len(rows) && offset+limit > 0:
		n = read[rows[offset+limit-1]]
	}
	return n - drops
}

// loadReadsDocument reports whether RediSearch 8.12 reads a LOAD key from
// the document, which puts a loader in the pipeline: a SORTABLE number,
// or a SORTABLE UNF text or tag, comes from the sorting vector instead.
func loadReadsDocument(idx *search.Index, name string) bool {
	for i := range idx.Fields {
		if f := &idx.Fields[i]; f.Name == name {
			return !f.Sortable || f.Type != search.FieldNumeric && !f.UNF
		}
	}
	return true
}

// rowStatus is what a row's evaluation did to RediSearch's error status:
// whether exists() cleared it, and the error set after that.
type rowStatus struct {
	cleared      bool
	err          error
	afterArrange bool
}

// loaderReads follow Redis 8.12's safe loader, which reads the index
// ahead of its FILTERs in batches as big as the reply's result limit
// leaves: what is left of offset+limit (no more than a cursor read's
// count past the offset), one less for each row the pager skips, while
// it skips the offset; after that what the read still sends (the rest of
// the index without a cursor). The pager stops it at the page's last row
// and a cursor read at its count; a read's total is the documents it read
// less the rows the FILTERs dropped before it stopped.
type loaderReads struct {
	// kept are the positions of the rows that reached the pager; a
	// FILTER after it dropped those in paged, which the pager counted.
	kept, paged   map[int]bool
	found         int
	offset, limit int // limit < 0: no page
	at, end       int
	budget        int
	started       bool
}

func newLoaderReads(found, offset, limit int, rows []*search.Row, read map[*search.Row]int, pageDropped map[*search.Row]bool) *loaderReads {
	s := &loaderReads{kept: make(map[int]bool, len(rows)), paged: make(map[int]bool, len(pageDropped)), found: found, offset: offset, limit: limit}
	for _, r := range rows {
		if at, ok := read[r]; ok {
			s.kept[at] = true
			if pageDropped[r] {
				s.paged[at] = true
			}
		}
	}
	return s
}

// next runs a read of up to n rows and returns its total.
func (s *loaderReads) next(n int) int {
	start, emitted, drops := s.end, 0, 0
	if !s.started {
		s.started = true
		if s.offset > 0 {
			s.budget = s.offset + min(n, s.found)
			if s.limit >= 0 {
				s.budget = s.offset + min(s.limit, n)
			}
		}
	}
	for emitted < n && (s.offset > 0 || s.limit != 0) {
		if s.at == s.end {
			batch := min(n-emitted, s.found-s.end)
			if s.offset > 0 {
				batch = min(s.budget, s.found-s.end)
			}
			if batch <= 0 {
				break
			}
			s.end += batch
		}
		s.at++
		switch {
		case !s.kept[s.at]:
			drops++
		case s.offset > 0:
			s.offset--
			s.budget--
		case s.paged[s.at]:
			drops++
			s.limit--
		default:
			emitted++
			if s.limit > 0 {
				s.limit--
			}
		}
	}
	return s.end - start - drops
}

// searchWorkers is search-workers (WORKERS), 16 by default as in Redis 8.12.
func searchWorkers() int {
	v, _ := search.ConfigValue("WORKERS")
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0
	}
	return n
}
