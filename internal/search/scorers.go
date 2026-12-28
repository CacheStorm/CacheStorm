package search

import (
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strconv"
)

// The names a SCORER argument takes, in capitals only.
const (
	scorerBM25Std    = "BM25STD"
	scorerBM25Norm   = "BM25STD.NORM"
	scorerBM25Tanh   = "BM25STD.TANH"
	scorerBM25       = "BM25"
	scorerTFIDF      = "TFIDF"
	scorerTFIDFByLen = "TFIDF.DOCNORM"
	scorerDisMax     = "DISMAX"
	scorerDocScore   = "DOCSCORE"
	scorerHamming    = "HAMMING"
)

var scorerNames = []string{
	scorerBM25Std, scorerBM25Norm, scorerBM25Tanh, scorerBM25,
	scorerTFIDF, scorerTFIDFByLen, scorerDisMax, scorerDocScore, scorerHamming,
}

// ParseScorer checks a SCORER argument.
func ParseScorer(name string) (string, error) {
	if !slices.Contains(scorerNames, name) {
		return "", CodedError("SEARCH_QUERY_BAD ", "No such scorer "+name)
	}
	return name, nil
}

// DefaultScorer is the scorer of a query without SCORER.
func DefaultScorer() string { return scorerOf(QueryOptions{}) }

func scorerOf(opts QueryOptions) string {
	if opts.Scorer != "" {
		return opts.Scorer
	}
	if v := configValue("DEFAULT_SCORER"); v != nil && *v != "" {
		return *v
	}
	return scorerBM25Std
}

// ScoreExplain is a line of EXPLAINSCORE's explanation and the lines it
// rests on.
type ScoreExplain struct {
	Str      string
	Children []*ScoreExplain
}

// figure is a number in an explanation, with two decimals.
type figure float64

func (f figure) String() string {
	v := float64(f)
	switch {
	case math.IsInf(v, 1):
		return "inf"
	case math.IsInf(v, -1):
		return "-inf"
	case v != v && math.Signbit(v):
		return "-nan"
	case v != v:
		return "nan"
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// explainf is Sprintf with figures for the float64s.
func explainf(format string, args ...any) string {
	for i, a := range args {
		if v, ok := a.(float64); ok {
			args[i] = figure(v)
		}
	}
	return fmt.Sprintf(format, args...)
}

// under puts a line above x.
func (x *ScoreExplain) under(line string) *ScoreExplain {
	return &ScoreExplain{Str: line, Children: []*ScoreExplain{x}}
}

// measure is how a scorer rates what a query matched in a document: the
// value of a single match, and the line that explains it. A group of
// matches is its weight times the sum of theirs.
type measure interface {
	value(r *match, d *Document) float64
	join(group *match, sum, v float64) float64
	line(r *match, d *Document, value float64) string
	groupLine(weight, inner float64) string
}

// score is what scorer gives document d, for which the query matched r. The
// explanation is nil unless explain is set. This runs for every document a
// query finds, so what only an explanation needs is made when there is one.
func (e *scoreEngine) score(scorer string, r *match, d *Document, explain bool) scored {
	own := e.stats.docScore(d)
	switch scorer {
	case scorerDocScore:
		if explain {
			return explained(own, nil, "Document's score is %v", own)
		}
		return scored{score: own}
	case scorerHamming:
		diff, ok := payloadDistance(d, e.payload, e.hasPayload)
		if !ok {
			if explain {
				return explained(0, nil, "Payloads provided to scorer vary in length")
			}
			return scored{}
		}
		v := 1 / float64(diff+1)
		if explain {
			return explained(v, nil, "String length is %d. Bit count is %d. Result is (1 / count + 1) = %v", len(e.payload), diff, v)
		}
		return scored{score: v}
	case scorerDisMax:
		v, x := rate(occurrences{}, r, d, explain)
		return scored{v, x}
	case scorerTFIDF, scorerTFIDFByLen:
		norm, what := d.maxFreq, "max frequency"
		if scorer == scorerTFIDFByLen {
			norm, what = d.length, "length"
		}
		if own == 0 || norm == 0 {
			switch {
			case !explain:
				return scored{}
			case own == 0:
				return explained(0, nil, "Document score is 0")
			}
			return explained(0, nil, "Document %s is 0", what)
		}
		words, x := rate(rarity{e: e}, r, d, explain)
		v := own * words / float64(norm)
		if v < 0 {
			if explain {
				return explained(0, x, "TFIDF score of %v is smaller than minimum score %v", v, 0.0)
			}
			return scored{}
		}
		apart := e.spread(r, d)
		if explain {
			return explained(v/float64(apart), x, "Final TFIDF : words TFIDF %v * document score %v / norm %d / slop %d", words, own, norm, apart)
		}
		return scored{score: v / float64(apart)}
	case scorerBM25:
		words, x := rate(saturation{e: e, avg: e.stats.avgLen()}, r, d, explain)
		v := own * words
		if v < 0 {
			if explain {
				return explained(0, x, "BM25 score of %v is smaller than minimum score %v", words, v)
			}
			return scored{}
		}
		apart := e.spread(r, d)
		if explain {
			return explained(v/float64(apart), x, "Final BM25 : words BM25 %v * document score %v / slop %d", words, own, apart)
		}
		return scored{score: v / float64(apart)}
	}
	words, x := rate(okapi{avg: e.stats.avgLen()}, r, d, explain)
	if explain {
		return explained(own*words, x, "Final BM25 : words BM25 %v * document score %v", words, own)
	}
	return scored{score: own * words}
}

// explained is the score v with the line that explains it, above that of the
// matches' rating when it is made of one.
func explained(v float64, parts *ScoreExplain, format string, args ...any) scored {
	line := explainf(format, args...)
	if parts == nil {
		return scored{v, &ScoreExplain{Str: line}}
	}
	return scored{v, parts.under(line)}
}

// rate follows a result down to its single matches and adds their values
// up.
func rate[M measure](m M, r *match, d *Document, explain bool) (float64, *ScoreExplain) {
	if !explain {
		return worth(m, r, d), nil
	}
	if !r.group() {
		v := m.value(r, d)
		return v, &ScoreExplain{Str: m.line(r, d, v)}
	}
	x := &ScoreExplain{Children: make([]*ScoreExplain, 0, len(r.children))}
	inner := 0.0
	for _, c := range r.children {
		v, part := rate(m, c, d, true)
		inner = m.join(r, inner, v)
		x.Children = append(x.Children, part)
	}
	x.Str = m.groupLine(r.weight, inner)
	return r.weight * inner, x
}

// worth is rate without the explanation.
func worth[M measure](m M, r *match, d *Document) float64 {
	if !r.group() {
		return m.value(r, d)
	}
	inner := 0.0
	for _, c := range r.children {
		inner = m.join(r, inner, worth(m, c, d))
	}
	return r.weight * inner
}

// adding is how all measures but one join the values of a group's matches.
type adding struct{}

func (adding) join(_ *match, sum, v float64) float64 { return sum + v }

// okapi is BM25 as BM25STD has it: rare terms count more, repeating one
// counts less each time, and long documents count less.
type okapi struct {
	adding
	avg float64
}

// BM25's constants: how soon repetition stops counting, and how much the
// document's length does.
// They are in single precision, as in Redis, whose scores show it.
var (
	bm25K1     = float64(float32(1.2))
	bm25K1Plus = float64(float32(1.2) + 1)
)

const bm25B = 0.75

// okapiValue is BM25 for one term.
func okapiValue(weight, idf, f float64, length uint32, avg float64) float64 {
	return weight * idf * f * bm25K1Plus / (f + bm25K1*(1-bm25B+bm25B*float64(length)/avg))
}

// input is the name, IDF and frequency of what a match counts as: a term
// its own, a match of any document that of a term they all have. A match
// that is neither, such as a number's, has no part in the score.
func (okapi) input(r *match) (name string, idf, f float64, ok bool) {
	switch {
	case r.kind == matchTerm:
		return r.term, r.idf, float64(r.freq), true
	case r.kind == matchAny && r.freq != 0 && r.weight != 0:
		return "*", 1, float64(r.freq), true
	}
	return "", 0, 0, false
}

func (m okapi) value(r *match, d *Document) float64 {
	_, idf, f, ok := m.input(r)
	if !ok {
		return 0
	}
	return okapiValue(r.weight, idf, f, d.length, m.avg)
}

func (m okapi) line(r *match, d *Document, value float64) string {
	name, idf, f, ok := m.input(r)
	if !ok {
		return "Irrelevant token -> score is 0"
	}
	return explainf("%s: (%v = Weight %v * IDF %v * (F %v * (k1 1.2 + 1)) / (F %v + k1 1.2 * (1 - b 0.75 + b 0.75 * Doc Len %d / Average Doc Len %v)))",
		name, value, r.weight, idf, f, f, d.length, m.avg)
}

func (okapi) groupLine(weight, inner float64) string { return bm25GroupLine(weight, inner) }

func bm25GroupLine(weight, inner float64) string {
	return explainf("(Weight %v * children BM25 %v)", weight, inner)
}

// saturation is the older BM25: another IDF, and the average length alone
// where BM25STD has the document's own over it.
type saturation struct {
	adding
	e   *scoreEngine
	avg float64
}

func (m saturation) value(r *match, _ *Document) float64 {
	v, f := r.weight, float64(r.freq)
	if r.kind == matchTerm {
		v *= m.e.rarityOf(r)
	}
	return v * f / (f + bm25K1*(0.5+0.5*m.avg))
}

func (m saturation) line(r *match, _ *Document, value float64) string {
	if r.freq == 0 {
		return "Frequency 0 -> value 0"
	}
	idf := ""
	if r.kind == matchTerm {
		idf = explainf("IDF %v * ", m.e.rarityOf(r))
	}
	return explainf("(%v = Weight %v * %sF %d / (F %d + k1 1.2 * (1 - b 0.5 + b 0.5 * Average Len %v)))",
		value, r.weight, idf, r.freq, r.freq, m.avg)
}

func (saturation) groupLine(weight, inner float64) string { return bm25GroupLine(weight, inner) }

// rarity is TF-IDF: a term counts as often as it occurs, the more the
// fewer documents have it.
type rarity struct {
	adding
	e *scoreEngine
}

func (m rarity) value(r *match, _ *Document) float64 {
	v := r.weight * float64(r.freq)
	if r.kind == matchTerm {
		v *= m.e.rarityOf(r)
	}
	return v
}

func (m rarity) line(r *match, _ *Document, value float64) string {
	if r.kind == matchTerm {
		return explainf("(TFIDF %v = Weight %v * TF %d * IDF %v)", value, r.weight, r.freq, m.e.rarityOf(r))
	}
	return explainf("(TFIDF %v = Weight %v * Frequency %d)", value, r.weight, r.freq)
}

func (rarity) groupLine(weight, inner float64) string {
	return explainf("(Weight %v * total children TFIDF %v)", weight, inner)
}

// occurrences is DISMAX, which counts them; a union is worth its best
// match.
type occurrences struct{}

func (occurrences) join(group *match, sum, v float64) float64 {
	if group.kind == matchOne {
		return max(sum, v)
	}
	return sum + v
}

func (occurrences) value(r *match, _ *Document) float64 { return r.weight * float64(r.freq) }

func (occurrences) line(r *match, _ *Document, value float64) string {
	return explainf("DISMAX %v = Weight %v * Frequency %d", value, r.weight, r.freq)
}

func (occurrences) groupLine(weight, inner float64) string {
	return explainf("%v = Weight %v * children DISMAX %v", weight*inner, weight, inner)
}

// rarityOf is the IDF of TFIDF and BM25: the whole part of the base 2
// logarithm of how many times over the documents hold those with the term,
// and one more.
func (e *scoreEngine) rarityOf(r *match) float64 {
	return math.Logb(1 + float64(e.stats.Docs+1)/float64(max(r.holders, 1)))
}

// spread is how far apart the matches of a group lie in the document, at
// least 1: the root of the squared distances from each to the next, taken
// where they come closest. Matches without a place in the text, such as a
// number's or a tag's, do not count, unless none has one or they all fall
// together: then it is one less than the group's size.
func (e *scoreEngine) spread(r *match, d *Document) int {
	if len(r.children) < 2 {
		return 1
	}
	sum := 0
	e.last = e.last[:0]
	for _, c := range r.children {
		e.near = e.positions(c, d, e.near[:0])
		if len(e.near) == 0 {
			continue
		}
		if len(e.last) > 0 {
			gap := closest(e.last, e.near)
			sum += gap * gap
		}
		e.last, e.near = e.near, e.last
	}
	if sum == 0 {
		return len(r.children) - 1
	}
	return int(math.Sqrt(float64(sum)))
}

// closest is the least distance between a number of a and one of b, both
// sorted. Neighbors are as close as two words get, so the search ends there;
// one word in both lists counts as 0 if it is met first.
func closest(a, b []int) int {
	best := math.MaxInt32
	for best > 1 && len(a) > 0 && len(b) > 0 {
		if a[0] < b[0] {
			best, a = min(best, b[0]-a[0]), a[1:]
		} else {
			best, b = min(best, a[0]-b[0]), b[1:]
		}
	}
	return best
}

// positions appends to out the places in the document's text, from 1 and in
// order, where the terms of a result stand.
func (e *scoreEngine) positions(r *match, d *Document, out []int) []int {
	switch {
	case r.group():
		from := len(out)
		for _, c := range r.children {
			out = e.positions(c, d, out)
		}
		if len(r.children) > 1 {
			slices.Sort(out[from:])
		}
	case r.kind == matchTerm && !r.isTag && r.term != "":
		out = d.terms.positions(int(r.at), out)
	}
	return out
}

// payloadDistance counts the bits in which the document's payload and the
// query's differ; ok is false when they cannot be compared.
func payloadDistance(d *Document, payload string, given bool) (n int, ok bool) {
	own, has := d.Payload()
	if !given || !has || len(own) != len(payload) || payload == "" {
		return 0, false
	}
	for i := range len(payload) {
		n += bits.OnesCount8(own[i] ^ payload[i])
	}
	return n, true
}

// normalizeScores turns BM25STD's scores into BM25STD.NORM's, shares of
// the best one, or BM25STD.TANH's, which lie between -1 and 1.
func normalizeScores(scorer string, hits []Hit) {
	switch scorer {
	case scorerBM25Norm:
		best := 0.0
		for i := range hits {
			if hits[i].Score > best {
				best = hits[i].Score
			}
		}
		for i := range hits {
			h := &hits[i]
			was := h.Score
			if best != 0 {
				h.Score = was / best
			}
			if h.Explain != nil {
				h.Explain = &ScoreExplain{
					Str:      explainf("Final BM25STD.NORM: %v = Original Score: %v / Max Score: %v", h.Score, was, best),
					Children: h.Explain.Children,
				}
			}
		}
	case scorerBM25Tanh:
		factor := configInt("BM25STD_TANH_FACTOR", 4)
		for i := range hits {
			h := &hits[i]
			was := h.Score
			h.Score = tanh(was * (1 / float64(factor)))
			if h.Explain != nil {
				h.Explain = h.Explain.under(explainf("Final Normalized BM25 : tanh(stretch factor 1/%d * Final BM25 %v)", factor, was))
			}
		}
	}
}

// tanh is computed from e^2x - 1, which keeps the digits of a small x: as
// 1 - 2/(e^2x + 1) from 1 on, and below as (1 - e^-2x) / (1 + e^-2x).
func tanh(x float64) float64 {
	switch {
	case x < 0:
		return -tanh(-x)
	case x >= 1:
		return 1 - 2/(math.Expm1(2*x)+2)
	}
	m := math.Expm1(-2 * x)
	return -m / (m + 2)
}
