package server

import "testing"

// loadRun plays windows against a load: done is what n loops get done.
func loadRun(l *loopLoad, n, limit, windows int, done func(n int) (work int64, least float64)) (last, most int) {
	most = n
	for range windows {
		work, least := done(n)
		n += l.next(n, limit, work, least, least*float64(n))
		most = max(most, n)
	}
	return n, most
}

func TestLoopLoadKeepsLoopsThatDoMore(t *testing.T) {
	scales := func(n int) (int64, float64) { return int64(1000 * min(n, 5)), 1 }
	if n, _ := loadRun(&loopLoad{}, 1, 16, 300, scales); n < 5 || n > 6 {
		t.Errorf("work for five loops got %d", n)
	}
	if n, most := loadRun(&loopLoad{}, 1, 3, 300, scales); n != 3 || most != 3 {
		t.Errorf("at most three loops: %d, up to %d", n, most)
	}
}

func TestLoopLoadGrowsFast(t *testing.T) {
	if n, _ := loadRun(&loopLoad{}, 1, 16, 50, func(n int) (int64, float64) { return int64(1000 * n), 1 }); n < 8 {
		t.Errorf("%d loops after a second of work for any number", n)
	}
}

func TestLoopLoadDropsALoopThatDoesNotHelp(t *testing.T) {
	l := &loopLoad{}
	one := 0
	n := 1
	for range 1000 {
		work, least := int64(1000), 1.0
		if n > 1 {
			work, least = 1050, 0.65
		}
		n += l.next(n, 16, work, least, least*float64(n))
		if n == 1 {
			one++
		}
		if n > 2 {
			t.Fatal("a third loop while the second one did not help")
		}
	}
	if one < 850 {
		t.Errorf("one loop in %d of 1000 windows", one)
	}
	if n, _ := loadRun(l, 1, 16, 400, func(n int) (int64, float64) { return int64(1000 * n), 1 }); n < 4 {
		t.Errorf("after the load began to scale: %d loops", n)
	}
}

func TestLoopLoadAsksWhetherOneLessWouldDo(t *testing.T) {
	l := &loopLoad{}
	if n, _ := loadRun(l, 2, 16, 2*loadMinHold, func(n int) (int64, float64) {
		return 1000 + int64(n), []float64{1, 0.7, 0.4}[min(n, 3)-1]
	}); n != 1 {
		t.Errorf("a second loop that does not help stays: %d loops", n)
	}
	l, two := &loopLoad{}, 0
	n := 2
	for range 5000 {
		work, least := int64(1000), 1.0
		if n > 1 {
			work, least = 1400, 0.7
		}
		n += l.next(n, 16, work, least, least*float64(n))
		if n == 2 {
			two++
		}
	}
	if two < 4900 {
		t.Errorf("a loop that is needed was there in %d of 5000 windows", two)
	}
}

func TestLoopLoadShrinks(t *testing.T) {
	if n, _ := loadRun(&loopLoad{}, 8, 16, 50, func(n int) (int64, float64) { return 100, 0.9 / float64(n) }); n > 2 {
		t.Errorf("work for one loop leaves %d", n)
	}
	if n, _ := loadRun(&loopLoad{}, 2, 16, 50, func(n int) (int64, float64) { return 100, 0.4 / float64(n) }); n != 1 {
		t.Errorf("hardly any work leaves %d loops", n)
	}
	if n, _ := loadRun(&loopLoad{}, 1, 16, 50, func(int) (int64, float64) { return 0, 0 }); n != 1 {
		t.Errorf("no work leaves %d loops", n)
	}
}
