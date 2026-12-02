package search

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"sort"
	"strconv"
	"strings"
)

// The scorers of RediSearch's ext/default.c. BM25STD is the default; the
// others score the result tree the iterators return for a document as
// RediSearch's do, including TFIDF's and BM25's division by the slop, the
// distance between the terms of an intersection.
var scorerNames = map[string]bool{
	"BM25STD": true, "BM25STD.NORM": true, "BM25STD.TANH": true, "BM25": true,
	"TFIDF": true, "TFIDF.DOCNORM": true, "DISMAX": true, "DOCSCORE": true, "HAMMING": true,
}

// ParseScorer checks a SCORER argument, named exactly as RediSearch
// registers it (BM25STD, not bm25std).
func ParseScorer(name string) (string, error) {
	if !scorerNames[name] {
		return "", errors.New("No such scorer " + name) //nolint:staticcheck // RediSearch's reply text
	}
	return name, nil
}

// DefaultScorer is the scorer a query without SCORER uses.
func DefaultScorer() string { return scorerOf(QueryOptions{}) }

// scorerOf is the scorer a query uses: its SCORER, else the default.
func scorerOf(opts QueryOptions) string {
	if opts.Scorer != "" {
		return opts.Scorer
	}
	if v := configValue("DEFAULT_SCORER"); v != nil && scorerNames[*v] {
		return *v
	}
	return "BM25STD"
}

// bm25stdFamily reports whether the scorer is BM25STD or one of its
// normalisations, which the plain match scores.
func bm25stdFamily(scorer string) bool { return strings.HasPrefix(scorer, "BM25STD") }

// ScoreExplain is a node of EXPLAINSCORE's score explanation, RediSearch's
// RSScoreExplain: a line of text and the lines it is made of.
type ScoreExplain struct {
	Str      string
	Children []*ScoreExplain
}

// explain sets the node's text; a nil node, when no explanation is asked
// for, takes none.
func (x *ScoreExplain) explain(format string, args ...any) {
	if x != nil {
		x.Str = fmt.Sprintf(format, args...)
	}
}

// split gives the node n children to explain an aggregate's.
func (x *ScoreExplain) split(n int) {
	if x != nil {
		x.Children = make([]*ScoreExplain, n)
		for i := range x.Children {
			x.Children[i] = &ScoreExplain{}
		}
	}
}

func (x *ScoreExplain) child(i int) *ScoreExplain {
	if x == nil {
		return nil
	}
	return x.Children[i]
}

// explainParent is RediSearch's strExpCreateParent: a node above x, for
// the scorer's final line.
func explainParent(x *ScoreExplain) *ScoreExplain {
	if x == nil {
		return nil
	}
	return &ScoreExplain{Children: []*ScoreExplain{x}}
}

// score is scorer's score of document d, which the root returned as r,
// and, when x is not nil, the explanation EXPLAINSCORE gives for it, built
// as RediSearch 8.2's ext/default.c builds it.
func (e *scoreEngine) score(scorer string, r *rsResult, d *Document, x *ScoreExplain) (float64, *ScoreExplain) {
	switch scorer {
	case "TFIDF", "TFIDF.DOCNORM":
		norm, what := d.maxFreq(), "max frequency"
		if scorer == "TFIDF.DOCNORM" {
			norm, what = d.length, "length"
		}
		if e.stats.docScore(d) == 0 {
			x.explain("Document score is 0")
			return 0, x
		}
		if norm == 0 {
			x.explain("Document %s is 0", what)
			return 0, x
		}
		raw := e.tfidf(r, x)
		x = explainParent(x)
		slop := e.slop(r, d)
		x.explain("Final TFIDF : words TFIDF %.2f * document score %.2f / norm %d / slop %d", raw, e.stats.docScore(d), norm, slop)
		return e.stats.docScore(d) * raw / float64(norm) / float64(slop), x
	case "BM25":
		raw := e.bm25Legacy(r, x)
		x = explainParent(x)
		slop := e.slop(r, d)
		x.explain("Final BM25 : words BM25 %.2f * document score %.2f / slop %d", raw, e.stats.docScore(d), slop)
		return e.stats.docScore(d) * raw / float64(slop), x
	case "DISMAX":
		// RediSearch's DISMAX leaves the document score out.
		return e.dismax(r, x), x
	case "DOCSCORE":
		x.explain("Document's score is %.2f", e.stats.docScore(d))
		return e.stats.docScore(d), x
	case "HAMMING":
		// The bits that differ between the query's payload and the
		// document's, both of one length.
		if !d.hasPayload || d.payload == "" || len(d.payload) != len(e.payload) || !e.hasPayload {
			x.explain("Payloads provided to scorer vary in length")
			return 0, x
		}
		count := 0
		for i := 0; i < len(d.payload); i++ {
			count += bits.OnesCount8(d.payload[i] ^ e.payload[i])
		}
		result := 1 / float64(count+1)
		x.explain("String length is %d. Bit count is %d. Result is (1 / count + 1) = %.2f", len(d.payload), count, result)
		return result, x
	}
	raw := e.bm25(r, d, x)
	x = explainParent(x)
	x.explain("Final BM25 : words BM25 %.2f * document score %.2f", raw, e.stats.docScore(d))
	return e.stats.docScore(d) * raw, x
}

// tfidfIDF is the IDF TFIDF and BM25 use: logb(1 + N/n), N being the
// size of RediSearch's document table, one more than the documents, and n
// the documents with the term or tag value.
func (e *scoreEngine) tfidfIDF(r *rsResult) float64 {
	n := r.tagDocs
	if n == 0 {
		n = e.stats.termDocs(r.term)
	}
	if n == 0 {
		n = 1
	}
	return math.Logb(float64(float32(1)) + float64(e.stats.Docs+1)/float64(n))
}

func (e *scoreEngine) tfidf(r *rsResult, x *ScoreExplain) float64 {
	switch {
	case r.typ == resTerm:
		idf := e.tfidfIDF(r)
		res := r.weight * float64(r.freq) * idf
		x.explain("(TFIDF %.2f = Weight %.2f * TF %d * IDF %.2f)", res, r.weight, r.freq, idf)
		return res
	case r.typ&(resUnion|resIntersect) != 0:
		ret := 0.0
		x.split(len(r.children))
		for i, c := range r.children {
			ret += e.tfidf(c, x.child(i))
		}
		x.explain("(Weight %.2f * total children TFIDF %.2f)", r.weight, ret)
		return r.weight * ret
	}
	x.explain("(TFIDF %.2f = Weight %.2f * Frequency %d)", r.weight*float64(r.freq), r.weight, r.freq)
	return r.weight * float64(r.freq)
}

// bm25Legacy is the BM25 scorer RediSearch kept beside BM25STD: b 0.5, and
// the average document length where the document's own belongs.
func (e *scoreEngine) bm25Legacy(r *rsResult, x *ScoreExplain) float64 {
	const k1, b = float32(1.2), float32(0.5)
	f := float64(r.freq)
	avg := e.stats.avgLen()
	denom := func() float64 { return f + float64(k1)*(float64(1-b)+float64(b)*avg) }
	switch {
	case r.typ == resTerm:
		idf := e.tfidfIDF(r)
		ret := idf * f / denom()
		// RediSearch 8.10 weighs the term itself too.
		if e.stats.v810 {
			ret = r.weight * idf * f / denom()
		}
		x.explain("(%.2f = Weight %.2f * IDF %.2f * F %d / (F %d + k1 1.2 * (1 - b 0.5 + b 0.5 * Average Len %.2f)))", ret, r.weight, idf, r.freq, r.freq, avg)
		return ret
	case r.typ&(resUnion|resIntersect) != 0:
		ret := 0.0
		x.split(len(r.children))
		for i, c := range r.children {
			ret += e.bm25Legacy(c, x.child(i))
		}
		x.explain("(Weight %.2f * children BM25 %.2f)", r.weight, ret)
		return ret * r.weight
	case f != 0:
		ret := r.weight * f / denom()
		x.explain("(%.2f = Weight %.2f * F %d / (F %d + k1 1.2 * (1 - b 0.5 + b 0.5 * Average Len %.2f)))", ret, r.weight, r.freq, r.freq, avg)
		return ret
	}
	x.explain("Frequency 0 -> value 0")
	return 0
}

// dismax sums an intersection's children and takes a union's best.
func (e *scoreEngine) dismax(r *rsResult, x *ScoreExplain) float64 {
	ret := 0.0
	switch {
	case r.typ&(resIntersect|resUnion) != 0:
		x.split(len(r.children))
		for i, c := range r.children {
			v := e.dismax(c, x.child(i))
			if r.typ&resIntersect != 0 {
				ret += v
			} else {
				ret = max(ret, v)
			}
		}
		x.explain("%.2f = Weight %.2f * children DISMAX %.2f", r.weight*ret, r.weight, ret)
	default:
		ret = float64(r.freq)
		x.explain("DISMAX %.2f = Weight %.2f * Frequency %d", r.weight*ret, r.weight, r.freq)
	}
	return r.weight * ret
}

// maxFreq is the frequency of the document's most frequent term.
func (d *Document) maxFreq() uint32 {
	m := uint32(0)
	for _, tf := range d.terms {
		m = max(m, tf.freq)
	}
	return m
}

// slop is RediSearch's IndexResult_MinOffsetDelta: for an aggregate, over
// each child and the next that have positions, the nearest distance
// between their positions; the square root of the sum of their squares,
// truncated, or the number of children less one when it is 0.
func (e *scoreEngine) slop(r *rsResult, d *Document) int {
	if r.typ&(resUnion|resIntersect) == 0 || len(r.children) <= 1 {
		return 1
	}
	stream := e.idx.wordStream(d)
	dist, num := 0, len(r.children)
	for i := 0; i < num; {
		for i < num && !hasOffsets(r.children[i]) {
			i++
		}
		if i == num {
			break
		}
		v1 := e.offsets(r.children[i], stream)
		i++
		for i < num && !hasOffsets(r.children[i]) {
			i++
		}
		if i == num {
			break
		}
		v2 := e.offsets(r.children[i], stream)
		if len(v1) == 0 || len(v2) == 0 {
			continue
		}
		a, b := 0, 0
		cd := absDelta(v2[0], v1[0])
		for cd > 1 && a < len(v1) && b < len(v2) {
			cd = min(absDelta(v2[b], v1[a]), cd)
			if v2[b] > v1[a] {
				a++
			} else {
				b++
			}
		}
		dist += cd * cd
	}
	if dist == 0 {
		return num - 1
	}
	return int(math.Sqrt(float64(dist)))
}

func absDelta(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}

func hasOffsets(r *rsResult) bool {
	if r.typ == resTerm {
		return r.freq > 0
	}
	for _, c := range r.children {
		if hasOffsets(c) {
			return true
		}
	}
	return false
}

// offsets are the positions, from 1, where a result's terms were recorded
// in the document's text; an aggregate's are its children's, merged.
func (e *scoreEngine) offsets(r *rsResult, stream []streamWord) []int {
	if r.typ != resTerm {
		var out []int
		for _, c := range r.children {
			out = append(out, e.offsets(c, stream)...)
		}
		sort.Ints(out)
		return out
	}
	var out []int
	for _, sw := range stream {
		if e.idx.termAt(r.term, sw) {
			out = append(out, sw.pos)
		}
	}
	return out
}

// normalizeScores applies BM25STD.NORM (each score over the highest) and
// BM25STD.TANH (tanh of the score over BM25STD_TANH_FACTOR).
func normalizeScores(scorer string, hits []Hit) {
	switch scorer {
	case "BM25STD.NORM":
		top := 0.0
		for _, h := range hits {
			top = max(top, h.Score)
		}
		for i := range hits {
			orig := hits[i].Score
			if top > 0 {
				hits[i].Score /= top
			}
			hits[i].Explain.explain("Final BM25STD.NORM: %.2f = Original Score: %.2f / Max Score: %.2f", hits[i].Score, orig, top)
		}
	case "BM25STD.TANH":
		factor := 4.0
		if v := configValue("BM25STD_TANH_FACTOR"); v != nil {
			if f, err := strconv.ParseFloat(*v, 64); err == nil && f >= 1 {
				factor = f
			}
		}
		for i := range hits {
			if x := explainParent(hits[i].Explain); x != nil {
				x.explain("Final Normalized BM25 : tanh(stretch factor 1/%d * Final BM25 %.2f)", int(factor), hits[i].Score)
				hits[i].Explain = x
			}
			hits[i].Score = cTanh(hits[i].Score / factor)
		}
	}
}

// cTanh is glibc's tanh, which rounds differently from math.Tanh in the
// last bit.
func cTanh(x float64) float64 {
	ax := math.Abs(x)
	var z float64
	switch {
	case math.IsNaN(x):
		return x
	case ax >= 22:
		z = 1
	case ax < 0x1p-55:
		return x
	case ax >= 1:
		t := math.Expm1(2 * ax)
		z = 1 - 2/(t+2)
	default:
		t := math.Expm1(-2 * ax)
		z = -t / (t + 2)
	}
	if x < 0 {
		return -z
	}
	return z
}
