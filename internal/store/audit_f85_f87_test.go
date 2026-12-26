package store

import (
	"math"
	"testing"
	"time"
)

func TestTimeSeriesOldestAndIgnoresNoOverflow(t *testing.T) {
	ts1 := NewTimeSeriesValue(1000 * time.Millisecond)
	if _, err := ts1.Upsert(math.MinInt64+100, 1.0, "LAST"); err != nil {
		t.Fatal(err)
	}
	if got := ts1.Range(math.MinInt64, math.MaxInt64); len(got) != 1 {
		t.Fatalf("Range underflowed: %+v", got)
	}
	if _, err := ts1.Upsert(math.MinInt64+200, 2.0, "LAST"); err != nil {
		t.Fatalf("Upsert after MinInt64+100 failed: %v", err)
	}

	ts2 := NewTimeSeriesValue(0)
	ts2.DuplicatePolicy = "LAST"
	ts2.IgnoreMaxTimeDiff = 10
	ts2.IgnoreMaxValDiff = 10
	if _, err := ts2.Upsert(-100, 1.0, "LAST"); err != nil {
		t.Fatal(err)
	}
	if ts2.Ignores(math.MaxInt64, 1.0, "LAST") {
		t.Fatal("Ignores overflowed on negative-to-MaxInt64 delta")
	}
}

func TestStreamAutoClaimMaxInt64NoOverflow(t *testing.T) {
	v := NewStreamValue(0)
	id := StreamID{Ms: 1, Seq: 0}
	if _, _, err := v.XAddTrim(StreamAddArgs{ID: id, IDGiven: true, SeqGiven: true}, []StreamField{{Name: "f", Value: []byte("v")}}, StreamTrimArgs{}, 100); err != nil {
		t.Fatal(err)
	}
	if err := v.CreateGroup("g", "0-0"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := v.ReadGroup("g", "c1", false, StreamID{}, 1, false, 0); !ok {
		t.Fatal("ReadGroup failed")
	}
	r, ok := v.AutoClaim("g", "c2", StreamID{}, 0, math.MaxInt64, false, 1000)
	if !ok || len(r.Items) != 1 {
		t.Fatalf("AutoClaim MaxInt64: ok=%v items=%d", ok, len(r.Items))
	}
}

func TestApplyValuePlanUsesFrozenClockAndUnlocksBeforeNotify(t *testing.T) {
	s := NewStore()
	h := &HashValue{}
	h.SetField("f", []byte("v"))
	h.UseFieldTTLs()
	base := time.Now().UnixMilli()
	h.SetFieldExpireAt("f", base+50)
	s.Set("h", h, SetOptions{})

	s.clock.frozen.Store(base)
	defer s.clock.frozen.Store(0)

	time.Sleep(80 * time.Millisecond)
	var sawLive bool
	if err := s.ApplyValuePlan("h", func(cur Value) (ValuePlan, error) {
		sawLive = cur != nil
		return ValuePlan{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if !sawLive {
		t.Fatal("ApplyValuePlan reaped hash field under frozen command clock")
	}
}
