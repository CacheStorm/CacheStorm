package store

import "unsafe"

// memberNode is a member of a big sorted set with its score, in one
// allocation without pointers that goes on with the rest of the member. A node
// never changes, a new score takes a new one, so sets made of other sets share
// their nodes.
type memberNode struct {
	score float64
	text  nodeText
}

const memberOffset = unsafe.Offsetof(memberNode{}.text)

func newMemberNode(member string, score float64) *memberNode {
	size := int(memberOffset) + textSize(len(member))
	words := make([]uint64, max(2, (size+7)/8))
	node := (*memberNode)(unsafe.Pointer(unsafe.SliceData(words)))
	node.score = score
	putText(unsafe.Slice((*byte)(unsafe.Pointer(node)), size)[memberOffset:], member)
	return node
}

// memberOf is the node that text, found in a sorted set's table, is part of.
func memberOf(text *nodeText) *memberNode {
	return (*memberNode)(unsafe.Add(unsafe.Pointer(text), -int(memberOffset)))
}

func (m *memberNode) member() string { return m.text.string() }

func (m *memberNode) entry() SortedEntry { return SortedEntry{Member: m.member(), Score: m.score} }
