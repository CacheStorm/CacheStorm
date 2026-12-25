package search

import "github.com/cachestorm/cachestorm/internal/store"

// admits reports whether the index's FILTER lets a document in. The expression
// sees the document's key as __key and the properties read finds: a schema
// field by its name, and in a hash any other field too. One it cannot be
// evaluated for stays out.
func (idx *Index) admits(key string, read func(path string) cell) bool {
	if !idx.HasFilter || idx.filterParsed == nil {
		return true
	}
	row := &Row{idx: idx}
	for _, name := range idx.filterParsed.Properties() {
		path := name
		if name == "__key" {
			row.Set(name, key)
			continue
		} else if f := idx.fieldByName(name); f != nil {
			path = f.Identifier
		} else if idx.JSON || idx.Field(name) != nil {
			// A field with another name is not found by its path.
			continue
		}
		if c := read(path); c.present {
			row.set(name, c)
		}
	}
	keep, ok := idx.filterParsed.Keep(row, &EvalState{})
	return keep && ok
}

// filterValue is a JSON value as FILTER sees it.
func filterValue(n *store.JNode) cell {
	text := jsonOut(n)
	switch n.Kind {
	case store.JNull:
		return cell{present: true, null: true}
	case store.JInt, store.JUint, store.JFloat:
		if f, ok := ParseNumber(text); ok {
			return numberCell(f)
		}
	}
	return cell{v: text, present: true}
}
