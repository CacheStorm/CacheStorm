package command

import "testing"

func TestLatencyHistogramCountsLongCalls(t *testing.T) {
	var h latencyHistogram
	for _, ns := range []int64{1_650_000, 600_000_000, 1_200_000_000} {
		h.record(ns)
	}
	want := []int64{2113, 1, 1073741, 3}
	points := h.cdf().Array[3].Array
	if len(points) != len(want) {
		t.Fatalf("%d points, want %d", len(points), len(want))
	}
	for i := range want {
		if points[i].Int != want[i] {
			t.Errorf("point %d is %d, want %d", i, points[i].Int, want[i])
		}
	}
	for p, want := range map[float64]int64{0: 1646592, 50: 603979775, 100: 1002438655} {
		if got := h.percentile(p); got != want {
			t.Errorf("p%v is %d, want %d", p, got, want)
		}
	}
}

func TestLatencySlotsAreContiguous(t *testing.T) {
	next := int64(0)
	for slot := range latencySlots {
		if latencySlot(next) != slot || latencySlot(latencySlotEnd(slot)) != slot {
			t.Fatalf("slot %d does not hold %d to %d", slot, next, latencySlotEnd(slot))
		}
		next = latencySlotEnd(slot) + 1
	}
	if latencySlot(latencyLongest) >= latencySlots {
		t.Fatal("the longest duration has no slot")
	}
}

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0B", 1023: "1023B", 1024: "1.00K", 1<<20 - 1: "1024.00K", 1<<50 - 1: "1024.00T",
		1 << 50: "1.00P", 1 << 60: "1152921504606846976B",
	} {
		if got := humanBytes(n); got != want {
			t.Errorf("%d is %s, want %s", n, got, want)
		}
	}
}
