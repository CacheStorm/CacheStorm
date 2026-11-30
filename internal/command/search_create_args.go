package command

import (
	"errors"
	"fmt"
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// FT.CREATE's and FT.ALTER's arguments are checked as RediSearch 8.2's
// IndexSpec_ParseFromArgCursor, SchemaRule_Create and
// IndexSpec_AddFieldsInternal read them: the index options in any order
// (each word read whole), the rule's values, then SCHEMA and the fields
// in order. The first malformed argument is the reply.

// createOptions is what the checks read that FT.INFO shows.
type createOptions struct {
	noFreqs, noFields, noOffsets, noHL, wide bool
	// prefixes are the last PREFIX's; prefixSet tells whether one came.
	prefixes  []string
	prefixSet bool
	filter    string
	filterSet bool
	// language is LANGUAGE's argument, when given.
	language, scoreField, languageField, payloadField    string
	languageSet, scoreFieldSet, langFieldSet, payloadSet bool
	score                                                float64
	scoreSet, indexAll                                   bool
}

// wordIs reports whether an argument is the word, read whole as
// AC_ParseArgSpec reads it.
func wordIs(arg, word string) bool {
	return len(arg) == len(word) && strings.EqualFold(arg, word)
}

// checkCreateArgs checks FT.CREATE's arguments after the index name.
func checkCreateArgs(index string, args []string) (*createOptions, error) {
	c := &hcur{args: args, end: len(args), rstr: true}
	o := &createOptions{}
	var ruleType, score, indexAll *string
specs:
	for !c.atEnd() {
		word := c.peek()
		upper := strings.ToUpper(word)
		switch {
		case wordIs(word, "NOOFFSETS"):
			o.noOffsets, o.noHL = true, true
		case wordIs(word, "NOHL"):
			o.noHL = true
		case wordIs(word, "NOFIELDS"):
			o.noFields = true
		case wordIs(word, "NOFREQS"):
			o.noFreqs = true
		case wordIs(word, "MAXTEXTFIELDS"):
			o.wide = true
		case wordIs(word, "ASYNC"), wordIs(word, "SKIPINITIALSCAN"), wordIs(word, "NOSCOREIDX"):
		case wordIs(word, "ON"), wordIs(word, "FILTER"), wordIs(word, "SCORE"), wordIs(word, "SCORE_FIELD"),
			wordIs(word, "LANGUAGE"), wordIs(word, "LANGUAGE_FIELD"), wordIs(word, "PAYLOAD_FIELD"), wordIs(word, "INDEXALL"):
			c.pos++
			v, rc := c.str()
			if rc != acOK {
				return nil, badArgs(upper, rc)
			}
			v = cString(v)
			switch upper {
			case "ON":
				ruleType = &v
			case "FILTER":
				o.filter, o.filterSet = v, true
			case "SCORE":
				score = &v
			case "SCORE_FIELD":
				o.scoreField, o.scoreFieldSet = v, true
			case "LANGUAGE":
				o.language, o.languageSet = v, true
			case "LANGUAGE_FIELD":
				o.languageField, o.langFieldSet = v, true
			case "PAYLOAD_FIELD":
				o.payloadField, o.payloadSet = v, true
			case "INDEXALL":
				indexAll = &v
			}
			continue
		case wordIs(word, "PREFIX"), wordIs(word, "STOPWORDS"):
			c.pos++
			list, rc := c.varArgs()
			if rc != acOK {
				return nil, badArgs(upper, rc)
			}
			if upper == "PREFIX" {
				o.prefixes, o.prefixSet = append([]string(nil), list...), true
			}
			continue
		case wordIs(word, "TEMPORARY"):
			c.pos++
			if _, rc := c.longLong(false, false, false); rc != acOK {
				return nil, badArgs("TEMPORARY", rc)
			}
			continue
		default:
			break specs
		}
		c.pos++
	}
	if o.wide && o.noFields {
		return nil, errors.New("MAXTEXTFIELDS cannot be used with NOFIELDS") //nolint:staticcheck // RediSearch's reply text
	}
	// The rule (SchemaRule_Create).
	isJSON := false
	if ruleType != nil {
		switch {
		case strings.EqualFold(*ruleType, "HASH"):
		case strings.EqualFold(*ruleType, "JSON"):
			isJSON = true
		default:
			return nil, errors.New("Invalid rule type: " + *ruleType) //nolint:staticcheck // RediSearch's reply text
		}
	}
	if score != nil {
		v, ok := search.FastFloatPrefix(*score)
		if !ok || v < 0 || v > 1 {
			return nil, errors.New("Invalid score") //nolint:staticcheck // RediSearch's reply text
		}
		o.score, o.scoreSet = v, true
	}
	if o.languageSet && !rsLanguages[strings.ToLower(o.language)] {
		return nil, errors.New("Invalid language") //nolint:staticcheck // RediSearch's reply text
	}
	if o.filterSet {
		if _, err := search.ParseExpr(o.filter); err != nil {
			return nil, err
		}
	}
	if indexAll != nil {
		switch {
		case strings.EqualFold(*indexAll, "enable"):
			o.indexAll = true
		case strings.EqualFold(*indexAll, "disable"):
		default:
			return nil, errors.New("Invalid argument for `INDEXALL`, use ENABLE/DISABLE") //nolint:staticcheck // RediSearch's reply text
		}
	}
	if !c.advanceIfC("SCHEMA") {
		if !c.atEnd() {
			return nil, errors.New("Unknown argument `" + cString(c.peek()) + "`") //nolint:staticcheck // RediSearch's reply text
		}
		return nil, errors.New("No schema found") //nolint:staticcheck // RediSearch's reply text
	}
	schema := &schemaCheck{index: index, storeFieldFlags: !o.noFields, wide: o.wide, isNew: true, isJSON: isJSON, offsets: !o.noOffsets}
	if err := schema.fields(c); err != nil {
		return nil, err
	}
	return o, nil
}

// schemaCheck follows the fields IndexSpec_AddFieldsInternal adds.
type schemaCheck struct {
	names                 []string
	textFields            int
	storeFieldFlags, wide bool
	isNew, isJSON         bool
	// index is the index's name, for RediSearch's JSONPath error.
	index string
	// hasAlias is set once a field took AS; offsets unless NOOFFSETS.
	hasAlias, offsets bool
	// path is the path of the field being read.
	path string
}

// rsMaxFields and rsMaxTextFields are RediSearch's SPEC_MAX_FIELDS and
// SPEC_MAX_FIELD_ID (a 128-bit field mask).
const (
	rsMaxFields     = 1024
	rsMaxTextFields = 128
)

// fields checks the field definitions at the cursor.
func (s *schemaCheck) fields(c *hcur) error {
	if c.atEnd() {
		return errors.New("Fields arguments are missing") //nolint:staticcheck // RediSearch's reply text
	}
	for !c.atEnd() {
		if len(s.names) == rsMaxFields {
			return fmt.Errorf("Schema is limited to %d fields", rsMaxFields) //nolint:staticcheck // RediSearch's reply text
		}
		path, _ := c.str()
		path = cString(path)
		name := path
		if c.advanceIfC("AS") {
			if c.atEnd() {
				return errors.New("AS requires an argument") //nolint:staticcheck // RediSearch's reply text
			}
			n, _ := c.str()
			name = cString(n)
			s.hasAlias = true
		}
		s.path = path
		for _, have := range s.names {
			if have == name {
				return errors.New("Duplicate field in schema - " + name) //nolint:staticcheck // RediSearch's reply text
			}
		}
		s.names = append(s.names, name)
		text, indexable, err := s.field(c, name)
		if err != nil {
			return err
		}
		if text && indexable {
			id := s.textFields
			if id >= rsMaxTextFields {
				return fmt.Errorf("Schema is limited to %d TEXT fields", rsMaxTextFields) //nolint:staticcheck // RediSearch's reply text
			}
			s.textFields++
			if id >= 32 && s.storeFieldFlags {
				if s.isNew {
					s.wide = true
				} else if !s.wide {
					return errors.New("Cannot add more fields. Declare index with wide fields to allow adding unlimited fields") //nolint:staticcheck // RediSearch's reply text
				}
			}
			// RediSearch parses the path of a JSON TEXT field once a field
			// has an alias, to know whether its order is defined.
			if s.isJSON && s.hasAlias && s.offsets {
				if err := s.checkJSONPath(name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// field is parseFieldSpec: it reports whether the field is TEXT and
// indexed.
func (s *schemaCheck) field(c *hcur, name string) (text, indexable bool, err error) {
	if c.atEnd() {
		return false, false, errors.New("Field `" + name + "` does not have a type") //nolint:staticcheck // RediSearch's reply text
	}
	missing, sortable := false, false
	switch {
	case c.advanceIfC("TEXT"):
		text = true
	options:
		for !c.atEnd() {
			switch {
			case c.advanceIfC("NOSTEM"), c.advanceIfC("WITHSUFFIXTRIE"), c.advanceIfC("INDEXEMPTY"):
			case c.advanceIfC("INDEXMISSING"):
				missing = true
			case c.advanceIfC("WEIGHT"):
				if _, rc := c.double(false, false, false); rc != acOK {
					return false, false, errors.New("Bad arguments for weight: " + acStrerror(rc)) //nolint:staticcheck // RediSearch's reply text
				}
			case c.advanceIfC("PHONETIC"):
				if c.atEnd() {
					return false, false, errors.New("PHONETIC requires an argument") //nolint:staticcheck // RediSearch's reply text
				}
				m, _ := c.str()
				m = cString(m)
				if len(m) != 5 || m[:3] != "dm:" || (m[3:] != "en" && m[3:] != "pt" && m[3:] != "fr" && m[3:] != "es") {
					return false, false, errors.New("Matcher Format: <2 chars algorithm>:<2 chars language>. Support algorithms: double metaphone (dm). Supported languages: English (en), French (fr), Portuguese (pt) and Spanish (es)") //nolint:staticcheck // RediSearch's reply text
				}
			default:
				break options
			}
		}
	case c.advanceIfC("TAG"):
	tagOptions:
		for !c.atEnd() {
			switch {
			case c.advanceIfC("SEPARATOR"):
				if c.atEnd() {
					return false, false, errors.New("SEPARATOR requires an argument") //nolint:staticcheck // RediSearch's reply text
				}
				sep, _ := c.str()
				if sep = cString(sep); len(sep) != 1 {
					// RediSearch formats the separator as its message's
					// user data, after a "%s" it leaves as it is.
					return false, false, errors.New("Tag separator must be a single character. Got `%s`" + sep) //nolint:staticcheck // RediSearch's reply text
				}
			case c.advanceIfC("CASESENSITIVE"), c.advanceIfC("WITHSUFFIXTRIE"), c.advanceIfC("INDEXEMPTY"):
			case c.advanceIfC("INDEXMISSING"):
				missing = true
			default:
				break tagOptions
			}
		}
	case c.advanceIfC("GEOSHAPE"):
		if !c.advanceIfC("FLAT") {
			c.advanceIfC("SPHERICAL")
		}
		missing = c.advanceIfC("INDEXMISSING")
	case c.advanceIfC("VECTOR"):
		if s.isJSON {
			if err := s.checkJSONPath(name); err != nil {
				return false, false, err
			}
		}
		// A vector field takes no SORTABLE or NOINDEX.
		return false, true, checkVectorField(c, name)
	case c.advanceIfC("NUMERIC"), c.advanceIfC("GEO"):
		missing = c.advanceIfC("INDEXMISSING")
	default:
		return false, false, errors.New("Invalid field type for field `" + name + "`") //nolint:staticcheck // RediSearch's reply text
	}
	indexable = true
	for !c.atEnd() {
		switch {
		case c.advanceIfC("SORTABLE"):
			sortable = true
			c.advanceIfC("UNF")
			continue
		case c.advanceIfC("NOINDEX"):
			indexable = false
			continue
		}
		break
	}
	_ = sortable
	if !indexable && missing {
		return false, false, errors.New("'Field cannot be defined with both `NOINDEX` and `INDEXMISSING` `" + name + "` '") //nolint:staticcheck // RediSearch's reply text
	}
	return text, indexable, nil
}

// checkVectorField is parseVectorField and its algorithms' parsers.
func checkVectorField(c *hcur, name string) error {
	_ = name
	alg, rc := c.str()
	if rc != acOK {
		return errors.New("Bad arguments for vector similarity algorithm: " + acStrerror(rc)) //nolint:staticcheck // RediSearch's reply text
	}
	alg = strings.ToUpper(cString(alg))
	var algName string
	switch alg {
	case "FLAT", "HNSW", "SVS-VAMANA":
		algName = alg
	default:
		return errors.New("Bad arguments for vector similarity algorithm: " + acStrerror(acENoEnt)) //nolint:staticcheck // RediSearch's reply text
	}
	n, rc := c.ulonglong()
	if rc != acOK {
		return errors.New("Bad arguments for vector similarity number of parameters: " + acStrerror(rc)) //nolint:staticcheck // RediSearch's reply text
	}
	if n%2 != 0 {
		if alg == "HNSW" {
			return fmt.Errorf("Bad number of arguments for vector similarity index: got %d but expected even number (as algorithm parameters should be submitted as named arguments)", int32(n)) //nolint:staticcheck // RediSearch's reply text
		}
		return fmt.Errorf("Bad number of arguments for vector similarity index: got %d but expected even number as algorithm parameters (should be submitted as named arguments)", int32(n)) //nolint:staticcheck // RediSearch's reply text
	}
	want := n / 2
	param := func(p string) string { return "vector similarity " + algName + " index `" + p + "`" }
	var got int64
	hasType, hasDim, hasMetric := false, false, false
	compressed, leanVec, reduce, training := false, false, false, false
	for want > got && !c.atEnd() {
		switch {
		case c.advanceIfC("TYPE"):
			t, rc := c.str()
			if rc == acOK {
				switch strings.ToUpper(cString(t)) {
				case "FLOAT32", "FLOAT64", "FLOAT16", "BFLOAT16", "UINT8", "INT8":
				default:
					rc = acENoEnt
				}
			}
			if rc != acOK {
				return badArgs(param("TYPE"), rc)
			}
			if alg == "SVS-VAMANA" {
				if u := strings.ToUpper(cString(t)); u != "FLOAT16" && u != "FLOAT32" {
					return errors.New("Not supported data type is given. Expected: FLOAT16, FLOAT32") //nolint:staticcheck // RediSearch's reply text
				}
			}
			hasType = true
		case c.advanceIfC("DIM"):
			if _, rc := c.bounded(0, 1<<63-1, true, true); rc != acOK {
				return badArgs(param("DIM"), rc)
			}
			hasDim = true
		case c.advanceIfC("DISTANCE_METRIC"):
			m, rc := c.str()
			if rc == acOK {
				switch strings.ToUpper(cString(m)) {
				case "IP", "L2", "COSINE":
				default:
					rc = acENoEnt
				}
			}
			if rc != acOK {
				return badArgs(param("DISTANCE_METRIC"), rc)
			}
			hasMetric = true
		case c.advanceIfC("INITIAL_CAP") && alg != "SVS-VAMANA":
			if _, rc := c.ulonglong(); rc != acOK {
				return badArgs(param("INITIAL_CAP"), rc)
			}
		case alg == "FLAT" && c.advanceIfC("BLOCK_SIZE"):
			if _, rc := c.bounded(0, 1<<63-1, true, true); rc != acOK {
				return badArgs(param("BLOCK_SIZE"), rc)
			}
		case alg == "HNSW" && (c.advanceIfC("M") || c.advanceIfC("EF_CONSTRUCTION") || c.advanceIfC("EF_RUNTIME")):
			if _, rc := c.bounded(0, 1<<63-1, true, true); rc != acOK {
				return badArgs(param(strings.ToUpper(cString(c.args[c.pos-1]))), rc)
			}
		case alg != "FLAT" && c.advanceIfC("EPSILON"):
			if _, rc := c.double(true, false, false); rc != acOK {
				return badArgs(param("EPSILON"), rc)
			}
		case alg == "SVS-VAMANA" && (c.advanceIfC("GRAPH_MAX_DEGREE") || c.advanceIfC("CONSTRUCTION_WINDOW_SIZE") ||
			c.advanceIfC("SEARCH_WINDOW_SIZE") || c.advanceIfC("REDUCE") || c.advanceIfC("TRAINING_THRESHOLD")):
			word := strings.ToUpper(cString(c.args[c.pos-1]))
			v, rc := c.bounded(0, 1<<63-1, true, true)
			if rc != acOK {
				return badArgs(param(word), rc)
			}
			switch word {
			case "REDUCE":
				reduce = true
			case "TRAINING_THRESHOLD":
				if v < 1024 {
					return errors.New("Invalid TRAINING_THRESHOLD: cannot be lower than DEFAULT_BLOCK_SIZE (1024)") //nolint:staticcheck // RediSearch's reply text
				}
				training = true
			}
		case alg == "SVS-VAMANA" && c.advanceIfC("COMPRESSION"):
			q, rc := c.str()
			if rc == acOK {
				switch cq := strings.ToUpper(cString(q)); cq {
				case "LVQ8", "LVQ4", "LVQ4X4", "LVQ4X8":
					compressed = true
				case "LEANVEC4X8", "LEANVEC8X8":
					compressed, leanVec = true, true
				default:
					rc = acENoEnt
				}
			}
			if rc != acOK {
				return badArgs(param("COMPRESSION"), rc)
			}
		default:
			return errors.New("Bad arguments for algorithm " + algName + ": " + cString(c.peek())) //nolint:staticcheck // RediSearch's reply text
		}
		got++
	}
	if want > got {
		return fmt.Errorf("Expected %d parameters but got %d", int32(want*2), int32(got*2)) //nolint:staticcheck // RediSearch's reply text
	}
	for _, m := range []struct {
		ok   bool
		name string
	}{{hasType, "TYPE"}, {hasDim, "DIM"}, {hasMetric, "DISTANCE_METRIC"}} {
		if !m.ok {
			return errors.New("Missing mandatory parameter: cannot create " + algName + " index without specifying " + m.name + " argument") //nolint:staticcheck // RediSearch's reply text
		}
	}
	if alg == "SVS-VAMANA" {
		if !compressed && training {
			return errors.New("TRAINING_THRESHOLD is irrelevant when compression was not requested") //nolint:staticcheck // RediSearch's reply text
		}
		if !leanVec && reduce {
			return errors.New("REDUCE is irrelevant when compression is not of type LeanVec") //nolint:staticcheck // RediSearch's reply text
		}
	}
	c.advanceIfC("INDEXMISSING")
	return nil
}

// indexOptions is FT.INFO's index_options, in RediSearch's order: the
// options that turn something off, then MAXTEXTFIELDS, which an index of
// more than 32 TEXT fields takes on by itself.
func indexOptions(idx *search.Index) []*resp.Value {
	var out []*resp.Value
	add := func(on bool, name string) {
		if on {
			out = append(out, resp.SimpleString(name))
		}
	}
	text := 0
	for _, f := range idx.Fields {
		if f.Type == search.FieldText && !f.NoIndex {
			text++
		}
	}
	add(idx.NoFreqs, "NOFREQS")
	add(idx.NoFields, "NOFIELDS")
	add(idx.NoOffsets, "NOOFFSETS")
	add(idx.NoOffsets || idx.NoHighlight, "NOHL")
	add(idx.MaxTextFields || (text > 32 && !idx.NoFields), "MAXTEXTFIELDS")
	if out == nil {
		out = []*resp.Value{}
	}
	return out
}

// indexDefinition is FT.INFO's index_definition: what the rule holds
// that differs from its defaults, in RediSearch's order.
func indexDefinition(idx *search.Index, keyType string, prefixes []*resp.Value, num func(float64) *resp.Value) []*resp.Value {
	ss := resp.SimpleString
	out := []*resp.Value{ss("key_type"), ss(keyType), ss("prefixes"), resp.ArrayValue(prefixes)}
	if idx.HasFilter {
		out = append(out, ss("filter"), ss(idx.Filter))
	}
	if lang := strings.ToLower(idx.Language); lang != "" && lang != "english" {
		out = append(out, ss("default_language"), ss(lang))
	}
	if idx.HasLanguageField {
		out = append(out, ss("language_field"), ss(idx.LanguageField))
	}
	if idx.Score != 0 {
		out = append(out, ss("default_score"), num(idx.Score))
	}
	if idx.HasScoreField {
		out = append(out, ss("score_field"), ss(idx.ScoreField))
	}
	if idx.HasPayloadField {
		out = append(out, ss("payload_field"), ss(idx.PayloadField))
	}
	indexAll := "false"
	if idx.IndexAll {
		indexAll = "true"
	}
	return append(out, ss("indexes_all"), ss(indexAll))
}

// alterSchemaCheck is the field check FT.ALTER's SCHEMA ADD runs against
// the index's fields.
func alterSchemaCheck(idx *search.Index) *schemaCheck {
	s := &schemaCheck{index: idx.Name, storeFieldFlags: !idx.NoFields, isJSON: idx.JSON, offsets: !idx.NoOffsets}
	for _, f := range idx.Fields {
		s.names = append(s.names, f.Name)
		s.hasAlias = s.hasAlias || f.Name != f.Identifier
		if f.Type == search.FieldText && !f.NoIndex {
			s.textFields++
		}
	}
	s.wide = idx.MaxTextFields || (s.textFields > 32 && !idx.NoFields)
	return s
}

// checkJSONPath is RedisJSON's API path parser, which takes only a
// JSONPath ($...), not the legacy syntax.
func (s *schemaCheck) checkJSONPath(name string) error {
	if _, err := store.ParseJSONPath(s.path); err != nil || store.JSONPathLegacy(s.path) {
		return errors.New("Invalid JSONPath '" + s.path + "' in attribute '" + name + "' in index '" + s.index + "'") //nolint:staticcheck // RediSearch's reply text
	}
	return nil
}
