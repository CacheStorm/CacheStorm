package search

import (
	"fmt"
	"math"
	"strings"

	"github.com/cachestorm/cachestorm/internal/snowball"
	"github.com/cachestorm/cachestorm/internal/store"
)

const (
	maxFields     = 1024
	maxTextFields = 128
	// narrowTextFields is how many TEXT fields an index has room for unless it
	// was created with more of them, or with MAXTEXTFIELDS.
	narrowTextFields = 32
)

// What is wrong with an argument.
const (
	argMissing = "Expected an argument, but none provided"
	argType    = "Could not convert argument to expected type"
	argBounds  = "Value is outside acceptable bounds"
	argUnknown = "Unknown argument"
)

func parseArgsError(format string, args ...any) error {
	return CodedError("SEARCH_PARSE_ARGS ", fmt.Sprintf(format, args...))
}

// definition reads the arguments of FT.CREATE and FT.ALTER.
type definition struct {
	args []string
	at   int
}

func (d *definition) left() int { return len(d.args) - d.at }

// next takes an argument; there must be one.
func (d *definition) next() string {
	d.at++
	return d.args[d.at-1]
}

// accept takes the next argument if it is the word.
func (d *definition) accept(word string) bool {
	if d.left() == 0 || !strings.EqualFold(CString(d.args[d.at]), word) {
		return false
	}
	d.at++
	return true
}

// integer takes a whole number of at least low.
func (d *definition) integer(low int64) (n int64, wrong string) {
	if d.left() == 0 {
		return 0, argMissing
	}
	n, ok := RArgInt(d.args[d.at])
	switch {
	case !ok:
		return 0, argType
	case n < low:
		return 0, argBounds
	}
	d.at++
	return n, ""
}

// list takes a count and as many arguments.
func (d *definition) list() ([]string, string) {
	n, wrong := d.integer(0)
	if wrong != "" {
		return nil, wrong
	}
	if n > int64(d.left()) {
		return nil, argMissing
	}
	d.at += int(n)
	return append([]string(nil), d.args[d.at-int(n):d.at]...), ""
}

// ParseIndex reads an FT.CREATE definition: the arguments after the index
// name. The options come in any order, and the last of a kind counts.
func ParseIndex(name string, args []string) (*Index, error) {
	idx := &Index{Name: name, Score: 1, Language: "english", Stopwords: stopwordSet(DefaultStopwords), Args: append([]string(nil), args...),
		cacheSet: &cacheSet{}, syn: &synonyms{}, usage: &indexUsage{}, errs: &indexErrors{}}
	texts := map[string]*string{}
	for _, word := range []string{"ON", "SCORE", "LANGUAGE", "INDEXALL", "FILTER", "LANGUAGE_FIELD", "SCORE_FIELD", "PAYLOAD_FIELD"} {
		texts[word] = nil
	}
	flags := map[string]*bool{"NOOFFSETS": &idx.NoOffsets, "NOHL": &idx.NoHighlight, "NOFIELDS": &idx.NoFields, "NOFREQS": &idx.NoFreqs,
		"MAXTEXTFIELDS": &idx.MaxTextFields, "SKIPINITIALSCAN": &idx.SkipInitialScan, "ASYNC": new(bool), "NOSCOREIDX": new(bool)}

	d := &definition{args: args}
options:
	for d.left() > 0 {
		word := strings.ToUpper(CString(d.args[d.at]))
		if flag := flags[word]; flag != nil {
			*flag = true
			d.at++
			continue
		}
		_, text := texts[word]
		wrong := ""
		switch {
		case text:
			if d.at++; d.left() == 0 {
				wrong = argMissing
				break
			}
			value := CString(d.next())
			texts[word] = &value
		case word == "PREFIX":
			d.at++
			idx.Prefixes, wrong = d.list()
		case word == "STOPWORDS":
			d.at++
			var words []string
			words, wrong = d.list()
			idx.Stopwords = stopwordSet(words)
		case word == "TEMPORARY":
			d.at++
			_, wrong = d.integer(math.MinInt64)
		default:
			break options
		}
		if wrong != "" {
			return nil, parseArgsError("Bad arguments for %s: %s", word, wrong)
		}
	}
	if err := idx.setOptions(texts); err != nil {
		return nil, err
	}
	if !d.accept("SCHEMA") {
		if d.left() > 0 {
			return nil, CodedError("SEARCH_ARG_UNRECOGNIZED ", "Unknown argument `"+CString(d.next())+"`")
		}
		return nil, parseArgsError("No schema found")
	}
	fields, err := idx.parseFields(d, false)
	if err != nil {
		return nil, err
	}
	idx.markOrder(fields, false)
	idx.Fields = fields
	return idx, nil
}

// setOptions checks and sets the options of one value each.
func (idx *Index) setOptions(texts map[string]*string) error {
	addArgs := func(msg string) error { return CodedError("SEARCH_ADD_ARGS ", msg) }
	if idx.MaxTextFields && idx.NoFields {
		return CodedError("SEARCH_QUERY_BAD ", "MAXTEXTFIELDS cannot be used with NOFIELDS")
	}
	if on := texts["ON"]; on != nil {
		idx.JSON = strings.EqualFold(*on, "JSON")
		if !idx.JSON && !strings.EqualFold(*on, "HASH") {
			return addArgs("Invalid rule type: " + *on)
		}
	}
	if score := texts["SCORE"]; score != nil {
		n, ok := FastFloatPrefix(*score)
		if !ok || !(n >= 0 && n <= 1) {
			return addArgs("Invalid score")
		}
		idx.Score = n
	}
	if language := texts["LANGUAGE"]; language != nil {
		idx.Language = strings.ToLower(*language)
		if idx.Language != "chinese" && !snowball.Has(idx.Language) {
			return addArgs("Invalid language")
		}
	}
	if filter := texts["FILTER"]; filter != nil {
		expr, err := ParseExpr(*filter)
		if err != nil {
			return err
		}
		idx.Filter, idx.HasFilter, idx.filterParsed = *filter, true, expr
	}
	for word, field := range map[string]struct {
		name *string
		has  *bool
	}{
		"LANGUAGE_FIELD": {&idx.LanguageField, &idx.HasLanguageField},
		"SCORE_FIELD":    {&idx.ScoreField, &idx.HasScoreField},
		"PAYLOAD_FIELD":  {&idx.PayloadField, &idx.HasPayloadField},
	} {
		if v := texts[word]; v != nil {
			*field.name, *field.has = *v, true
		}
	}
	if len(idx.Prefixes) == 0 {
		idx.Prefixes = []string{""}
	}
	if all := texts["INDEXALL"]; all != nil {
		idx.IndexAll = strings.EqualFold(*all, "ENABLE")
		if !idx.IndexAll && !strings.EqualFold(*all, "DISABLE") {
			return addArgs("Invalid argument for `INDEXALL`, use ENABLE/DISABLE")
		}
	}
	return nil
}

// parseFields reads the fields that follow in the schema, to add to those of
// the index: altered tells an index that exists from a new one, which makes
// room for its TEXT fields.
func (idx *Index) parseFields(d *definition, altered bool) ([]Field, error) {
	if d.left() == 0 {
		return nil, ErrSchemaMissing
	}
	names := map[string]bool{}
	texts, aliased := 0, false
	count := func(f *Field) {
		names[f.Name] = true
		aliased = aliased || f.alias
		if f.Type == FieldText && !f.NoIndex {
			texts++
		}
	}
	for i := range idx.Fields {
		count(&idx.Fields[i])
	}
	wide := !altered || idx.MaxTextFields || texts > narrowTextFields && !idx.NoFields
	var fields []Field
	for d.left() > 0 {
		if len(names) >= maxFields {
			return nil, CodedError("SEARCH_LIMIT_OVER ", fmt.Sprintf("Schema is limited to %d fields", maxFields))
		}
		f := Field{Weight: 1, pos: len(idx.Fields) + len(fields)}
		f.Identifier = d.next()
		f.Name = f.Identifier
		if d.accept("AS") {
			if d.left() == 0 {
				return nil, parseArgsError("AS requires an argument")
			}
			f.Name, f.alias = d.next(), true
		}
		if strings.Contains(f.Identifier+f.Name, "\x00") {
			return nil, CodedError("SEARCH_QUERY_BAD ", "Field name cannot contain null bytes")
		}
		if names[f.Name] {
			return nil, CodedError("SEARCH_QUERY_BAD ", "Duplicate field in schema - "+f.Name)
		}
		if err := f.parse(d, idx); err != nil {
			return nil, err
		}
		count(&f)
		if f.Type == FieldText && !f.NoIndex {
			if texts > maxTextFields {
				return nil, CodedError("SEARCH_LIMIT_OVER ", fmt.Sprintf("Schema is limited to %d TEXT fields", maxTextFields))
			}
			if texts > narrowTextFields && !wide {
				return nil, CodedError("SEARCH_LIMIT_OVER ", "Cannot add more fields. Declare index with wide fields to allow adding unlimited fields")
			}
		}
		// Which of a document's texts comes first depends on the path, once
		// there are aliases.
		if f.Type == FieldText && !f.NoIndex && aliased && !idx.NoOffsets {
			if err := idx.checkPath(&f); err != nil {
				return nil, err
			}
		}
		if idx.JSON {
			path, err := store.ParseJSONPath(f.Identifier)
			if err != nil {
				// The field is in no document.
				path = &store.JSONPath{Projection: true}
			}
			f.path = path
		}
		fields = append(fields, f)
	}
	return fields, nil
}

// checkPath fails when the index is of JSON documents and the field's
// identifier is not a JSONPath.
func (idx *Index) checkPath(f *Field) error {
	if !idx.JSON {
		return nil
	}
	if _, err := store.ParseJSONPath(f.Identifier); err == nil && !store.JSONPathLegacy(f.Identifier) {
		return nil
	}
	return CodedError("SEARCH_PATH_BAD ", "Invalid JSONPath '"+f.Identifier+"' in attribute '"+f.Name+"' in index '"+idx.Name+"'")
}

// parse reads a field's type and options: those of the type in any order, then
// SORTABLE and NOINDEX.
func (f *Field) parse(d *definition, idx *Index) error {
	if d.left() == 0 {
		return parseArgsError("Field `%s` does not have a type", f.Name)
	}
	f.Separator = ','
	if idx.JSON {
		// A JSON tag is one value unless SEPARATOR splits it.
		f.Separator = 0
	}
	flags := map[string]*bool{"INDEXMISSING": &f.IndexMissing}
	once := true
	switch {
	case d.accept("TEXT"):
		f.Type, once = FieldText, false
		flags["NOSTEM"], flags["WITHSUFFIXTRIE"], flags["INDEXEMPTY"] = &f.NoStem, &f.WithSuffixTrie, &f.IndexEmpty
	case d.accept("TAG"):
		f.Type, once = FieldTag, false
		flags["CASESENSITIVE"], flags["WITHSUFFIXTRIE"], flags["INDEXEMPTY"] = &f.CaseSensitive, &f.WithSuffixTrie, &f.IndexEmpty
	case d.accept("NUMERIC"):
		f.Type = FieldNumeric
	case d.accept("GEO"):
		f.Type = FieldGeo
	case d.accept("GEOSHAPE"):
		f.Type, f.CoordSystem = FieldGeoShape, "SPHERICAL"
		if d.accept("FLAT") {
			f.CoordSystem = "FLAT"
		} else {
			d.accept("SPHERICAL")
		}
	case d.accept("VECTOR"):
		f.Type = FieldVector
		if err := idx.checkPath(f); err != nil {
			return err
		}
		spec, err := parseVectorSpec(d)
		if err != nil {
			return err
		}
		f.Vector = spec
		f.IndexMissing = d.accept("INDEXMISSING")
		return nil
	default:
		return parseArgsError("Invalid field type for field `%s`", f.Name)
	}
	for {
		known, err := f.option(d)
		for word, flag := range flags {
			if !known && d.accept(word) {
				*flag, known = true, true
			}
		}
		if err != nil {
			return err
		}
		if !known || once {
			break
		}
	}
	for {
		if d.accept("SORTABLE") {
			f.Sortable = true
			f.UNF = d.accept("UNF") || f.UNF
		} else if d.accept("NOINDEX") {
			f.NoIndex = true
		} else {
			break
		}
	}
	// A SORTABLE JSON field is always UNF.
	f.UNF = f.UNF || f.Sortable && idx.JSON
	if f.NoIndex && f.IndexMissing {
		return parseArgsError("'Field cannot be defined with both `NOINDEX` and `INDEXMISSING` `%s` '", f.Name)
	}
	return nil
}

// option reads an option of a TEXT or TAG field that has a value, if one is
// next.
func (f *Field) option(d *definition) (bool, error) {
	switch {
	case f.Type == FieldText && d.accept("WEIGHT"):
		if d.left() == 0 {
			return true, parseArgsError("Bad arguments for weight: %s", argType)
		}
		weight, ok := RedisString2d(d.next())
		if !ok {
			return true, parseArgsError("Bad arguments for weight: %s", argType)
		}
		f.Weight = weight
	case f.Type == FieldText && d.accept("PHONETIC"):
		if d.left() == 0 {
			return true, parseArgsError("PHONETIC requires an argument")
		}
		switch CString(d.next()) {
		case "dm:en", "dm:fr", "dm:pt", "dm:es":
			f.Phonetic = true
		default:
			return true, CodedError("SEARCH_QUERY_BAD ", "Matcher Format: <2 chars algorithm>:<2 chars language>. Support algorithms: double metaphone (dm). Supported languages: English (en), French (fr), Portuguese (pt) and Spanish (es)")
		}
	case f.Type == FieldTag && d.accept("SEPARATOR"):
		if d.left() == 0 {
			return true, parseArgsError("SEPARATOR requires an argument")
		}
		separator := d.next()
		if len(separator) != 1 {
			// The placeholder is Redis' own.
			return true, CodedError("SEARCH_PARSE_ARGS ", "Tag separator must be a single character. Got `%s`"+CString(separator))
		}
		f.Separator = separator[0]
	default:
		return false, nil
	}
	return true, nil
}

// The parameters of the vector algorithms besides TYPE, DIM and
// DISTANCE_METRIC: the least whole number each takes, or anyNumber or oneOf.
const (
	anyNumber = -1
	oneOf     = -2
)

var vectorAlgorithms = map[string]map[string]int64{
	"FLAT": {"INITIAL_CAP": 0, "BLOCK_SIZE": 1},
	"HNSW": {"INITIAL_CAP": 0, "M": 1, "EF_CONSTRUCTION": 1, "EF_RUNTIME": 1, "EPSILON": anyNumber},
	"SVS-VAMANA": {"GRAPH_MAX_DEGREE": 1, "CONSTRUCTION_WINDOW_SIZE": 1, "SEARCH_WINDOW_SIZE": 1, "EPSILON": anyNumber,
		"COMPRESSION": oneOf, "TRAINING_THRESHOLD": 1, "REDUCE": 1},
}

var vectorCompressions = []string{"LVQ8", "LVQ4", "LVQ4x4", "LVQ4x8", "LeanVec4x8", "LeanVec8x8"}

// minTraining is the fewest vectors a compression can be trained on.
const minTraining = 1024

// parseVectorSpec reads a VECTOR field's algorithm, the count of its
// parameters' arguments, and those.
func parseVectorSpec(d *definition) (*VectorSpec, error) {
	const about = "Bad arguments for vector similarity "
	if d.left() == 0 {
		return nil, parseArgsError(about+"algorithm: %s", argMissing)
	}
	spec := &VectorSpec{Algorithm: strings.ToUpper(d.next())}
	params := vectorAlgorithms[spec.Algorithm]
	if params == nil {
		return nil, parseArgsError(about+"algorithm: %s", argUnknown)
	}
	n, wrong := d.integer(0)
	left := int64(d.left())
	switch {
	case wrong != "":
		return nil, parseArgsError(about+"number of parameters: %s", wrong)
	case n > left && spec.Algorithm == "HNSW":
		return nil, parseArgsError("Bad arguments for vector similarity: not enough arguments")
	case n%2 != 0:
		return nil, parseArgsError("Bad number of arguments for vector similarity index: got %d but expected even number as algorithm parameters (should be submitted as named arguments)", n)
	}
	given := map[string]string{}
	for end := d.at + int(min(n, left)); d.at < end; {
		written := CString(d.next())
		name := strings.ToUpper(written)
		least, known := params[name]
		switch {
		case name == "TYPE", name == "DIM", name == "DISTANCE_METRIC", known:
		case name == "RERANK" && spec.Algorithm == "HNSW":
			return nil, CodedError("SEARCH_QUERY_BAD ", "RERANK is only supported for disk-based vector indexes")
		default:
			return nil, parseArgsError("Bad arguments for algorithm %s: %s", spec.Algorithm, written)
		}
		if d.at == end {
			return nil, parseArgsError(about+"%s index `%s`: %s", spec.Algorithm, name, argMissing)
		}
		wrong := ""
		value := CString(d.args[d.at])
		switch name {
		case "TYPE":
			if spec.Type = strings.ToUpper(d.args[d.at]); vectorTypeSizes[spec.Type] == 0 {
				wrong = argUnknown
			} else if spec.Algorithm == "SVS-VAMANA" && spec.Type != "FLOAT16" && spec.Type != "FLOAT32" {
				return nil, parseArgsError("Not supported data type is given. Expected: FLOAT16, FLOAT32")
			}
			d.at++
		case "DIM":
			var dim int64
			if dim, wrong = d.integer(1); wrong == "" && dim > math.MaxInt32 {
				wrong = argBounds
			}
			spec.Dim = int(min(dim, math.MaxInt32))
		case "DISTANCE_METRIC":
			if spec.Metric = strings.ToUpper(value); spec.Metric != "L2" && spec.Metric != "IP" && spec.Metric != "COSINE" {
				wrong = argUnknown
			}
			d.at++
		default:
			wrong = d.vectorParam(least)
			given[name] = value
			if n, ok := RArgInt(value); wrong == "" && name == "TRAINING_THRESHOLD" && ok && n < minTraining {
				return nil, parseArgsError("Invalid TRAINING_THRESHOLD: cannot be lower than DEFAULT_BLOCK_SIZE (%d)", minTraining)
			}
			spec.Params = append(spec.Params, [2]string{name, d.args[d.at-1]})
		}
		if wrong != "" {
			return nil, parseArgsError(about+"%s index `%s`: %s", spec.Algorithm, name, wrong)
		}
	}
	if n > left {
		return nil, parseArgsError("Expected %d parameters but got %d", n, left)
	}
	if err := spec.check(given); err != nil {
		return nil, err
	}
	return spec, nil
}

// vectorParam takes the value of an algorithm's parameter.
func (d *definition) vectorParam(least int64) (wrong string) {
	switch least {
	case anyNumber:
		if n, ok := RedisString2d(d.args[d.at]); !ok {
			return argType
		} else if n < 0 {
			return argBounds
		}
	case oneOf:
		known := false
		for _, name := range vectorCompressions {
			known = known || strings.EqualFold(name, CString(d.args[d.at]))
		}
		if !known {
			return argUnknown
		}
	default:
		_, wrong = d.integer(least)
		return wrong
	}
	d.at++
	return ""
}

// check checks the parameters together.
func (v *VectorSpec) check(given map[string]string) error {
	missing := ""
	switch {
	case v.Type == "":
		missing = "TYPE"
	case v.Dim == 0:
		missing = "DIM"
	case v.Metric == "":
		missing = "DISTANCE_METRIC"
	}
	if missing != "" {
		return parseArgsError("Missing mandatory parameter: cannot create %s index without specifying %s argument", v.Algorithm, missing)
	}
	compression := strings.ToUpper(given["COMPRESSION"])
	if _, ok := given["TRAINING_THRESHOLD"]; ok && compression == "" {
		return parseArgsError("TRAINING_THRESHOLD is irrelevant when compression was not requested")
	}
	if _, ok := given["REDUCE"]; ok && !strings.HasPrefix(compression, "LEANVEC") {
		return parseArgsError("REDUCE is irrelevant when compression is not of type LeanVec")
	}
	return nil
}
