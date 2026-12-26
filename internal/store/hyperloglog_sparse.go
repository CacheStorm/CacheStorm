package store

// The sparse encoding of a HyperLogLog is the registers in order as runs of
// equal ones:
//
//	00nnnnnn            n+1 registers of 0
//	01nnnnnn nnnnnnnn   n+1 registers of 0
//	1vvvvvnn            n+1 registers of v+1
const (
	hllShortZeros = 64
	hllMostEqual  = 4
	hllMostSparse = 32 // the largest value of a run
	hllJoinWindow = 6  // the runs looked at for ones to join after a change
)

// hllRun is a run and the bytes it takes.
type hllRun struct {
	value  uint8
	length int
	size   int
}

// hllRunAt reads the run at the start of data, false when there is no whole
// one.
func hllRunAt(data []byte) (hllRun, bool) {
	switch {
	case len(data) == 0:
		return hllRun{}, false
	case data[0]&0x80 != 0:
		return hllRun{value: data[0]>>2&31 + 1, length: int(data[0]&3) + 1, size: 1}, true
	case data[0]&0x40 == 0:
		return hllRun{length: int(data[0]) + 1, size: 1}, true
	case len(data) == 1:
		return hllRun{}, false
	}
	return hllRun{length: int(data[0]&0x3f)<<8 + int(data[1]) + 1, size: 2}, true
}

// appendHLLRun appends length registers of value; only zeros may be more than
// one run of a value holds.
func appendHLLRun(dst []byte, value uint8, length int) []byte {
	n := length - 1
	switch {
	case length == 0:
		return dst
	case value > 0:
		return append(dst, 0x80|(value-1)<<2|byte(n))
	case length <= hllShortZeros:
		return append(dst, byte(n))
	}
	return append(dst, 0x40|byte(n>>8), byte(n))
}

// hllRunSize is the number of bytes appendHLLRun appends.
func hllRunSize(value uint8, length int) int {
	switch {
	case length == 0:
		return 0
	case value == 0 && length > hllShortZeros:
		return 2
	}
	return 1
}

// NewSparseHLL is a HyperLogLog that counted nothing.
func NewSparseHLL() []byte {
	data := make([]byte, hllHeaderSize, hllHeaderSize+2)
	copy(data, hllMagic)
	data[hllEncoding] = hllSparse
	return appendHLLRun(data, 0, HLLRegisterCount)
}

// hllWriteSparse packs registers, or returns nil when the sparse encoding
// cannot hold them or takes more than its limit and than size bytes.
func hllWriteSparse(registers *[HLLRegisterCount]uint8, size int) []byte {
	limit := max(hllSparseLimit.Load(), int64(size), hllHeaderSize+2)
	data := make([]byte, hllHeaderSize, 64)
	copy(data, hllMagic)
	data[hllEncoding] = hllSparse
	for i := 0; i < HLLRegisterCount; {
		value, start := registers[i], i
		if value > hllMostSparse {
			return nil
		}
		for i < HLLRegisterCount && registers[i] == value && (value == 0 || i-start < hllMostEqual) {
			i++
		}
		data = appendHLLRun(data, value, i-start)
		if int64(len(data)) > limit {
			return nil
		}
	}
	return data
}

// hllReadSparse unpacks runs, which must be of exactly all registers.
func hllReadSparse(data []byte, registers *[HLLRegisterCount]uint8) error {
	at := 0
	for len(data) > 0 {
		run, ok := hllRunAt(data)
		if !ok || run.length > HLLRegisterCount-at {
			return errCorruptHLL
		}
		if run.value > 0 {
			for i := range run.length {
				registers[at+i] = run.value
			}
		}
		at += run.length
		data = data[run.size:]
	}
	if at != HLLRegisterCount {
		return errCorruptHLL
	}
	return nil
}

// AddSparseHLL counts elements in a sparse HyperLogLog, which becomes dense
// when it has to. It returns data itself when that changes no register, or
// else a changed copy. An element's register is looked for from the front, so
// a string that is damaged further on is not noticed; when one is, the
// elements before it have been counted and the error comes with the result.
func AddSparseHLL(data []byte, elements [][]byte) ([]byte, bool, error) {
	if err := ValidateHLL(data); err != nil {
		return nil, false, err
	}
	changed := false
	for i, element := range elements {
		index, value := hllSlot(element)
		next, err := hllRaiseSparse(data, index, value, !changed)
		if err != nil {
			return data, changed, err
		}
		if next == nil {
			continue
		}
		next[hllStale] |= 0x80
		data, changed = next, true
		if data[hllEncoding] == hllDense {
			data, _, err = AddDenseHLL(data, elements[i+1:])
			return data, true, err
		}
	}
	return data, changed, nil
}

// hllRaiseSparse raises register index of a sparse HyperLogLog to value. It
// returns nil when it is there already, and changes data itself unless shared
// says it may not or it does not fit.
func hllRaiseSparse(data []byte, index int, value uint8, shared bool) ([]byte, error) {
	at, first, from := hllFindRun(data, index)
	if at == len(data) {
		return nil, errCorruptHLL
	}
	run, ok := hllRunAt(data[at:])
	if !ok {
		// The second byte of the last run is missing. It has always counted
		// as 0 here, so AOFs may depend on it.
		run = hllRun{length: int(data[at]&0x3f)<<8 + 1, size: 1}
		if index >= first+run.length {
			return nil, errCorruptHLL
		}
	}
	if run.value >= value {
		return nil, nil
	}
	if value > hllMostSparse {
		return hllRaiseAsDense(data, index, value)
	}

	pieces := [3]hllRun{
		{value: run.value, length: index - first},
		{value: value, length: 1},
		{value: run.value, length: first + run.length - index - 1},
	}
	grown := -run.size
	for _, p := range pieces {
		grown += hllRunSize(p.value, p.length)
	}
	if grown > 0 && int64(len(data)+grown) > hllSparseLimit.Load() {
		return hllRaiseAsDense(data, index, value)
	}

	// The first and the last of the pieces may join the runs around them, so
	// those are written anew together. A few runs more are looked at, as in
	// Redis: they join only in a string that neither wrote.
	to := at + run.size
	var buf [16]byte
	w := hllRunWriter{out: buf[:0]}
	if from < at {
		before, _ := hllRunAt(data[from:])
		w.add(before.value, before.length)
	}
	for _, p := range pieces {
		w.add(p.value, p.length)
	}
	for w.added < hllJoinWindow {
		after, ok := hllRunAt(data[to:])
		if !ok {
			break
		}
		w.add(after.value, after.length)
		to += after.size
	}
	w.flush()
	if shared {
		next := make([]byte, 0, len(data)+32)
		return append(append(append(next, data[:from]...), w.out...), data[to:]...), nil
	}
	return replaceBytes(data, from, to, w.out), nil
}

// hllFindRun returns where the run of register index starts, the register it
// starts with, and where the run before it starts. The first is len(data) when
// no run has the register, and that of a last run cut short when none before
// it has.
func hllFindRun(data []byte, index int) (at, first, before int) {
	at, before = hllHeaderSize, hllHeaderSize
	for at < len(data) {
		op := data[at]
		length, size := int(op)+1, 1
		if op >= 0x80 {
			length = int(op&3) + 1
		} else if op >= 0x40 {
			if at+1 == len(data) {
				break
			}
			length, size = int(op&0x3f)<<8+int(data[at+1])+1, 2
		}
		if index < first+length {
			break
		}
		first += length
		before, at = at, at+size
	}
	return at, first, before
}

// replaceBytes puts with in the place of data[from:to].
func replaceBytes(data []byte, from, to int, with []byte) []byte {
	size := len(data) + len(with) - (to - from)
	if size > len(data) {
		data = append(data, with[:size-len(data)]...)
		copy(data[from+len(with):], data[to:])
	} else {
		copy(data[from+len(with):], data[to:])
		data = data[:size]
	}
	copy(data[from:], with)
	return data
}

// hllRunWriter writes runs, joining those of the same value while one run
// holds them.
type hllRunWriter struct {
	out    []byte
	value  uint8
	length int
	added  int
}

func (w *hllRunWriter) add(value uint8, length int) {
	if length == 0 {
		return
	}
	w.added++
	if value == w.value && value > 0 && w.length+length <= hllMostEqual {
		w.length += length
		return
	}
	w.flush()
	w.value, w.length = value, length
}

func (w *hllRunWriter) flush() {
	w.out = appendHLLRun(w.out, w.value, w.length)
	w.length = 0
}

func hllRaiseAsDense(data []byte, index int, value uint8) ([]byte, error) {
	h, err := DecodeHLL(data)
	if err != nil {
		return nil, err
	}
	h.Registers[index] = max(h.Registers[index], value)
	h.Dense = true
	return h.Encode(false)
}
