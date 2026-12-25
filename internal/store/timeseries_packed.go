package store

import (
	"errors"
	"math"
	"math/bits"
)

// TSPacked is a run of samples in the compressed form Redis keeps in RDB
// files and DUMP payloads: that of the Gorilla paper (Pelkonen et al., 2015)
// with other field widths. The first sample stands apart. Each later one is
// how much its distance in time to the one before differs from the distance
// before that, then its value XORed with the value before. Fields are written
// from their lowest bit on, into words filled from their lowest bit on.
type TSPacked struct {
	Count       int
	Bits        uint64 // written so far
	First, Last TimeSeriesSample
	Step        int64 // the last distance in time
	// Lead and Trail are the zero bits around the last window, the bits
	// written of an XOR; both are tsNoWindow before the first.
	Lead, Trail uint8
	Words       []uint64
	// Measure leaves Words empty: only the number of bits is of interest.
	Measure bool
}

const (
	tsNoWindow = 32
	// tsMostLead is what five bits can say of a window's leading zeros.
	tsMostLead = 31
	// tsNewWindow is what a new window's description takes.
	tsNewWindow = 5 + 6
	tsNaNBits   = 0x7ff8000000000000
)

// tsStepWidths are the sizes of the field for a change in distance. Its
// index is written before it as that many ones and one more, ended by a zero
// but for the last.
var tsStepWidths = [...]uint{5, 8, 11, 15, 32, 64}

// ErrTSPacked is a run that does not hold the samples it should.
var ErrTSPacked = errors.New("time series chunk is corrupt")

// TSCanonical is a value as it is saved: every NaN is the same one.
func TSCanonical(f float64) float64 {
	if math.IsNaN(f) {
		return math.Float64frombits(tsNaNBits)
	}
	return f
}

// Add writes a sample unless the run would then be over limit bits long; the
// first one takes none.
func (p *TSPacked) Add(s TimeSeriesSample, limit uint64) bool {
	s.Value = TSCanonical(s.Value)
	if p.Count == 0 {
		p.Count, p.First, p.Last, p.Lead, p.Trail = 1, s, s, tsNoWindow, tsNoWindow
		return true
	}

	step := s.Timestamp - p.Last.Timestamp
	change := step - p.Step
	size, class := uint(1), 0
	if change != 0 {
		for class < len(tsStepWidths)-1 && change != change<<(64-tsStepWidths[class])>>(64-tsStepWidths[class]) {
			class++
		}
		size = uint(min(class+2, len(tsStepWidths))) + tsStepWidths[class]
	}

	x := math.Float64bits(s.Value) ^ math.Float64bits(p.Last.Value)
	lead, trail, fresh := p.Lead, p.Trail, false
	if x == 0 {
		size++
	} else {
		l, t := uint8(min(bits.LeadingZeros64(x), tsMostLead)), uint8(bits.TrailingZeros64(x))
		// The last window serves again if it covers the bits and wastes
		// less than a new one costs.
		fresh = p.Lead == tsNoWindow || l < lead || t < trail || l+t-lead-trail >= tsNewWindow
		size += 2
		if fresh {
			lead, trail = l, t
			size += tsNewWindow
		}
		size += uint(64 - lead - trail)
	}
	if p.Bits+uint64(size) > limit {
		return false
	}

	if !p.Measure {
		if change == 0 {
			p.put(0, 1)
		} else {
			ones := uint(class + 1)
			p.put(1<<ones-1, uint(min(class+2, len(tsStepWidths))))
			p.put(uint64(change), tsStepWidths[class])
		}
		window := uint(64 - lead - trail)
		switch {
		case x == 0:
			p.put(0, 1)
		case fresh:
			p.put(3, 2)
			p.put(uint64(lead), 5)
			p.put(uint64(window-1), 6)
			p.put(x>>trail, window)
		default:
			p.put(1, 2)
			p.put(x>>trail, window)
		}
	} else {
		p.Bits += uint64(size)
	}
	p.Count++
	p.Last, p.Step, p.Lead, p.Trail = s, step, lead, trail
	return true
}

// put writes the lowest n bits of x.
func (p *TSPacked) put(x uint64, n uint) {
	if n < 64 {
		x &= 1<<n - 1
	}
	at := uint(p.Bits % 64)
	if at == 0 {
		p.Words = append(p.Words, x)
	} else {
		p.Words[len(p.Words)-1] |= x << at
		if at+n > 64 {
			p.Words = append(p.Words, x>>(64-at))
		}
	}
	p.Bits += uint64(n)
}

// tsBitReader reads fields back. Past the end it gives zeros and sets over.
type tsBitReader struct {
	words   []uint64
	at, end uint64
	over    bool
}

func (r *tsBitReader) get(n uint) uint64 {
	if uint64(n) > r.end-r.at {
		r.over, r.at = true, r.end
		return 0
	}
	word, off := r.at/64, uint(r.at%64)
	x := r.words[word] >> off
	if off+n > 64 {
		x |= r.words[word+1] << (64 - off)
	}
	r.at += uint64(n)
	if n < 64 {
		x &= 1<<n - 1
	}
	return x
}

// Samples reads the Count samples back from First, Words and Bits.
func (p *TSPacked) Samples() ([]TimeSeriesSample, error) {
	// A sample after the first takes two bits or more.
	if p.Count < 0 || p.Bits > 64*uint64(len(p.Words)) || p.Count > 0 && uint64(p.Count-1) > p.Bits/2 {
		return nil, ErrTSPacked
	}
	if p.Count == 0 {
		return nil, nil
	}
	r := tsBitReader{words: p.Words, end: p.Bits}
	samples := make([]TimeSeriesSample, 1, p.Count)
	samples[0] = p.First
	at, value := p.First.Timestamp, math.Float64bits(p.First.Value)
	var step int64
	var trail, window uint
	for len(samples) < p.Count {
		if r.get(1) != 0 {
			class := 0
			for class < len(tsStepWidths)-1 && r.get(1) != 0 {
				class++
			}
			width := tsStepWidths[class]
			step += int64(r.get(width)<<(64-width)) >> (64 - width)
		}
		at += step
		if r.get(1) != 0 {
			if r.get(1) != 0 {
				lead := uint(r.get(5))
				window = uint(r.get(6)) + 1
				if lead+window > 64 {
					return nil, ErrTSPacked
				}
				trail = 64 - lead - window
			}
			if window == 0 {
				return nil, ErrTSPacked
			}
			value ^= r.get(window) << trail
		}
		if r.over || at < 0 {
			return nil, ErrTSPacked
		}
		samples = append(samples, TimeSeriesSample{Timestamp: at, Value: math.Float64frombits(value)})
	}
	return samples, nil
}
