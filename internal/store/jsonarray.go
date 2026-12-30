package store

import (
	"slices"
	"unsafe"
)

// An array of numbers of one kind keeps the numbers themselves instead of
// nodes for them: signed integers in as few bytes as the widest one takes, or
// doubles. Anything else that is put in turns it into an array of nodes, which
// it then stays.

type jsonForm uint8

const (
	jsonNodes jsonForm = iota
	jsonInt8
	jsonInt16
	jsonInt32
	jsonInt64
	jsonFloat64
)

var jsonFormWidth = [...]int{jsonNodes: int(unsafe.Sizeof(uintptr(0))), jsonInt8: 1, jsonInt16: 2, jsonInt32: 4, jsonInt64: 8, jsonFloat64: 8}

func jsonIntForm(i int64) jsonForm {
	switch {
	case int64(int8(i)) == i:
		return jsonInt8
	case int64(int16(i)) == i:
		return jsonInt16
	case int64(int32(i)) == i:
		return jsonInt32
	}
	return jsonInt64
}

// numberForm is the form for an array of n alone.
func (n *JNode) numberForm() jsonForm {
	switch n.Kind {
	case JInt:
		return jsonIntForm(int64(n.bits))
	case JFloat:
		return jsonFloat64
	}
	return jsonNodes
}

// makeJSONNumbers allocates room for size numbers of a form.
func makeJSONNumbers(form jsonForm, size int) unsafe.Pointer {
	switch form {
	case jsonInt8:
		return unsafe.Pointer(unsafe.SliceData(make([]int8, size)))
	case jsonInt16:
		return unsafe.Pointer(unsafe.SliceData(make([]int16, size)))
	case jsonInt32:
		return unsafe.Pointer(unsafe.SliceData(make([]int32, size)))
	case jsonInt64, jsonFloat64:
		return unsafe.Pointer(unsafe.SliceData(make([]uint64, size)))
	}
	return nil
}

func (f jsonForm) load(at unsafe.Pointer, i int) uint64 {
	switch f {
	case jsonInt8:
		return uint64(*(*int8)(unsafe.Add(at, i)))
	case jsonInt16:
		return uint64(*(*int16)(unsafe.Add(at, 2*i)))
	case jsonInt32:
		return uint64(*(*int32)(unsafe.Add(at, 4*i)))
	}
	return *(*uint64)(unsafe.Add(at, 8*i))
}

func (f jsonForm) store(at unsafe.Pointer, i int, bits uint64) {
	switch f {
	case jsonInt8:
		*(*int8)(unsafe.Add(at, i)) = int8(bits)
	case jsonInt16:
		*(*int16)(unsafe.Add(at, 2*i)) = int16(bits)
	case jsonInt32:
		*(*int32)(unsafe.Add(at, 4*i)) = int32(bits)
	default:
		*(*uint64)(unsafe.Add(at, 8*i)) = bits
	}
}

func (f jsonForm) kind() JKind {
	if f == jsonFloat64 {
		return JFloat
	}
	return JInt
}

const jsonArrBits = 32

func (n *JNode) setList(form jsonForm, at unsafe.Pointer, size, room int) {
	n.form, n.at = form, at
	n.bits = uint64(room)<<jsonArrBits | uint64(size)
}

// Len is the number of an array's elements.
func (n *JNode) Len() int {
	if n.Kind != JArray {
		return 0
	}
	return int(n.bits & (1<<jsonArrBits - 1))
}

func (n *JNode) room() int { return int(n.bits >> jsonArrBits) }

// nodes is the list of an array of nodes itself.
func (n *JNode) nodes() []*JNode {
	if n.Kind != JArray || n.at == nil || n.form != jsonNodes {
		return nil
	}
	return unsafe.Slice((**JNode)(n.at), n.room())[:n.Len()]
}

// elem returns an element of an array. It may be put in tmp, and then is what
// it is until the next call with the same tmp.
func (n *JNode) elem(i int, tmp *JNode) *JNode {
	if uint(i) >= uint(n.Len()) {
		panic("json: no such element")
	}
	if n.form == jsonNodes {
		return *(**JNode)(unsafe.Add(n.at, i*int(unsafe.Sizeof(n))))
	}
	tmp.Kind, tmp.bits = n.form.kind(), n.form.load(n.at, i)
	return tmp
}

// At returns an element of an array. A number may be a copy, so what is done
// to it does not change the array: SetAt does.
func (n *JNode) At(i int) *JNode {
	if n.form == jsonNodes {
		return n.elem(i, nil)
	}
	return n.elem(i, new(JNode))
}

// Arr returns the elements of an array. The list must not be changed, and as
// with At its numbers may be copies.
func (n *JNode) Arr() []*JNode {
	size := n.Len()
	if size == 0 || n.form == jsonNodes {
		return n.nodes()
	}
	copies, list := make([]JNode, size), make([]*JNode, size)
	for i := range copies {
		list[i] = n.elem(i, &copies[i])
	}
	return list
}

// SetArr makes nodes the elements of an array, which keeps the list.
func (n *JNode) SetArr(nodes []*JNode) {
	if uint64(cap(nodes)) >= 1<<jsonArrBits {
		nodes = slices.Clip(nodes)
	}
	n.setList(jsonNodes, unsafe.Pointer(unsafe.SliceData(nodes)), len(nodes), cap(nodes))
}

// Pack gives an array of numbers of one kind the form for them.
func (n *JNode) Pack() {
	nodes := n.nodes()
	if len(nodes) == 0 {
		return
	}
	form := nodes[0].numberForm()
	for _, v := range nodes {
		f := v.numberForm()
		if f == jsonNodes || (f == jsonFloat64) != (form == jsonFloat64) {
			return
		}
		form = max(form, f)
	}
	at := makeJSONNumbers(form, len(nodes))
	for i, v := range nodes {
		form.store(at, i, v.bits)
	}
	n.setList(form, at, len(nodes), len(nodes))
}

// reform moves an array of numbers to another form with room for that many.
func (n *JNode) reform(form jsonForm, room int) {
	size := n.Len()
	at := makeJSONNumbers(form, room)
	if form == n.form {
		width := jsonFormWidth[form]
		copy(unsafe.Slice((*byte)(at), room*width), n.numberBytes())
	} else {
		for i := range size {
			form.store(at, i, n.form.load(n.at, i))
		}
	}
	n.setList(form, at, size, room)
}

// numberBytes is the memory of the elements of an array of numbers.
func (n *JNode) numberBytes() []byte {
	return unsafe.Slice((*byte)(n.at), n.Len()*jsonFormWidth[n.form])
}

// takes makes an array of numbers fit for v, and reports whether it is one
// still.
func (n *JNode) takes(v *JNode) bool {
	if n.form == jsonNodes {
		return false
	}
	form := v.numberForm()
	if form == jsonNodes || (form == jsonFloat64) != (n.form == jsonFloat64) {
		n.SetArr(n.Arr())
		return false
	}
	if form > n.form {
		n.reform(form, n.room())
	}
	return true
}

// SetAt puts v in the place of an element and returns by how much the array's
// HeapSize grew.
func (n *JNode) SetAt(i int, v *JNode) int64 {
	if i >= n.Len() {
		panic("json: no such element")
	}
	before := n.numbersSize()
	if n.takes(v) {
		n.form.store(n.at, i, v.bits)
		return n.numbersSize() - before
	}
	nodes := n.nodes()
	old := nodes[i]
	nodes[i] = v
	if before > 0 {
		return n.HeapSize() - before
	}
	return v.HeapSize() - old.HeapSize()
}

// numbersSize is the HeapSize of an array of numbers and 0 for one of nodes.
func (n *JNode) numbersSize() int64 {
	if n.form == jsonNodes {
		return 0
	}
	return n.OwnSize()
}

// Append adds v, which the array may keep, at the end and returns by how much
// the array's HeapSize grew.
func (n *JNode) Append(v *JNode) int64 {
	before, size := n.OwnSize(), n.Len()
	numbers := n.form != jsonNodes
	if size == 0 {
		n.setList(v.numberForm(), nil, 0, 0)
	}
	if n.takes(v) {
		if size == n.room() {
			n.reform(n.form, max(size+size/4, size+1, 8/jsonFormWidth[n.form]))
		}
		n.form.store(n.at, size, v.bits)
		n.bits++
		return n.OwnSize() - before
	}
	n.SetArr(append(n.nodes(), v))
	if numbers {
		return n.HeapSize() - before
	}
	return n.OwnSize() - before + v.HeapSize()
}

// Insert puts values, which the array may keep, before the element at i.
func (n *JNode) Insert(i int, values []*JNode) {
	size := n.Len()
	for _, v := range values {
		n.Append(v)
	}
	if i == size || len(values) == 0 {
		return
	}
	if n.form == jsonNodes {
		rotateRight(n.nodes()[i:], len(values))
		return
	}
	width := jsonFormWidth[n.form]
	rotateRight(n.numberBytes()[i*width:], len(values)*width)
}

// rotateRight moves the last by elements of list to its front.
func rotateRight[T any](list []T, by int) {
	last := slices.Clone(list[len(list)-by:])
	copy(list[by:], list)
	copy(list, last)
}

// RemoveAt takes out the elements at places, which ascend.
func (n *JNode) RemoveAt(places ...int) {
	if len(places) == 0 {
		return
	}
	size := n.Len() - len(places)
	if n.form != jsonNodes {
		removeRuns(n.numberBytes(), places, jsonFormWidth[n.form])
		n.setList(n.form, n.at, size, n.room())
		return
	}
	nodes := n.nodes()
	removeRuns(nodes, places, 1)
	clear(nodes[size:])
	n.SetArr(nodes[:size])
}

// removeRuns closes the gaps that elements width long leave in list.
func removeRuns[T any](list []T, places []int, width int) {
	to := places[0] * width
	for i, at := range places {
		next := len(list)
		if i+1 < len(places) {
			next = places[i+1] * width
		}
		to += copy(list[to:], list[(at+1)*width:next])
	}
}

// Trim leaves the elements from one place up to another in an array, in memory
// of their own.
func (n *JNode) Trim(from, to int) {
	if n.form == jsonNodes {
		n.SetArr(append(make([]*JNode, 0, to-from), n.nodes()[from:to]...))
		return
	}
	width := jsonFormWidth[n.form]
	at := makeJSONNumbers(n.form, to-from)
	copy(unsafe.Slice((*byte)(at), (to-from)*width), n.numberBytes()[from*width:to*width])
	n.setList(n.form, at, to-from, to-from)
}

// cloneArr returns a copy of an array.
func (n *JNode) cloneArr() *JNode {
	c := &JNode{Kind: JArray}
	if n.form == jsonNodes {
		c.SetArr(cloneJNodes(n.nodes()))
		return c
	}
	*c = *n
	c.reform(n.form, n.Len())
	return c
}

// equalArr is Equal for two arrays.
func (n *JNode) equalArr(b *JNode) bool {
	if n.Len() != b.Len() {
		return false
	}
	var x, y JNode
	for i := range n.Len() {
		if !n.elem(i, &x).Equal(b.elem(i, &y)) {
			return false
		}
	}
	return true
}

// jsonNumbers collects the numbers an array starts with.
type jsonNumbers struct {
	JNode
	// first are the numbers so far, until there are too many.
	first [64]uint64
}

func (l *jsonNumbers) reset() { l.JNode = JNode{Kind: JArray} }

// add adds a number and reports whether it is of the same kind as the others.
// more tells how many more there may be.
func (l *jsonNumbers) add(kind JKind, bits uint64, more func() int) bool {
	form := jsonFloat64
	switch kind {
	case JInt:
		form = jsonIntForm(int64(bits))
	case JUint:
		return false
	}
	size := l.Len()
	switch {
	case size == 0:
		l.form = form
	case form == l.form:
	case (form == jsonFloat64) != (l.form == jsonFloat64):
		return false
	case form > l.form:
		if l.at != nil {
			l.reform(form, l.room())
		}
		l.form = form
	}
	if l.at == nil {
		if size < len(l.first) {
			l.first[size] = bits
			l.bits++
			return true
		}
		l.settle(size + 1 + more())
	}
	if size == l.room() {
		l.reform(l.form, size+size/4)
	}
	l.form.store(l.at, size, bits)
	l.bits++
	return true
}

// settle gives the numbers in first memory of their own.
func (l *jsonNumbers) settle(room int) {
	size := l.Len()
	at := makeJSONNumbers(l.form, room)
	for i, bits := range l.first[:size] {
		l.form.store(at, i, bits)
	}
	l.setList(l.form, at, size, room)
}

// array returns the array of the numbers, which there are some of.
func (l *jsonNumbers) array() *JNode {
	size := l.Len()
	if l.at == nil {
		l.settle(size)
	} else if l.room() > size {
		l.reform(l.form, size)
	}
	n := l.JNode
	return &n
}

// each calls f for the numbers.
func (l *jsonNumbers) each(f func(kind JKind, bits uint64)) {
	kind := l.form.kind()
	for i := range l.Len() {
		if l.at == nil {
			f(kind, l.first[i])
		} else {
			f(kind, l.form.load(l.at, i))
		}
	}
}

// Find returns the place of the first element equal to v from one place up to
// another, or -1. Unlike for Equal, an integer never equals a float.
func (n *JNode) Find(v *JNode, from, to int) int {
	if n.form != jsonNodes && v.Kind != n.form.kind() {
		return -1
	}
	var tmp JNode
	for i := from; i < to; i++ {
		e := n.elem(i, &tmp)
		if e.IsNumber() && v.IsNumber() && (e.Kind == JFloat) != (v.Kind == JFloat) {
			continue
		}
		if e.Equal(v) {
			return i
		}
	}
	return -1
}
