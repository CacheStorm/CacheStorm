package resp

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/fpconv"
)

// Items writes what the calls per element write, whatever the size of the
// buffer and of the elements.
func TestItemsWriteWhatTheWriterDoes(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for _, size := range []int{16, 30, 64, 512, 4096} {
		for _, resp3 := range []bool{false, true} {
			var got, want bytes.Buffer
			a, b := NewWriter(bufio.NewWriterSize(&got, size)), NewWriter(bufio.NewWriterSize(&want, size))
			a.SetRESP3(resp3)
			b.SetRESP3(resp3)
			for round := range 200 {
				a.WriteArrayHeader(round)
				b.WriteArrayHeader(round)
				items := a.Items()
				for range r.IntN(40) {
					text := strings.Repeat("x", []int{0, 1, 9, 10, 11, 99, 100, 101, r.IntN(5000)}[r.IntN(9)])
					switch r.IntN(7) {
					case 0:
						items.Bulk([]byte(text))
						b.WriteBulkItem([]byte(text))
					case 1:
						items.BulkString(text)
						b.WriteBulkStringItem(text)
					case 2:
						n := int64(r.Uint64()) >> r.IntN(64)
						items.BulkInt(n)
						b.WriteBulkStringItem(strconv.FormatInt(n, 10))
					case 3:
						items.Double([]byte(text))
						b.WriteDoubleItem(text)
					case 4:
						items.Null()
						b.WriteNullItem()
					case 6:
						f := []float64{0, math.Copysign(0, -1), -12, 1 << 53, 1 << 60, 1e300, math.Inf(-1), math.NaN(), r.Float64(), float64(r.IntN(1e6))}[r.IntN(10)]
						items.Float(f)
						b.WriteDoubleItem(fpconv.D2string(f))
					case 5:
						items.Array(len(text))
						b.WriteArrayHeader(len(text))
					}
				}
				if round%3 == 0 {
					items.Flush()
					b.Flush()
				} else {
					items.End()
				}
				a.WriteIntegerItem(7)
				b.WriteIntegerItem(7)
			}
			a.Flush()
			b.Flush()
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("buffer of %d, RESP3 %v: the replies differ", size, resp3)
			}
		}
	}
}

// A command of up to maxBufferedArgs is read in one pass, a longer one and any
// that is not whole is left alone.
func TestBufferedCommandsOfManyArguments(t *testing.T) {
	for _, n := range []int{1, 31, 32, 33, 500, 1023, 1024, 1025} {
		var cmd bytes.Buffer
		fmt.Fprintf(&cmd, "*%d\r\n", n)
		for i := range n {
			arg := "arg" + strconv.Itoa(i)
			fmt.Fprintf(&cmd, "$%d\r\n%s\r\n", len(arg), arg)
		}
		for _, whole := range []bool{true, false} {
			in := cmd.Bytes()
			if !whole {
				in = in[:len(in)-1]
			}
			rd := bufio.NewReaderSize(bytes.NewReader(in), 64<<10)
			rd.Peek(len(in))
			name, args, ok := NewReader(rd).ReadBufferedCommand()
			if want := whole && n <= 1024; ok != want {
				t.Fatalf("%d arguments, whole %v: read %v", n, whole, ok)
			}
			if !ok {
				if rd.Buffered() != len(in) {
					t.Fatalf("%d arguments: something was consumed", n)
				}
				continue
			}
			if !strings.EqualFold(name, "arg0") || len(args) != n-1 || rd.Buffered() != 0 {
				t.Fatalf("%d arguments: read %q with %d, %d bytes left", n, name, len(args), rd.Buffered())
			}
			for i, a := range args {
				if string(a) != "arg"+strconv.Itoa(i+1) {
					t.Fatalf("argument %d is %q", i+1, a)
				}
			}
		}
	}
}
