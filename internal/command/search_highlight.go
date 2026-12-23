package command

import (
	"errors"
	"math"

	"github.com/cachestorm/cachestorm/internal/search"
)

// summaryWish is what the HIGHLIGHT and SUMMARIZE clauses ask for a field,
// or for all of them: each is nil until a clause sets it, and a later
// clause replaces an earlier one.
type summaryWish struct {
	highlight, synopsis *search.SummarizeSpec
}

func (w summaryWish) empty() bool { return w.highlight == nil && w.synopsis == nil }

// orElse fills what w does not ask for from what other does.
func (w summaryWish) orElse(other summaryWish) summaryWish {
	if w.highlight == nil {
		w.highlight = other.highlight
	}
	if w.synopsis == nil {
		w.synopsis = other.synopsis
	}
	return w
}

func (w summaryWish) spec() search.SummarizeSpec {
	var out search.SummarizeSpec
	if w.synopsis != nil {
		out = *w.synopsis
		out.Mode = search.SynopsisMode
	}
	if w.highlight != nil {
		out.Open, out.Close = w.highlight.Open, w.highlight.Close
		out.Mode |= search.HighlightMode
	}
	return out
}

// returnedField is a field the reply has under name, read from path.
type returnedField struct {
	name, path string
	wish       summaryWish
}

// fieldList is the fields a search's clauses name, in the order they do,
// and what the clauses without FIELDS ask for: that goes for every field
// when no field is named, else for the named ones.
type fieldList struct {
	fields []returnedField
	all    summaryWish
}

// named returns the entry of the field name, adding one if there is none.
func (l *fieldList) named(name, path string) *returnedField {
	for i := range l.fields {
		if l.fields[i].name == name {
			return &l.fields[i]
		}
	}
	l.fields = append(l.fields, returnedField{name: name, path: path})
	return &l.fields[len(l.fields)-1]
}

// active reports whether any field is highlighted or summarized.
func (l *fieldList) active() bool {
	if !l.all.empty() {
		return true
	}
	for _, f := range l.fields {
		if !f.wish.empty() {
			return true
		}
	}
	return false
}

// parseSummarize reads the clause whose arguments start at args[i], after
// the word HIGHLIGHT or SUMMARIZE, and returns the index after them.
func (l *fieldList) parseSummarize(ctx *Context, i int, highlight bool) (int, error) {
	c := searchArgCursor(ctx)
	c.pos = i
	names, spec, ok := readSummaryClause(c, highlight)
	if !ok {
		word := "SUMMARIZE"
		if highlight {
			word = "HIGHLIGHT"
		}
		return i, errors.New("Bad arguments for " + word) //nolint:staticcheck // Redis' reply text
	}
	ask := func(w *summaryWish) {
		if highlight {
			w.highlight = spec
		} else {
			w.synopsis = spec
		}
	}
	if len(names) == 0 {
		ask(&l.all)
	}
	for _, name := range names {
		ask(&l.named(name, name).wish)
	}
	return c.pos, nil
}

// readSummaryClause reads [FIELDS n name ...] and then the clause's own
// options, in any order, up to the first word that is none of them.
func readSummaryClause(c *hcur, highlight bool) (names []string, spec *search.SummarizeSpec, ok bool) {
	spec = &search.SummarizeSpec{Open: "<b>", Close: "</b>", Frags: 3, Len: 20, Separator: "... "}
	rc := acOK
	if c.advanceIfC("FIELDS") {
		names, rc = c.varArgs()
	}
	for rc == acOK && !c.atEnd() {
		var n int64
		switch {
		case highlight && c.advanceIfC("TAGS"):
			if spec.Open, rc = c.str(); rc == acOK {
				spec.Close, rc = c.str()
			}
		case highlight:
			return names, spec, true
		case c.advanceIfC("FRAGS"):
			n, rc = c.unsigned(false)
			spec.Frags = int(uint16(n)) // Redis keeps the low 16 bits
		case c.advanceIfC("LEN"):
			n, rc = c.unsigned(false)
			spec.Len = int(min(n, math.MaxInt32))
		case c.advanceIfC("SEPARATOR"):
			spec.Separator, rc = c.str()
		default:
			return names, spec, true
		}
	}
	return names, spec, rc == acOK
}

// restrictReturn leaves RETURN's fields only (each a path and the name it
// is returned as), the ones a clause named first.
func (l *fieldList) restrictReturn(returns [][2]string) {
	returned := make(map[string]string, len(returns))
	for _, r := range returns {
		if _, again := returned[r[1]]; !again {
			returned[r[1]] = r[0]
		}
	}
	var kept []returnedField
	for _, f := range l.fields {
		if _, ok := returned[f.name]; ok {
			kept = append(kept, f)
		}
	}
	l.fields = kept
	for _, r := range returns {
		l.named(r[1], r[0])
	}
}

// specFor is how the field name is highlighted or summarized, and false
// when it is left as it is.
func (l *fieldList) specFor(name string) (search.SummarizeSpec, bool) {
	wish := l.all
	if len(l.fields) > 0 {
		wish = summaryWish{}
		for _, f := range l.fields {
			if f.name == name {
				wish = f.wish.orElse(l.all)
				break
			}
		}
	}
	return wish.spec(), !wish.empty()
}

// checkSummarized refuses a clause on a field that is not in the schema:
// one a step made, one RETURN reads from elsewhere, or one the reply does
// not have at all.
func (l *fieldList) checkSummarized(idx *search.Index, req *searchRequest, sortName string) error {
	for _, f := range l.fields {
		made := req.stepKeys != nil && req.stepKeys.written[f.name]
		switch {
		case f.wish.orElse(l.all).empty():
		case made, req.returnSet && idx.Field(f.path) == nil:
			return errors.New("Property `" + f.name + "` is not in schema") //nolint:staticcheck // Redis' reply text
		case !req.returnSet && f.name != sortName && idx.Field(f.name) == nil:
			return errors.New("No such property `" + f.name + "`") //nolint:staticcheck // Redis' reply text
		}
	}
	return nil
}

// checkJSON refuses what a JSON document has no text for: clauses without
// a RETURN that names fields, and one on a field whose path may give
// several values.
func (l fieldList) checkJSON(idx *search.Index, returns [][2]string) error {
	if len(returns) == 0 {
		return errors.New("HIGHLIGHT/SUMMARIZE on JSON indexes requires RETURN with explicit field names") //nolint:staticcheck // Redis' reply text
	}
	l.restrictReturn(returns)
	for _, f := range l.fields {
		if f.wish.orElse(l.all).empty() {
			continue
		}
		from := f.name
		if idx.Field(from) == nil {
			from = f.path
		}
		if idx.MultiValued(from) {
			return errors.New("HIGHLIGHT/SUMMARIZE is not supported for JSON fields with multi-value JSONPath") //nolint:staticcheck // Redis' reply text
		}
	}
	return nil
}
