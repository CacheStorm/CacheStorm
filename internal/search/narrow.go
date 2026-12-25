package search

// narrow has a query find only what a filter finds too: a FILTER, a GEOFILTER
// or INKEYS. The filter goes first in the query's outermost clause when that is
// a list of them, or a quoted phrase, which then follows it. Of a query for the
// nearest vectors it narrows the documents they are looked for among.
func narrow(query, filter *qnode) *qnode {
	switch {
	case query.typ == qPhrase:
		query.children = append([]*qnode{filter}, query.children...)
		query.filters++
		return query
	case query.typ == qVector && query.knn:
		if len(query.children) == 0 {
			query.add(filter)
			query.byScore = false
		} else {
			query.children[0] = filteredBy(filter, query.children[0])
		}
		return query
	}
	return filteredBy(filter, query)
}

func filteredBy(filter, n *qnode) *qnode {
	both := newNode(qPhrase).add(filter, n)
	both.filters = 1
	return both
}

// keysNode finds the documents of INKEYS's keys.
func keysNode(keys []string) *qnode {
	n := newNode(qIDs)
	n.keyList = keys
	n.keys = make(map[string]bool, len(keys))
	for _, key := range keys {
		n.keys[key] = true
	}
	return n
}

// phrase is a quoted phrase without the filters put before its words.
func (n *qnode) phrase() *qnode {
	if n.filters == 0 {
		return n
	}
	words := *n
	words.children, words.filters = n.children[n.filters:], 0
	return &words
}

// place gives every list of clauses in a query its SLOP, but for those with a
// $slop of their own, and its INORDER.
func (n *qnode) place(opts *QueryOptions) {
	if n == nil {
		return
	}
	for _, c := range n.children {
		c.place(opts)
	}
	if n.typ != qPhrase || n.exact {
		return
	}
	if opts.HasSlop && !n.hasSlop {
		n.slop, n.hasSlop = opts.Slop, opts.Slop >= 0
	}
	n.inOrder = n.inOrder || opts.InOrder
}
