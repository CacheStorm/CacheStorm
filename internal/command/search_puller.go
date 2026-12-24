package command

import (
	"math"

	"github.com/cachestorm/cachestorm/internal/search"
)

// rpCode is what a result processor gives the one after it.
type rpCode int

const (
	// rpOK passes a row on.
	rpOK rpCode = iota
	// rpGone is a row a step took out: a FILTER dropped it, or a page
	// skipped it.
	rpGone
	// rpErr is a row a step failed on.
	rpErr
	// rpEOF is the end of the rows.
	rpEOF
)

// Kinds of a pullStep; the zero kind runs a step on each row as it comes.
const (
	// rpBuffer is a safe loader (LOAD with search-workers on): it reads
	// as many rows as the result limit leaves before it loads them and
	// passes them on, so the steps before it run on all of them first.
	rpBuffer = iota + 1
	// rpPage is a LIMIT's pager.
	rpPage
)

// pullStep is a result processor of a rowPuller.
type pullStep struct {
	kind int
	// run is the step on a row: an evaluation or a load (for a buffer, on
	// each row it read), or what a page does to a row it passes on.
	run           func(r *search.Row) rpCode
	offset, limit int
	// all makes a buffer read every row there is.
	all bool
	pos int
	buf []*search.Row
	at  int
}

// rowPuller runs rows through steps as RediSearch 8.12's result processors
// pull them, with the result limit they share: a reply sets it to the rows
// it sends, a pager to its offset and limit while it skips rows, and a safe
// loader reads that many rows before it lets one go. A step that fails on
// a row fails the rows a loader read before it with its error.
type rowPuller struct {
	steps []pullStep
	src   func() (*search.Row, rpCode)
	// fail gives a row read ahead of a failed one that row's error.
	fail  func(r, failed *search.Row)
	limit int
}

func (p *rowPuller) pull(k int) (*search.Row, rpCode) {
	if k == 0 {
		return p.src()
	}
	st := &p.steps[k-1]
	switch st.kind {
	case rpBuffer:
		if st.at < len(st.buf) {
			st.at++
			return st.buf[st.at-1], rpOK
		}
		buf, saved := st.buf[:0], p.limit
		if st.all {
			p.limit = math.MaxInt
		}
		var failed *search.Row
		for p.limit > 0 {
			r, code := p.pull(k - 1)
			if code == rpErr {
				failed = r
			}
			if code != rpOK {
				break
			}
			p.limit--
			buf = append(buf, r)
		}
		p.limit = saved
		if failed != nil {
			for _, r := range buf {
				p.fail(r, failed)
			}
			st.buf, st.at = buf[:0], 0
			return failed, rpErr
		}
		for _, r := range buf {
			st.run(r)
		}
		st.buf, st.at = buf, 0
		if len(buf) == 0 {
			return nil, rpEOF
		}
		st.at = 1
		return buf[0], rpOK
	case rpPage:
		if st.pos < st.offset {
			saved := p.limit
			p.limit = st.offset - st.pos + min(st.limit, saved)
			for st.pos < st.offset {
				r, code := p.pull(k - 1)
				if code != rpOK {
					p.limit = saved
					return r, code
				}
				p.limit--
				st.pos++
			}
			p.limit = saved
		}
		if st.pos >= st.offset+st.limit {
			return nil, rpEOF
		}
		r, code := p.pull(k - 1)
		if code == rpOK {
			st.pos++
			st.run(r)
		}
		return r, code
	}
	for {
		r, code := p.pull(k - 1)
		if code != rpOK {
			return r, code
		}
		switch st.run(r) {
		case rpOK:
			return r, rpOK
		case rpErr:
			return r, rpErr
		}
	}
}

// drain pulls every row through the steps, chunk rows to a read (a
// cursor's count): done sees each row that passed them all, and a failed
// row only ends its own way through. stop ends the rows at the first
// failure instead.
func (p *rowPuller) drain(chunk int, stop bool, done func(r *search.Row)) *search.Row {
	p.limit = chunk
	for {
		r, code := p.pull(len(p.steps))
		switch code {
		case rpEOF:
			return nil
		case rpErr:
			if stop {
				return r
			}
		case rpOK:
			if done != nil {
				done(r)
			}
			if p.limit--; p.limit == 0 {
				p.limit = chunk
			}
		}
	}
}
