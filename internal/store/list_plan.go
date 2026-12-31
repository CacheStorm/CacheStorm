package store

import (
	"math"
	"sync"
)

// PushList adds els to the list at key as LPUSH (left) and RPUSH do, one
// after the other, creating the list when there is none, and returns its
// length. It copies the elements. The list is charged for what it takes with
// them as they go in.
func (s *Store) PushList(key string, els [][]byte, left bool) (int, error) {
	length := 0
	err := s.applyCollectionOp(key, func(value Value) (ValuePlan, error) {
		var list *ListValue
		if value == nil {
			list = &ListValue{}
		} else {
			var ok bool
			if list, ok = value.(*ListValue); !ok {
				return ValuePlan{}, ErrWrongType
			}
		}
		size := list.SizeOf()
		for _, el := range els {
			n := listElemSize(el)
			if n > math.MaxInt64-size {
				return ValuePlan{}, ErrValueTooLarge
			}
			size += n
		}
		if value == nil && size > MaxValueSize {
			return ValuePlan{}, ErrValueTooLarge
		}
		list.Lock()
		length = list.Len() + len(els)
		op := listPushOpPool.Get().(*listPushOp)
		op.list, op.els, op.left = list, els, left
		return ValuePlan{Size: size, op: op, admitted: value != nil}, nil
	})
	return length, err
}

// listPushOp is PushList's plan, pooled as hashSetOp is.
type listPushOp struct {
	list *ListValue
	els  [][]byte
	left bool
}

var listPushOpPool = sync.Pool{New: func() any { return &listPushOp{} }}

func (op *listPushOp) apply() Value {
	if op.left {
		op.list.pushEachFront(op.els)
	} else {
		op.list.PushBack(op.els...)
	}
	return op.list
}

func (op *listPushOp) release() {
	op.list.Unlock()
	op.list, op.els = nil, nil
	listPushOpPool.Put(op)
}
