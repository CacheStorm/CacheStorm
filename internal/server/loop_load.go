package server

// loopLoad decides how many event loops serve the connections. A loop
// without idle time is no reason for another one by itself: when the clients
// are what limits the traffic, a second loop does the same work for half as
// much CPU again. So a loop is added on trial, and stays if more is done
// with it. Loops that have idle time are in turn asked now and then whether
// one less would do: the trial that follows brings it back if not. Everything is counted in windows, the times between two looks.
type loopLoad struct {
	// full is how many windows in a row every loop was busy, and work what
	// was done in them.
	full int
	work int64
	// trial is the window of the trial that runs, 0 without one; before is
	// the work of a window before it, during the sum of those that count.
	trial  int
	before float64
	during int64
	// rest is how many windows pass before the next trial, and pause how
	// many the last failed one asked for.
	rest, pause int
	// fewer is set after a loop was ended to see if it is missed. stay is
	// how many windows pass before that is tried, and hold how many the last
	// answer was good for.
	fewer      bool
	stay, hold int
}

const (
	loadFullWindows   = 5
	loadSettleWindows = 2
	loadTrialWindows  = 10
	// loadClearWindows are enough when half of what a loop can add is seen.
	loadClearWindows = 3
	// The pause after a failed trial doubles between these: 0.2 and 2 s.
	loadMinPause = 10
	loadMaxPause = 100
	// A loop that was missed is safe for between 2 and 30 s.
	loadMinHold = 100
	loadMaxHold = 1500
)

// next takes one window in which n loops did work, the least busy of them
// was busy for the part least of it and all together for busy loops' worth.
// It returns by how many loops to change them: 1, 0 or -1.
func (l *loopLoad) next(n, limit int, work int64, least, busy float64) int {
	if l.trial > 0 {
		if l.trial++; l.trial > loadSettleWindows+1 {
			l.during += work
		}
		counted := l.trial - loadSettleWindows - 1
		if counted < loadClearWindows {
			return 0
		}
		gain := float64(l.during)/float64(counted)/l.before - 1
		clear := gain >= 0.5/float64(n-1)
		if !clear && counted < loadTrialWindows {
			return 0
		}
		l.trial, l.full, l.work = 0, 0, 0
		if clear {
			// The load grows with the loops: what was just counted is
			// what the next one is compared with.
			l.full, l.work = counted, l.during
		}
		if gain >= min(0.1, 0.4/float64(n-1)) {
			l.pause = 0
			if !l.fewer {
				l.hold = 0
			}
			l.hold = min(max(2*l.hold, loadMinHold), loadMaxHold)
			l.stay, l.fewer = l.hold, false
			return 0
		}
		l.fewer = false
		l.pause = min(max(2*l.pause, loadMinPause), loadMaxPause)
		l.rest = l.pause
		return -1
	}
	if n > 1 && busy < 0.75*float64(n) {
		if l.stay--; l.stay <= 0 {
			l.fewer, l.rest, l.full, l.work = true, 0, 0, 0
			l.stay = loadMinHold
			return -1
		}
	}
	if least < 0.95 {
		l.full, l.work = 0, 0
		if least < 0.5 {
			l.rest, l.pause = 0, 0
		}
		if n > 1 && busy < 0.6*float64(n-1) {
			return -1
		}
		return 0
	}
	if l.rest > 0 {
		l.rest--
		return 0
	}
	l.full++
	l.work += work
	if l.full < loadFullWindows || n >= limit || l.work == 0 {
		return 0
	}
	l.trial, l.during = 1, 0
	l.before = float64(l.work) / float64(l.full)
	return 1
}
