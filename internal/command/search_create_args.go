package command

import (
	"strings"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/search"
)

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
