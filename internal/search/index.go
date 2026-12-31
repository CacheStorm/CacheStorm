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
	// bit stands for a TEXT field in a mask of fields; other types have none.
	bit uint64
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
	ErrIndexExists   = CodedError("SEARCH_INDEX_EXISTS ", "Index already exists")
	ErrUnknownIndex  = errors.New("Unknown index name")
	ErrAliasExists   = CodedError("SEARCH_INDEX_EXISTS ", "Alias already exists")
	ErrAliasMissing  = errors.New("Alias does not exist")
	ErrSchemaMissing = CodedError("SEARCH_PARSE_ARGS ", "Fields arguments are missing")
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

// Alter returns idx with the fields of an FT.ALTER ... SCHEMA ADD, which
// replaces it: queries that hold the old definition keep it. Unless skip,
// the documents are indexed again; with SKIPINITIALSCAN those indexed
// before keep their old fields until their keys are written.
func (idx *Index) Alter(args []string, skip bool) (*Index, error) {
	added, err := idx.parseFields(NewArguments(args), true)
	if err != nil {
		return nil, err
	}
	out := *idx
	aliased := false
	for k := range idx.Fields {
		aliased = aliased || idx.Fields[k].alias
	}
	out.markOrder(added, aliased)
	out.Fields = append(append([]Field(nil), idx.Fields...), added...)
	out.Args = append(append([]string(nil), idx.Args...), args...)
	if !hasSchema(idx.Args) {
		out.Args = append(append(append([]string(nil), idx.Args...), "SCHEMA"), args...)
	}
	out.cacheSet.latest.Store(&out)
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
	out.cacheSet.latest.Store(&out)
	return &out
}

// Replace swaps an index for its altered definition.
func (m *IndexManager) Replace(idx *Index) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.indexes[idx.Name]; ok {
		m.indexes[idx.Name] = idx
		m.publish()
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
	// all lists the indexes for All, a new list for each change.
	all atomic.Pointer[[]*Index]

	cursorOnce sync.Once
	cursors    *cursorList

	dicts map[string]map[string]bool
}

// Any reports whether there is an index.
func (m *IndexManager) Any() bool { return len(m.All()) > 0 }

// All returns the indexes in the order of their names. The caller must not
// change the list.
func (m *IndexManager) All() []*Index {
	if all := m.all.Load(); all != nil {
		return *all
	}
	return nil
}

// publish makes All return what indexes holds. The caller holds mu.
func (m *IndexManager) publish() {
	all := make([]*Index, 0, len(m.indexes))
	for _, name := range sortedKeys(m.indexes) {
		all = append(all, m.indexes[name])
	}
	m.all.Store(&all)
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
	m.publish()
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
	m.publish()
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
	m.publish()
	m.mu.Unlock()
}
