package resp

import (
	"strconv"
	"unsafe"

	"github.com/cachestorm/cachestorm/internal/fpconv"
)

// Items writes the elements of a reply started by a header. It puts them
// straight in the writer's buffer and hands them over together, which takes a
// fraction of the time of a call per element. Between Items and End nothing else
// may be written to the writer.
type Items struct {
	w   *Writer
	out []byte
	// text is where a number is written before its length is known.
	text [40]byte
}

// Items begins writing elements. There is one Items for a writer.
func (w *Writer) Items() *Items {
	w.items.w, w.items.out = w, w.wr.AvailableBuffer()
	return &w.items
}

// End hands over what was written. It does not flush.
func (it *Items) End() {
	if len(it.out) > 0 {
		_, _ = it.w.wr.Write(it.out)
	}
	it.out = nil
}

// Flush ends the elements and flushes the writer.
func (it *Items) Flush() error {
	it.End()
	return it.w.wr.Flush()
}

func (it *Items) full(n int) bool { return cap(it.out)-len(it.out) < n }

// makeRoom is for an element of up to n bytes that the buffer has no room for. It
// hands over what there is, and reports whether there is room now.
func (it *Items) makeRoom(n int) bool {
	wr := it.w.wr
	_, _ = wr.Write(it.out)
	if wr.Available() < n && wr.Size() >= n {
		_ = wr.Flush()
	}
	it.out = wr.AvailableBuffer()
	return !it.full(n)
}

// Bulk writes a bulk string.
func (it *Items) Bulk(b []byte) { it.BulkString(unsafe.String(unsafe.SliceData(b), len(b))) }

// BulkString writes a bulk string.
func (it *Items) BulkString(s string) {
	if n := len(s) + maxHeader + 2; it.full(n) && !it.makeRoom(n) {
		_ = it.w.writeBulkString(s)
		it.out = it.w.wr.AvailableBuffer()
		return
	}
	it.out = append(append(appendBulkHeader(it.out, len(s)), s...), '\r', '\n')
}

func appendBulkHeader(b []byte, n int) []byte {
	switch {
	case n < 10:
		return append(b, byte(TypeBulkString), '0'+byte(n), '\r', '\n')
	case n < 100:
		return append(b, byte(TypeBulkString), '0'+byte(n/10), '0'+byte(n%10), '\r', '\n')
	}
	return appendHeader(b, TypeBulkString, int64(n))
}

// BulkInt writes an integer as a bulk string.
func (it *Items) BulkInt(n int64) {
	if it.full(maxHeader+22) && !it.makeRoom(maxHeader+22) {
		it.Bulk(strconv.AppendInt(it.text[:0], n, 10))
		return
	}
	size, rest := 1, uint64(n)
	if n < 0 {
		size, rest = 2, -rest
	}
	for ; rest >= 10000; rest /= 10000 {
		size += 4
	}
	switch {
	case rest >= 1000:
		size += 3
	case rest >= 100:
		size += 2
	case rest >= 10:
		size++
	}
	it.out = append(strconv.AppendInt(appendBulkHeader(it.out, size), n, 10), '\r', '\n')
}

// Float writes a double as the double replies of Redis have it.
func (it *Items) Float(f float64) {
	if n := int64(f); float64(n) == f && n > -1<<53 && n < 1<<53 && n != 0 && !it.w.resp3.Load() {
		it.BulkInt(n)
		return
	}
	it.Double(fpconv.AppendD2string(it.text[:0], f))
}

// Double writes a double given as its text: a RESP3 double, a bulk string for
// RESP2.
func (it *Items) Double(text []byte) {
	if !it.w.resp3.Load() {
		it.Bulk(text)
		return
	}
	if n := len(text) + 3; it.full(n) && !it.makeRoom(n) {
		it.w.WriteDoubleItem(string(text))
		it.out = it.w.wr.AvailableBuffer()
		return
	}
	it.out = append(append(append(it.out, byte(TypeDouble)), text...), '\r', '\n')
}

// Null writes a null: RESP3 null, a null bulk string for RESP2.
func (it *Items) Null() {
	text := "$-1\r\n"
	if it.w.resp3.Load() {
		text = "_\r\n"
	}
	if it.full(len(text)) && !it.makeRoom(len(text)) {
		_, _ = it.w.wr.WriteString(text)
		it.out = it.w.wr.AvailableBuffer()
		return
	}
	it.out = append(it.out, text...)
}

// Array starts an array of n elements.
func (it *Items) Array(n int) {
	if it.full(maxHeader) && !it.makeRoom(maxHeader) {
		it.w.WriteArrayHeader(n)
		it.out = it.w.wr.AvailableBuffer()
		return
	}
	it.out = appendHeader(it.out, TypeArray, int64(n))
}
