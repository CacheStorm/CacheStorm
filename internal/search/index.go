// Package search implements the query engine behind the FT commands, after
// RediSearch, the search module built into Redis 8. An index is a
// definition: which keys it covers (HASH or JSON keys under its prefixes)
// and how their fields are read. Queries read those keys when they run, so
// an index always agrees with the keyspace.
package search

import (
	"errors"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/store"
)

// FieldType is a schema field's type.
type FieldType uint8

const (
	FieldText FieldType = iota
	FieldNumeric
	FieldTag
	FieldGeo
	FieldVector
	FieldGeoShape
)

var fieldTypeNames = map[FieldType]string{FieldText: "TEXT", FieldNumeric: "NUMERIC", FieldTag: "TAG", FieldGeo: "GEO", FieldVector: "VECTOR", FieldGeoShape: "GEOSHAPE"}

func (t FieldType) String() string { return fieldTypeNames[t] }

// Field is a schema field: Identifier is the hash field or JSON path,
// Name the attribute queries use.
type Field struct {
	Identifier    string
	Name          string
	Type          FieldType
	Weight        float64
	NoStem        bool
	Sortable      bool
	NoIndex       bool
	Separator     byte
	CaseSensitive bool
	IndexMissing  bool
	UNF           bool
	// WithSuffixTrie and IndexEmpty are kept for FT.INFO: the index
	// answers suffix queries and empty values without them.
	WithSuffixTrie bool
	IndexEmpty     bool
	// Phonetic indexes each word's Double Metaphone code (PHONETIC dm:xx).
	Phonetic bool
	// CoordSystem is a GEOSHAPE field's FLAT or SPHERICAL.
	CoordSystem string
	Vector      *VectorSpec
	path        *store.JSONPath
	pos         int
	// alias marks a field named with AS, and undefinedOrder a JSON TEXT
	// field whose path gives values in no defined order, which SLOP and
	// INORDER refuse.
	alias, undefinedOrder bool
}

// Index is an index definition. Args are the FT.CREATE arguments after the
// index name, which rebuild it.
type Index struct {
	Name      string
	JSON      bool
	Prefixes  []string
	Fields    []Field
	Stopwords map[string]bool
	Language  string
	Score     float64
	// SkipInitialScan leaves the keys that exist at FT.CREATE out until
	// they are written again.
	SkipInitialScan bool
	// NoOffsets and NoHighlight (NOOFFSETS, NOHL) refuse HIGHLIGHT and
	// SUMMARIZE.
	NoOffsets, NoHighlight bool
	// NoFreqs, NoFields and MaxTextFields are the other index options
	// FT.INFO lists.
	NoFreqs, NoFields, MaxTextFields bool
	// The rule's settings FT.INFO shows: FILTER, LANGUAGE_FIELD,
	// SCORE_FIELD, PAYLOAD_FIELD and INDEXALL.
	Filter, LanguageField, ScoreField, PayloadField string
	// The Has flags tell the settings given, empty as they may be.
	HasFilter, HasLanguageField, HasScoreField, HasPayloadField bool
	IndexAll                                                    bool
	// filterParsed is Filter parsed.
	filterParsed *Expr
	Args         []string
	cacheSet     *cacheSet
	syn          *synonyms
	// usage counts the commands that named the index and the dialects
	// its queries used, for FT.INFO; an altered index keeps them.
	usage *indexUsage
	// errs counts the documents that failed to index.
	errs *indexErrors
}

//nolint:staticcheck // RediSearch's reply texts
var (
	ErrIndexExists   = errors.New("Index already exists")
	ErrUnknownIndex  = errors.New("Unknown index name")
	ErrAliasExists   = errors.New("Alias already exists")
	ErrAliasMissing  = errors.New("Alias does not exist")
	ErrSchemaMissing = errors.New("Fields arguments are missing")
)

// DefaultStopwords are RediSearch's English stop words.
var DefaultStopwords = []string{"a", "is", "the", "an", "and", "are", "as", "at", "be", "but", "by", "for", "if", "in",
	"into", "it", "no", "not", "of", "on", "or", "such", "that", "their", "then", "there", "these", "they", "this", "to",
	"was", "will", "with"}

func stopwordSet(words []string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[strings.ToLower(w)] = true
	}
	return m
}

// ParseIndex reads an FT.CREATE definition: the arguments after the index
// name.
func ParseIndex(name string, args []string) (*Index, error) {
	idx := &Index{Name: name, Score: 1, Language: "english", Stopwords: stopwordSet(DefaultStopwords), Args: append([]string(nil), args...), cacheSet: &cacheSet{}, syn: &synonyms{}, usage: &indexUsage{}, errs: &indexErrors{}}
	i := 0
	for ; i < len(args); i++ {
		switch strings.ToUpper(args[i]) {
		case "ON":
			if i+1 >= len(args) {
				return nil, errors.New("ERR Invalid ON argument")
			}
			i++
			// The last ON counts, as in RediSearch.
			switch strings.ToUpper(args[i]) {
			case "HASH":
				idx.JSON = false
			case "JSON":
				idx.JSON = true
			}
		case "PREFIX":
			if i+1 >= len(args) {
				return nil, errors.New("ERR Bad arguments for PREFIX: Expected an argument, but none provided")
			}
			n64, ok := RArgInt(args[i+1])
			n := int(min(max(n64, -1), int64(len(args))))
			if !ok || n < 0 || i+2+n > len(args) {
				return nil, errors.New("ERR Bad arguments for PREFIX: Expected an argument, but none provided")
			}
			// A later PREFIX replaces an earlier one, as in RediSearch.
			idx.Prefixes = append([]string(nil), args[i+2:i+2+n]...)
			i += 1 + n
		case "STOPWORDS":
			if i+1 >= len(args) {
				return nil, errors.New("ERR Bad arguments for STOPWORDS: Expected an argument, but none provided")
			}
			n64, ok := RArgInt(args[i+1])
			n := int(min(max(n64, -1), int64(len(args))))
			if !ok || n < 0 || i+2+n > len(args) {
				return nil, errors.New("ERR Bad arguments for STOPWORDS: Expected an argument, but none provided")
			}
			idx.Stopwords = stopwordSet(args[i+2 : i+2+n])
			i += 1 + n
		case "LANGUAGE":
			if i+1 < len(args) {
				i++
				idx.Language = strings.ToLower(args[i])
			}
		case "SCORE":
			if i+1 < len(args) {
				i++
				if s, ok := FastFloatPrefix(args[i]); ok {
					idx.Score = s
				}
			}
		case "FILTER", "LANGUAGE_FIELD", "SCORE_FIELD", "PAYLOAD_FIELD", "INDEXALL":
			if i+1 < len(args) {
				v := args[i+1]
				switch strings.ToUpper(args[i]) {
				case "FILTER":
					idx.Filter, idx.HasFilter = v, true
				case "LANGUAGE_FIELD":
					idx.LanguageField, idx.HasLanguageField = v, true
				case "SCORE_FIELD":
					idx.ScoreField, idx.HasScoreField = v, true
				case "PAYLOAD_FIELD":
					idx.PayloadField, idx.HasPayloadField = v, true
				case "INDEXALL":
					idx.IndexAll = strings.EqualFold(v, "enable")
				}
			}
			i++
		case "TEMPORARY":
			i++
		case "SKIPINITIALSCAN":
			idx.SkipInitialScan = true
		case "NOOFFSETS":
			idx.NoOffsets = true
		case "NOHL":
			idx.NoHighlight = true
		case "MAXTEXTFIELDS":
			idx.MaxTextFields = true
		case "NOFIELDS":
			idx.NoFields = true
		case "NOFREQS":
			idx.NoFreqs = true
		case "SCHEMA":
			fields, err := parseSchema(args[i+1:], idx.JSON)
			if err != nil {
				return nil, err
			}
			idx.markOrder(fields, false)
			idx.Fields = fields
			i = len(args)
		}
	}
	if len(idx.Fields) == 0 {
		return nil, ErrSchemaMissing
	}
	if len(idx.Prefixes) == 0 {
		idx.Prefixes = []string{""}
	}
	if idx.HasFilter {
		// FT.CREATE has refused a FILTER that does not parse.
		if expr, err := ParseExpr(idx.Filter); err == nil {
			idx.filterParsed = expr
		}
	}
	return idx, nil
}

func parseSchema(args []string, json bool) ([]Field, error) {
	// The words are RediSearch's (parseFieldSpec): each type takes its own
	// options in any order, then SORTABLE [UNF] and NOINDEX; a word that
	// is neither starts the next field.
	is := func(i int, word string) bool { return i < len(args) && strings.EqualFold(CString(args[i]), word) }
	var fields []Field
	for i := 0; i < len(args); {
		f := Field{Identifier: args[i], Name: args[i], Weight: 1, Separator: ','}
		if json {
			// A JSON tag is one value unless SEPARATOR splits it.
			f.Separator = 0
		}
		i++
		if is(i, "AS") {
			if i+1 >= len(args) {
				return nil, errors.New("AS requires an argument") //nolint:staticcheck // RediSearch's reply text
			}
			f.Name, f.alias = args[i+1], true
			i += 2
		}
		if i >= len(args) {
			return nil, errors.New("Field `" + f.Name + "` does not have a type") //nolint:staticcheck // RediSearch's reply text
		}
		vector := false
		switch {
		case is(i, "TEXT"):
			f.Type = FieldText
			for i++; i < len(args); {
				switch {
				case is(i, "NOSTEM"):
					f.NoStem = true
				case is(i, "WEIGHT"):
					if i+1 < len(args) {
						if w, ok := RedisString2d(args[i+1]); ok {
							f.Weight = w
						}
					}
					i++
				case is(i, "PHONETIC"):
					if i+1 >= len(args) {
						return nil, CodedError("SEARCH_PARSE_ARGS ", "PHONETIC requires an argument")
					}
					switch CString(args[i+1]) {
					case "dm:en", "dm:fr", "dm:pt", "dm:es":
					default:
						return nil, errors.New("Matcher Format: <2 chars algorithm>:<2 chars language>. Support algorithms: double metaphone (dm). Supported languages: English (en), French (fr), Portuguese (pt) and Spanish (es)") //nolint:staticcheck // RediSearch's reply text
					}
					f.Phonetic = true
					i++
				case is(i, "WITHSUFFIXTRIE"):
					f.WithSuffixTrie = true
				case is(i, "INDEXEMPTY"):
					f.IndexEmpty = true
				case is(i, "INDEXMISSING"):
					f.IndexMissing = true
				default:
					goto options
				}
				i++
			}
		case is(i, "TAG"):
			f.Type = FieldTag
			for i++; i < len(args); {
				switch {
				case is(i, "SEPARATOR"):
					if i+1 < len(args) && args[i+1] != "" {
						f.Separator = args[i+1][0]
					}
					i++
				case is(i, "CASESENSITIVE"):
					f.CaseSensitive = true
				case is(i, "WITHSUFFIXTRIE"):
					f.WithSuffixTrie = true
				case is(i, "INDEXEMPTY"):
					f.IndexEmpty = true
				case is(i, "INDEXMISSING"):
					f.IndexMissing = true
				default:
					goto options
				}
				i++
			}
		case is(i, "GEOSHAPE"):
			f.Type = FieldGeoShape
			f.CoordSystem = "SPHERICAL"
			i++
			if is(i, "FLAT") || is(i, "SPHERICAL") {
				f.CoordSystem = strings.ToUpper(args[i])
				i++
			}
			if is(i, "INDEXMISSING") {
				f.IndexMissing = true
				i++
			}
		case is(i, "VECTOR"):
			f.Type = FieldVector
			spec, next, err := parseVectorSpec(args, i+1)
			if err != nil {
				return nil, err
			}
			f.Vector = spec
			i = next
			if is(i, "INDEXMISSING") {
				f.IndexMissing = true
				i++
			}
			// A vector field takes no SORTABLE or NOINDEX.
			vector = true
		case is(i, "NUMERIC"), is(i, "GEO"):
			f.Type = FieldNumeric
			if is(i, "GEO") {
				f.Type = FieldGeo
			}
			i++
			if is(i, "INDEXMISSING") {
				f.IndexMissing = true
				i++
			}
		default:
			return nil, errors.New("Invalid field type for field `" + f.Name + "`") //nolint:staticcheck // RediSearch's reply text
		}
	options:
		for !vector && i < len(args) {
			switch {
			case is(i, "SORTABLE"):
				f.Sortable = true
				if is(i+1, "UNF") {
					f.UNF = true
					i++
				}
			case is(i, "NOINDEX"):
				f.NoIndex = true
			default:
				break options
			}
			i++
		}
		if f.Sortable && json {
			// A SORTABLE JSON field is always UNF.
			f.UNF = true
		}
		for _, g := range fields {
			if g.Name == f.Name {
				return nil, errors.New("Duplicate field in schema - " + f.Name) //nolint:staticcheck // RediSearch's reply text
			}
		}
		f.pos = len(fields)
		if json {
			p, err := store.ParseJSONPath(f.Identifier)
			if err != nil {
				return nil, errors.New("ERR Invalid JSONPath `" + f.Identifier + "`")
			}
			f.path = p
		}
		fields = append(fields, f)
	}
	return fields, nil
}

// Alter returns idx with the fields of an FT.ALTER ... SCHEMA ADD, which
// replaces it: queries that hold the old definition keep it. Unless skip,
// the documents are indexed again; with SKIPINITIALSCAN those indexed
// before keep their old fields until their keys are written.
func (idx *Index) Alter(args []string, skip bool) (*Index, error) {
	added, err := parseSchema(args, idx.JSON)
	if err != nil {
		return nil, err
	}
	out := *idx
	aliased := false
	for k := range idx.Fields {
		aliased = aliased || idx.Fields[k].alias
	}
	out.markOrder(added, aliased)
	out.Fields = append([]Field(nil), idx.Fields...)
	for _, f := range added {
		for _, g := range out.Fields {
			if g.Name == f.Name || g.Identifier == f.Identifier {
				return nil, errors.New("Duplicate field in schema - " + f.Name) //nolint:staticcheck // RediSearch's reply text
			}
		}
		f.pos = len(out.Fields)
		out.Fields = append(out.Fields, f)
	}
	out.Args = append(append([]string(nil), idx.Args...), args...)
	if !hasSchema(idx.Args) {
		out.Args = append(append(append([]string(nil), idx.Args...), "SCHEMA"), args...)
	}
	if !skip {
		out.cacheSet.rebuildAll()
	}
	return &out, nil
}

// markOrder flags the JSON TEXT fields whose path may give several values
// in no defined order (a wildcard, slice, union, filter or descent), as
// RediSearch does from the first field named with AS on, in an index that
// keeps term offsets.
func (idx *Index) markOrder(fields []Field, aliased bool) {
	for k := range fields {
		f := &fields[k]
		aliased = aliased || f.alias
		if idx.JSON && f.Type == FieldText && aliased && !idx.NoOffsets && (f.path == nil || !f.path.Static()) {
			f.undefinedOrder = true
		}
	}
}

func hasSchema(args []string) bool {
	for _, a := range args {
		if strings.EqualFold(a, "SCHEMA") {
			return true
		}
	}
	return false
}

// WithAddFields returns idx with the rule fields FT.ADD writes documents
// with (__score, __language, __payload) set where the rule names none, as
// RediSearch patches its rule when FT.ADD first writes one; nil when
// nothing changes. The patch is kept in Args, so snapshots and replicas
// recreate it; the documents indexed before keep their values until
// written again.
func (idx *Index) WithAddFields(score, language, payload bool) *Index {
	score = score && !idx.HasScoreField
	language = language && !idx.HasLanguageField
	payload = payload && !idx.HasPayloadField
	if !score && !language && !payload {
		return nil
	}
	out := *idx
	var rule []string
	if language {
		out.LanguageField, out.HasLanguageField = "__language", true
		rule = append(rule, "LANGUAGE_FIELD", "__language")
	}
	if score {
		out.ScoreField, out.HasScoreField = "__score", true
		rule = append(rule, "SCORE_FIELD", "__score")
	}
	if payload {
		out.PayloadField, out.HasPayloadField = "__payload", true
		rule = append(rule, "PAYLOAD_FIELD", "__payload")
	}
	at := len(idx.Args)
	for i, a := range idx.Args {
		if strings.EqualFold(a, "SCHEMA") {
			at = i
			break
		}
	}
	out.Args = append(append(append([]string(nil), idx.Args[:at]...), rule...), idx.Args[at:]...)
	return &out
}

// Replace swaps an index for its altered definition.
func (m *IndexManager) Replace(idx *Index) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.indexes[idx.Name]; ok {
		m.indexes[idx.Name] = idx
	}
}

// Field returns the schema field a query names, by attribute or
// identifier.
func (idx *Index) Field(name string) *Field {
	for i := range idx.Fields {
		if idx.Fields[i].Name == name {
			return &idx.Fields[i]
		}
	}
	for i := range idx.Fields {
		if idx.Fields[i].Identifier == name {
			return &idx.Fields[i]
		}
	}
	return nil
}

// Covers reports whether key falls under the index's prefixes.
func (idx *Index) Covers(key string) bool {
	for _, p := range idx.Prefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// IndexManager holds the indexes and aliases of a server.
type IndexManager struct {
	mu      sync.RWMutex
	indexes map[string]*Index
	aliases map[string]string
	// byIndex lists each index's aliases in RediSearch's order: added at
	// the end, removed by moving the last one into the gap.
	byIndex map[string][]string
	count   atomic.Int32

	cursorOnce sync.Once
	cursors    *cursorList

	dicts map[string]map[string]bool
}

// Any reports whether there is an index.
func (m *IndexManager) Any() bool { return m.count.Load() > 0 }

// All returns the indexes; it is cheap when there are none.
func (m *IndexManager) All() []*Index {
	if m.count.Load() == 0 {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Index, 0, len(m.indexes))
	for _, idx := range m.indexes {
		out = append(out, idx)
	}
	return out
}

func NewIndexManager() *IndexManager {
	return &IndexManager{indexes: make(map[string]*Index), aliases: make(map[string]string), byIndex: make(map[string][]string)}
}

var defaultManager = NewIndexManager()

// GetIndexManager returns the process-wide manager, for routers without
// their own.
func GetIndexManager() *IndexManager { return defaultManager }

// Create adds an index.
func (m *IndexManager) Create(idx *Index) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.indexes[idx.Name]; ok {
		return ErrIndexExists
	}
	m.indexes[idx.Name] = idx
	m.count.Store(int32(len(m.indexes)))
	return nil
}

// Drop removes an index and its aliases.
func (m *IndexManager) Drop(name string) (*Index, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx, ok := m.indexes[m.resolve(name)]
	if !ok {
		return nil, false
	}
	delete(m.indexes, idx.Name)
	m.count.Store(int32(len(m.indexes)))
	for _, a := range m.byIndex[idx.Name] {
		delete(m.aliases, a)
	}
	delete(m.byIndex, idx.Name)
	return idx, true
}

// unlinkAliasLocked takes alias off its index's list as RediSearch's
// array_del_fast does: the last alias moves into its place.
func (m *IndexManager) unlinkAliasLocked(alias string) {
	index, ok := m.aliases[alias]
	if !ok {
		return
	}
	list := m.byIndex[index]
	for i, a := range list {
		if a == alias {
			last := len(list) - 1
			list[i] = list[last]
			list = list[:last]
			break
		}
	}
	if len(list) == 0 {
		delete(m.byIndex, index)
	} else {
		m.byIndex[index] = list
	}
	delete(m.aliases, alias)
}

// Aliases returns the aliases of an index (by name or alias) in
// RediSearch's order, for FT.ALIASLIST.
func (m *IndexManager) Aliases(index string) ([]string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.indexes[index]; !ok {
		return nil, false
	}
	return append([]string(nil), m.byIndex[index]...), true
}

func (m *IndexManager) resolve(name string) string {
	if target, ok := m.aliases[name]; ok {
		return target
	}
	return name
}

// HasAlias reports whether an alias exists.
func (m *IndexManager) HasAlias(alias string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.aliases[alias]
	return ok
}

// Exists reports whether an index has the name, aliases aside.
func (m *IndexManager) Exists(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.indexes[name]
	return ok
}

// Get returns an index by name or alias, counting an administrative use
// of it: RediSearch 8.12 counts each command that opens an index, queries
// (GetForQuery) apart from the rest.
func (m *IndexManager) Get(name string) (*Index, bool) {
	idx, ok := m.Peek(name)
	if ok && idx.usage != nil {
		idx.usage.admin.Add(1)
	}
	return idx, ok
}

// GetForQuery is Get for a query (FT.SEARCH, FT.AGGREGATE, FT.PROFILE,
// FT.SPELLCHECK, FT.HYBRID), which counts as one of the index's uses.
func (m *IndexManager) GetForQuery(name string) (*Index, bool) {
	idx, ok := m.Peek(name)
	if ok {
		idx.CountQuery()
	}
	return idx, ok
}

// Peek is Get without counting a use.
func (m *IndexManager) Peek(name string) (*Index, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	idx, ok := m.indexes[m.resolve(name)]
	return idx, ok
}

// CountQuery counts a query on the index, as a cursor's read does.
func (idx *Index) CountQuery() {
	if idx.usage != nil {
		idx.usage.uses.Add(1)
	}
}

// List returns the index names, sorted.
func (m *IndexManager) List() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.indexes))
	for n := range m.indexes {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// AddAlias points alias at index; update allows moving an existing alias.
func (m *IndexManager) AddAlias(alias, index string, update bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.indexes[index]; !ok {
		return ErrUnknownIndex
	}
	if _, ok := m.indexes[alias]; ok {
		// RediSearch resolves the name to the index first: adding it
		// as an alias conflicts, and updating finds no such alias on it.
		if update {
			return CodedError("SEARCH_INDEX_NOT_FOUND ", "Alias does not belong to provided spec")
		}
		return CodedError("SEARCH_ALIAS_CONFLICT ", "Alias conflicts with an existing index name")
	}
	if _, ok := m.aliases[alias]; ok && !update {
		return ErrAliasExists
	}
	m.unlinkAliasLocked(alias)
	m.aliases[alias] = index
	m.byIndex[index] = append(m.byIndex[index], alias)
	return nil
}

func (m *IndexManager) DelAlias(alias string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.aliases[alias]; !ok {
		return ErrAliasMissing
	}
	m.unlinkAliasLocked(alias)
	return nil
}

// Commands returns the FT.CREATE and FT.ALIASADD commands that rebuild the
// indexes, for snapshots, the AOF and replicas.
func (m *IndexManager) Commands() [][]string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out [][]string
	for _, n := range sortedKeys(m.indexes) {
		out = append(out, append([]string{"FT.CREATE", n}, m.indexes[n].Args...))
		terms, groups := m.indexes[n].Synonyms()
		for i, t := range terms {
			for _, g := range groups[i] {
				out = append(out, []string{"FT.SYNUPDATE", n, g, "SKIPINITIALSCAN", t})
			}
		}
	}
	for _, n := range sortedKeys(m.byIndex) {
		for _, a := range m.byIndex[n] {
			out = append(out, []string{"FT.ALIASADD", a, n})
		}
	}
	return append(out, m.dictCommandsLocked()...)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Reset drops every index and alias, as FLUSHALL leaves them in Redis; it
// is for replicas that load a full copy.
func (m *IndexManager) Reset() {
	m.mu.Lock()
	m.indexes = make(map[string]*Index)
	m.aliases = make(map[string]string)
	m.byIndex = make(map[string][]string)
	m.dicts = nil
	m.count.Store(0)
	m.mu.Unlock()
}
