package store

import (
	"bytes"
	"math"
	"sync"
)

// ApplyHashField sets one field of the hash at key to what next makes of its
// live value, keeping the field's expiry; ok tells next whether there is a
// value. next may append its result to buf, and what it returns is copied. An
// error of next leaves the hash as it was.
func (s *Store) ApplyHashField(key, field string, next func(old []byte, ok bool, buf []byte) ([]byte, error)) error {
	return s.applyCollectionOp(key, func(value Value) (ValuePlan, error) {
		hash, ok := value.(*HashValue)
		if value == nil {
			hash = &HashValue{}
		} else if !ok {
			return ValuePlan{}, ErrWrongType
		}
		hash.SizeOf()
		hash.Lock()
		op := hashFieldOpPool.Get().(*hashFieldOp)
		op.hash, op.field, op.at, op.now = hash, field, hash.locate(field), 0
		if hash.HasFieldTTLs() {
			op.now = s.HashFieldClock()
		}
		var old []byte
		if op.at.found {
			old = hash.valueAt(op.at)
		}
		val, err := next(old, op.at.found && !hash.expiredAt(field, op.now), op.buf[:0])
		if err != nil {
			op.release()
			return ValuePlan{}, err
		}
		op.val = val
		size, grows := hash.SizeOf(), int64(len(val)-len(old))
		if !op.at.found {
			grows = hash.fieldCost(field, val)
		}
		if grows > 0 && grows > math.MaxInt64-size {
			op.release()
			return ValuePlan{}, ErrValueTooLarge
		}
		return ValuePlan{Size: size + grows, op: op}, nil
	})
}

// hashFieldOp is ApplyHashField's plan.
type hashFieldOp struct {
	hash  *HashValue
	field string
	val   []byte
	at    fieldSpot
	now   int64
	buf   [24]byte
}

var hashFieldOpPool = sync.Pool{New: func() any { return &hashFieldOp{} }}

// plan finds the op's field, for a hash without expiries, and returns the
// size the hash gets and whether the field is new.
func (op *hashFieldOp) plan() (size int64, fresh bool, err error) {
	hash := op.hash
	op.at = hash.locate(op.field)
	size = hash.SizeOf()
	var grows int64
	if op.at.found {
		grows = int64(len(op.val) - len(hash.valueAt(op.at)))
	} else {
		grows = hash.fieldCost(op.field, op.val)
	}
	if grows > 0 && grows > math.MaxInt64-size {
		return 0, false, ErrValueTooLarge
	}
	return size + grows, !op.at.found, nil
}

func (op *hashFieldOp) apply() Value {
	op.hash.dropExpiredTTL(op.field, op.now)
	op.hash.setFieldAt(op.at, op.field, op.val)
	return op.hash
}

func (op *hashFieldOp) release() {
	op.hash.Unlock()
	op.hash, op.field, op.val, op.at = nil, "", nil, fieldSpot{}
	hashFieldOpPool.Put(op)
}

// ApplyHashPairs sets the field/value pairs in args (field, value, field,
// value, ...) on the hash at key and reports how many fields are new. With
// nx only the first field is set, and only when it is absent. A field named
// twice takes its last value, as in Redis.
func (s *Store) ApplyHashPairs(key string, nx bool, args [][]byte) (int, error) {
	added := 0
	err := s.applyCollectionOp(key, func(value Value) (ValuePlan, error) {
		var hash *HashValue
		if value == nil {
			hash = &HashValue{}
		} else {
			var ok bool
			hash, ok = value.(*HashValue)
			if !ok {
				return ValuePlan{}, ErrWrongType
			}
		}
		hash.SizeOf()
		hash.Lock()
		added = 0
		pairs := args
		var now int64
		if hash.HasFieldTTLs() {
			now = s.HashFieldClock()
		}
		if nx {
			if hash.FieldLive(string(pairs[0]), now) {
				hash.Unlock()
				return ValuePlan{}, nil
			}
			pairs = pairs[:2]
		}
		if len(pairs) == 2 && !hash.HasFieldTTLs() {
			op := hashFieldOpPool.Get().(*hashFieldOp)
			op.hash, op.field, op.val, op.now = hash, viewOf(pairs[0]), pairs[1], 0
			size, fresh, err := op.plan()
			if err != nil {
				op.release()
				return ValuePlan{}, err
			}
			if fresh {
				added = 1
			}
			return ValuePlan{Size: size, op: op}, nil
		}
		op := hashSetOpPool.Get().(*hashSetOp)
		op.hash, op.pairs = hash, pairs
		n := len(pairs) / 2
		// keep lists the pairs that are not overridden by a later pair for
		// the same field.
		var last map[string]int
		if n > len(op.keepBuf) {
			last = make(map[string]int, n)
			for i := 0; i < n; i++ {
				last[string(pairs[2*i])] = i
			}
		}
		for i := 0; i < n; i++ {
			if last != nil {
				if last[string(pairs[2*i])] != i {
					continue
				}
			} else {
				later := false
				for j := i + 1; j < n; j++ {
					if bytes.Equal(pairs[2*j], pairs[2*i]) {
						later = true
						break
					}
				}
				if later {
					continue
				}
			}
			op.keep = append(op.keep, i)
		}
		size := hash.SizeOf()
		for _, i := range op.keep {
			field, val := viewOf(pairs[2*i]), pairs[2*i+1]
			// d is the change to the size counter, at the table form's rates;
			// est what the hash grows by in its current form.
			var d, est int64
			old, exists := hash.Get(field)
			if exists {
				d = int64(len(val)) - int64(len(old))
				est = d
				if hash.expiredAt(field, now) {
					added++
				}
			} else {
				d = hashFieldSize(field, val)
				est = hash.fieldCost(field, val)
				added++
			}
			if est > 0 && est > math.MaxInt64-size {
				op.release()
				return ValuePlan{}, ErrValueTooLarge
			}
			size += est
			op.deltas = append(op.deltas, d)
		}
		return ValuePlan{Size: size, op: op}, nil
	})
	return added, err
}

// hashSetOp is ApplyHashPairs' plan, pooled so that HSET on a large hash does
// not allocate a closure and its slices on every call.
type hashSetOp struct {
	hash     *HashValue
	pairs    [][]byte
	keep     []int
	deltas   []int64
	keepBuf  [8]int
	deltaBuf [8]int64
}

var hashSetOpPool = sync.Pool{New: func() any {
	op := &hashSetOp{}
	op.keep, op.deltas = op.keepBuf[:0], op.deltaBuf[:0]
	return op
}}

func (op *hashSetOp) apply() Value {
	hash := op.hash
	hash.invalidateScan()
	if !hash.big && (len(op.keep) < len(op.pairs)/2 || hash.HasFieldTTLs()) {
		// The listpack sees the pairs one by one: a new field goes last, and
		// so does an existing one whose expiry the write clears. Without a
		// repeated field or an expiry, setting the kept pairs in order
		// gives the same order.
		var seen map[string]bool
		for i := 0; 2*i+1 < len(op.pairs); i++ {
			field := string(op.pairs[2*i])
			hash.FitEncoding(field, op.pairs[2*i+1])
			if seen[field] {
				continue
			}
			exists := hash.Has(field)
			if exists && hash.FieldExpireAt(field) == 0 {
				continue
			}
			if seen == nil {
				seen = make(map[string]bool)
			}
			seen[field] = true
			if exists {
				// The expiries are cleared after this loop; to the
				// listpack the fields placed already have none.
				hash.orderPlaceLocked(field, hash.FieldExpireAt(field), 0, func(f string) int64 {
					if seen[f] {
						return 0
					}
					return hash.FieldExpireAt(f)
				})
			} else {
				hash.put(field, nil)
			}
		}
	}
	if limit := hashListpackValue.Load(); !hash.big {
		for _, a := range op.pairs {
			if int64(len(a)) > limit {
				hash.convertLocked()
				break
			}
		}
	}
	for k, i := range op.keep {
		field, value := viewOf(op.pairs[2*i]), op.pairs[2*i+1]
		hash.clearFieldTTL(field)
		hash.put(field, value)
		hash.size.add(op.deltas[k])
	}
	return hash
}

// release unlocks the hash and returns op to the pool.
func (op *hashSetOp) release() {
	op.hash.Unlock()
	op.hash, op.pairs = nil, nil
	if cap(op.keep) > len(op.keepBuf) {
		op.keep, op.deltas = op.keepBuf[:0], op.deltaBuf[:0]
	} else {
		op.keep, op.deltas = op.keep[:0], op.deltas[:0]
	}
	hashSetOpPool.Put(op)
}

// HashSetExOptions are HSETEX's options: FNX sets the fields only when none
// exists, FXX only when all exist; KeepTTL keeps the fields' expiries and
// ExpireAt (unix ms, 0 for none) gives them one. Without either a set field
// loses its expiry.
type HashSetExOptions struct {
	FNX      bool
	FXX      bool
	KeepTTL  bool
	ExpireAt int64
}

// ApplyHashSetEx sets the field/value pairs in args on the hash at key, all
// of them or, when the FNX/FXX condition fails, none, and reports whether it
// set them. A field named twice takes its last value.
func (s *Store) ApplyHashSetEx(key string, args [][]byte, o HashSetExOptions) (bool, error) {
	applied := false
	err := s.ApplyValuePlan(key, func(value Value) (ValuePlan, error) {
		applied = false
		var hash *HashValue
		if value == nil {
			if o.FXX {
				return ValuePlan{}, nil
			}
			hash = &HashValue{}
		} else {
			var ok bool
			hash, ok = value.(*HashValue)
			if !ok {
				return ValuePlan{}, ErrWrongType
			}
		}
		hash.SizeOf()
		hash.Lock()
		now := s.HashFieldClock()
		size := hash.SizeOf()
		seen := make(map[string]int, len(args)/2)
		for i := 0; i < len(args); i += 2 {
			seen[string(args[i])] = i
		}
		for field, i := range seen {
			old, exists := hash.Get(field)
			if live := hash.FieldLive(field, now); (o.FNX && live) || (o.FXX && !live) {
				hash.Unlock()
				return ValuePlan{}, nil
			}
			n := hash.fieldCost(field, args[i+1])
			if exists {
				n -= hash.fieldCost(field, old)
			}
			if o.ExpireAt > 0 {
				n += hashFieldTTLOverhead
			}
			if n > 0 && n > math.MaxInt64-size {
				hash.Unlock()
				return ValuePlan{}, ErrValueTooLarge
			}
			size += n
		}
		applied = true
		return ValuePlan{Size: size, Apply: func() Value {
			// In argument order, a field given twice being set twice: the
			// order decides where each field lands in the listpack.
			for i := 0; i < len(args); i += 2 {
				field := string(args[i])
				switch {
				case o.KeepTTL:
					hash.dropExpiredTTL(field, now)
					hash.SetFieldKeepTTL(field, args[i+1])
				case o.ExpireAt > 0:
					// As Redis: the value keeps its expiry, which the
					// new one then replaces, so an unchanged expiry
					// leaves the field where it is.
					hash.SetFieldKeepTTL(field, args[i+1])
					hash.SetFieldExpireAt(field, o.ExpireAt)
				default:
					hash.SetField(field, args[i+1])
				}
			}
			return hash
		}, unlock: hash.Unlock}, nil
	})
	if err != nil {
		applied = false
	}
	return applied, err
}
