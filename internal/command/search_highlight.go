package command

import (
	"errors"
	"math"
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
)

// FT.SEARCH's HIGHLIGHT and SUMMARIZE settings, kept as RediSearch's
// FieldList keeps them: the fields the two name, then RETURN's (which,
// when given, leaves only its own), each with the modes asked for it, and
// a default for the fields none names.

type returnedField struct {
	name, path string
	spec       search.SummarizeSpec
	explicit   bool
}

type fieldList struct {
	fields []*returnedField
	def    search.SummarizeSpec
}

func (l *fieldList) getCreate(name, path string) *returnedField {
	for _, f := range l.fields {
		if f.name == name {
			return f
		}
	}
	if path == "" {
		path = name
	}
	f := &returnedField{name: name, path: path}
	l.fields = append(l.fields, f)
	return f
}

// active reports whether any field is highlighted or summarized.
func (l *fieldList) active() bool {
	if l.def.Mode != 0 {
		return true
	}
	for _, f := range l.fields {
		if f.spec.Mode != 0 {
			return true
		}
	}
	return false
}

// parseSummarize reads SUMMARIZE or HIGHLIGHT at args[i] and returns the
// index of its last argument.
func (l *fieldList) parseSummarize(ctx *Context, i int, highlight bool) (int, error) {
	word := strings.ToUpper(ctx.ArgString(i))
	bad := errors.New("Bad arguments for " + word) //nolint:staticcheck // RediSearch's reply text
	def := search.SummarizeSpec{Len: 20, Frags: 3, Separator: "... ", Open: "<b>", Close: "</b>", HasTags: true}
	// The cursor's index j is the command's argument j+1: it starts after
	// the word.
	c := searchArgCursor(ctx)
	c.pos = i
	var listed []*returnedField
	if c.advanceIfC("FIELDS") {
		names, rc := c.varArgs()
		if rc != acOK {
			return i, bad
		}
		for _, name := range names {
			listed = append(listed, l.getCreate(name, ""))
		}
	}
options:
	for !c.atEnd() {
		switch {
		case highlight && c.advanceIfC("TAGS"):
			if c.remaining() < 2 {
				return i, bad
			}
			def.Open, _ = c.str()
			def.Close, _ = c.str()
		case !highlight && c.advanceIfC("LEN"):
			v, rc := c.unsigned(false)
			if rc != acOK {
				return i, bad
			}
			def.Len = int(min(v, math.MaxInt32))
		case !highlight && c.advanceIfC("FRAGS"):
			v, rc := c.unsigned(false)
			if rc != acOK {
				return i, bad
			}
			def.Frags = int(uint16(v))
		case !highlight && c.advanceIfC("SEPARATOR"):
			sep, rc := c.str()
			if rc != acOK {
				return i, bad
			}
			def.Separator = sep
		default:
			break options
		}
	}
	i = c.pos
	set := func(s *search.SummarizeSpec) {
		if highlight {
			s.Open, s.Close, s.HasTags = def.Open, def.Close, true
			s.Mode |= search.HighlightMode
		} else {
			s.Len, s.Frags, s.Separator = def.Len, def.Frags, def.Separator
			s.Mode |= search.SynopsisMode
		}
	}
	if len(listed) > 0 {
		for _, f := range listed {
			set(&f.spec)
		}
	} else {
		set(&l.def)
	}
	return i, nil
}

// restrictReturn adds RETURN's fields and, as it was given, keeps only them.
func (l *fieldList) restrictReturn(returns [][2]string) {
	for _, r := range returns {
		l.getCreate(r[1], r[0]).explicit = true
	}
	kept := l.fields[:0]
	for _, f := range l.fields {
		if f.explicit {
			kept = append(kept, f)
		}
	}
	l.fields = kept
}

// specFor is the settings a returned field is summarized with
// (normalizeSettings), and false when it is left as it is.
func (l *fieldList) specFor(name string) (search.SummarizeSpec, bool) {
	if len(l.fields) == 0 {
		return l.def, l.def.Mode != 0
	}
	for _, f := range l.fields {
		if f.name != name {
			continue
		}
		if f.spec.Mode == 0 && l.def.Mode == 0 {
			return search.SummarizeSpec{}, false
		}
		var out search.SummarizeSpec
		src, def := f.spec, l.def
		switch {
		case def.Mode&search.HighlightMode != 0 && src.Mode&search.HighlightMode == 0:
			out.Open, out.Close, out.HasTags = def.Open, def.Close, def.HasTags
		case src.Mode != 0:
			out.Open, out.Close, out.HasTags = src.Open, src.Close, src.HasTags
		}
		if def.Mode&search.SynopsisMode != 0 && src.Mode&search.SynopsisMode == 0 {
			out.Len, out.Frags, out.Separator = def.Len, def.Frags, def.Separator
		} else {
			out.Len, out.Frags, out.Separator = src.Len, src.Frags, src.Separator
		}
		out.Mode = def.Mode | src.Mode
		return out, true
	}
	return search.SummarizeSpec{}, false
}

// checkSummarized refuses, as RediSearch does when it builds the reply, a
// summarized field the reply has no key for, or one not of the schema.
func (l *fieldList) checkSummarized(idx *search.Index, req *searchRequest, sortName string) error {
	for _, f := range l.fields {
		if f.spec.Mode == 0 && l.def.Mode == 0 {
			continue
		}
		// A key an APPLY wrote is no schema field to highlight.
		if req.stepKeys != nil && req.stepKeys.written[f.name] {
			return errors.New("Property `" + f.name + "` is not in schema") //nolint:staticcheck // RediSearch's reply text
		}
		if req.returnSet {
			if idx.Field(f.path) == nil {
				return errors.New("Property `" + f.name + "` is not in schema") //nolint:staticcheck // RediSearch's reply text
			}
			continue
		}
		if f.name != sortName && idx.Field(f.name) == nil {
			return errors.New("No such property `" + f.name + "`") //nolint:staticcheck // RediSearch's reply text
		}
	}
	return nil
}
