package command

import (
	"strings"

	"github.com/cachestorm/cachestorm/internal/search"
	"github.com/cachestorm/cachestorm/internal/store"
)

// documentToAdd is what an FT.ADD asks for.
type documentToAdd struct {
	key   string
	score float64
	// replace writes over a document, partial keeps its other fields, and
	// mustExist refuses to make a new one.
	replace, partial, mustExist bool
	condition                   *string
	language, payload           []byte
	fields                      [][]byte
}

func addArgsError(text string) error { return search.CodedError("SEARCH_ADD_ARGS ", text) }

// parseDocumentToAdd reads the arguments index docId score [option ...] FIELDS name value
// [name value ...].
func parseDocumentToAdd(ctx *Context) (*documentToAdd, error) {
	d := &documentToAdd{key: ctx.ArgString(1)}
	var ok bool
	if d.score, ok = search.ParseNumber(ctx.ArgString(2)); !ok {
		return nil, addArgsError("Could not parse document score")
	}
	if !(d.score >= 0 && d.score <= 1) {
		return nil, addArgsError("Score must be between 0 and 1")
	}
	words := make([]string, 0, ctx.ArgCount()-3)
	for i := 3; i < ctx.ArgCount(); i++ {
		words = append(words, ctx.ArgString(i))
	}
	args := search.NewArguments(words)
	for args.Left() > 0 {
		switch {
		case args.Accept("REPLACE"):
			d.replace = true
		case args.Accept("PARTIAL"):
			d.partial = true
		case args.Accept("NOCREATE"):
			d.mustExist = true
		case args.Accept("FIELDS"):
			d.fields = ctx.Args[3+args.At():]
			if len(d.fields)%2 != 0 {
				return nil, addArgsError("Fields must be specified in FIELD VALUE pairs")
			}
			if d.language != nil && !search.KnownLanguage(string(d.language)) {
				return nil, addArgsError("Unsupported language")
			}
			return d, nil
		default:
			option, _ := args.Text()
			value := ctx.Args[min(3+args.At(), ctx.ArgCount()):]
			switch upper := strings.ToUpper(option); upper {
			case "IF", "LANGUAGE", "PAYLOAD":
				if len(value) == 0 {
					return nil, addArgsError("Parsing error for document option " + upper + ": " + string(search.ArgMissing))
				}
				text, _ := args.Text()
				switch upper {
				case "IF":
					d.condition = &text
				case "LANGUAGE":
					d.language = value[0]
				default:
					d.payload = value[0]
				}
			default:
				return nil, addArgsError("Unknown keyword `" + option + "` provided")
			}
		}
	}
	return nil, addArgsError("No field list found")
}

// cmdFTADD implements FT.ADD and its other name FT.SAFEADD: a document is
// written as a hash, with its score, language and payload in the fields
// __score, __language and __payload, where the index looks for them from then
// on. A score of 1, which a document has anyway, is written only over that of
// an existing one.
func cmdFTADD(ctx *Context) error {
	if ctx.ArgCount() < 3 {
		return ctx.WriteError(arityError(ctx.Command))
	}
	indexes := searchIndexesFor(ctx)
	idx, ok := indexes.Get(ctx.ArgString(0))
	if !ok {
		return ctx.WriteError(errNoSuchIndex(ctx.ArgString(0)))
	}
	d, err := parseDocumentToAdd(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	entry, exists := ctx.Store.Peek(d.key)
	switch {
	case exists && entry.Value().Type() != store.DataTypeHash:
		return ctx.WriteError(search.CodedError("SEARCH_REDIS_KEY_TYPE_BAD ", "Invalid Redis key"))
	case exists && !d.replace:
		return ctx.WriteError(search.CodedError("SEARCH_DOCUMENT_EXISTS ", "Document already exists"))
	case !exists && d.mustExist:
		return ctx.WriteError(search.CodedError("SEARCH_DOC_NOT_FOUND ", "Document does not exist"))
	}
	if exists && d.condition != nil {
		holds, err := documentMeets(idx, d.key, entry, *d.condition)
		if err != nil {
			return ctx.WriteError(err)
		}
		if !holds {
			return ctx.WriteSimpleString("NOADD")
		}
	}
	if exists && !d.partial {
		ctx.Store.Delete(d.key)
	}
	fields := d.fields[:len(d.fields):len(d.fields)]
	writeScore := d.score != 1 || d.partial
	if writeScore {
		fields = append(fields, []byte("__score"), ctx.Args[2])
	}
	if d.language != nil {
		fields = append(fields, []byte("__language"), d.language)
	}
	if d.payload != nil {
		fields = append(fields, []byte("__payload"), d.payload)
	}
	if altered := idx.WithAddFields(writeScore, d.language != nil, d.payload != nil); altered != nil {
		indexes.Replace(altered)
	}
	if _, err := ctx.Store.ApplyHashPairs(d.key, false, fields); err != nil {
		return ctx.WriteError(err)
	}
	touchSearchKey(ctx, d.key)
	return ctx.WriteOK()
}

// documentMeets reports whether an expression over the fields of the index's
// schema holds for the document at key. It does not when the document lacks a
// value the expression needs. A field may be called by the name it has in the
// hash even when the schema gives it another: AOFs hold commands that did.
func documentMeets(idx *search.Index, key string, entry *store.Entry, condition string) (bool, error) {
	expr, err := search.ParseExpr(condition)
	if err != nil {
		return false, err
	}
	err = expr.Lookup(func(name string) error {
		if idx.Field(name) == nil {
			return search.CodedError("SEARCH_PROP_NOT_FOUND ", "Property not loaded nor in pipeline: `"+name+"`")
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	doc, ok := idx.Load(key, entry, true)
	if !ok {
		return false, nil
	}
	row := idx.NewRow(doc)
	row.Load(expr.Properties())
	var state search.EvalState
	keep, ok := expr.Keep(row, &state)
	if ok {
		return keep, nil
	}
	if err := state.Err(); err != nil && !strings.HasPrefix(err.Error(), missingValuePrefix) {
		return false, err
	}
	return false, nil
}
