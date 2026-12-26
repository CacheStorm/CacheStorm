package command

import (
	"bytes"
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

func TestTSRangeConcurrentReadWriteNoDeadlock(t *testing.T) {
	ts := store.NewTimeSeriesValue(0)
	if _, err := ts.Upsert(10, 1, ""); err != nil {
		t.Fatal(err)
	}
	writerStarted := make(chan struct{})
	writerDone := make(chan struct{})
	ts.RLock()
	go func() {
		close(writerStarted)
		ts.Lock()
		_, _ = ts.Upsert(20, 2, "")
		ts.Unlock()
		close(writerDone)
	}()
	<-writerStarted
	if got := ts.RangeLocked(math.MinInt64, math.MaxInt64); len(got) != 1 {
		t.Fatalf("RangeLocked = %+v", got)
	}
	ts.RUnlock()
	<-writerDone

	s := store.NewStore()
	r := NewRouter()
	RegisterTSCommands(r)
	exec := func(name string, args ...string) {
		var buf bytes.Buffer
		bargs := make([][]byte, len(args))
		for i, a := range args {
			bargs[i] = []byte(a)
		}
		_ = r.Execute(NewContext(name, bargs, s, resp.NewWriter(&buf)))
	}
	exec("TS.CREATE", "k", "LABELS", "env", "prod")
	exec("TS.ADD", "k", "1", "1")

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			exec("TS.ADD", "k", fmt.Sprintf("%d", i+2), "1")
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			exec("TS.RANGE", "k", "-", "+")
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			exec("TS.MRANGE", "-", "+", "FILTER", "env=prod")
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			exec("TS.NRANGE", "k", "-", "+", "AGGREGATION", "sum,avg", "10")
		}
	}()
	close(start)
	wg.Wait()
}

func TestTSBucketsLargeWidthNoOverflowOrPanic(t *testing.T) {
	s := store.NewStore()
	r := NewRouter()
	RegisterTSCommands(r)
	exec := func(name string, args ...string) *resp.Value {
		var buf bytes.Buffer
		bargs := make([][]byte, len(args))
		for i, a := range args {
			bargs[i] = []byte(a)
		}
		_ = r.Execute(NewContext(name, bargs, s, resp.NewWriter(&buf)))
		v, _ := resp.NewReader(&buf).ReadValue()
		return v
	}
	exec("TS.ADD", "k", "0", "10")
	exec("TS.ADD", "k", "5", "20")
	exec("TS.ADD", "k2", "0", "10")

	fmtRows := func(v *resp.Value) string {
		var out string
		for i, row := range v.Array {
			if i > 0 {
				out += ","
			}
			out += fmt.Sprintf("[%d:%s]", row.Array[0].Int, row.Array[1].Str)
		}
		return out
	}

	if got := fmtRows(exec("TS.RANGE", "k", "-", "+", "ALIGN", "2", "AGGREGATION", "sum", "9223372036854775807")); got != "[0:10],[2:20]" {
		t.Fatalf("TS.RANGE = %s", got)
	}
	if got := fmtRows(exec("TS.RANGE", "k", "-", "+", "ALIGN", "2", "AGGREGATION", "sum", "9223372036854775807", "EMPTY")); got != "[0:10],[2:20]" {
		t.Fatalf("TS.RANGE EMPTY = %s", got)
	}
	if got := fmtRows(exec("TS.REVRANGE", "k2", "0", "10", "ALIGN", "1", "AGGREGATION", "sum", "9223372036854775807", "EMPTY")); got != "[0:10]" {
		t.Fatalf("TS.REVRANGE EMPTY = %s", got)
	}
	if got := store.TSBucketStart(math.MaxInt64, 10, -1); got != math.MaxInt64-8 {
		t.Fatalf("TSBucketStart = %d", got)
	}
}
