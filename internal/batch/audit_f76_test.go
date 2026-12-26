package batch

import (
	"fmt"
	"testing"
	"time"
)

type auditBurstProcessor struct{ n int }

func (p auditBurstProcessor) Process(items []BatchItem) []BatchResult {
	out := make([]BatchResult, 0, p.n)
	for i := range p.n {
		out = append(out, BatchResult{Key: fmt.Sprintf("k%d", i), Value: []byte("ok")})
	}
	return out
}

func TestBatcherCloseNoDeadlockWhenResultsFull(t *testing.T) {
	b := NewBatcher(BatchConfig{MaxSize: 2, MaxWait: time.Hour, MaxWorkers: 1}, auditBurstProcessor{n: 6})
	b.AddAsync(BatchItem{Key: "k0", Value: []byte("v")}, func(BatchResult) {})
	b.Flush()
	done := make(chan struct{})
	go func() {
		b.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Batcher.Close deadlocked when results buffer filled")
	}
}
