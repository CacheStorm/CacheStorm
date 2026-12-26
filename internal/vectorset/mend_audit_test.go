package vectorset

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestMendAvoidsUpperLevelSelfLoopAndDeletePanic(t *testing.T) {
	f32Raw := func(vals ...float32) []byte {
		b := make([]byte, len(vals)*4)
		for i, v := range vals {
			binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(v))
		}
		return b
	}
	makeParams := func(id uint64, links [][]uint64) []uint64 {
		level := uint64(len(links) - 1)
		p := []uint64{id, (1 << 24) | level}
		for _, lv := range links {
			p = append(p, uint64(len(lv)), 8)
			p = append(p, lv...)
			p = append(p, 0)
		}
		return append(p, uint64(math.Float32bits(1.0)))
	}

	ix := New(2, QuantNone, 4)
	nA, err := ix.Load(f32Raw(1, 0), makeParams(1, [][]uint64{{}, {3}}), "A")
	if err != nil {
		t.Fatal(err)
	}
	nC, err := ix.Load(f32Raw(0.1, 0.99), makeParams(2, [][]uint64{{3}}), "C")
	if err != nil {
		t.Fatal(err)
	}
	nB, err := ix.Load(f32Raw(0, 1), makeParams(3, [][]uint64{{2}, {1}}), "B")
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.FinishLoad(); err != nil {
		t.Fatal(err)
	}
	res, _ := ix.Search([]float32{1, 0}, 3, nil, 0)
	if len(res) != 3 {
		t.Fatalf("search returned %d nodes, want 3", len(res))
	}
	for _, node := range []*Node{nA, nB, nC} {
		for _, nb := range ix.Links(node, 0) {
			if nb == node {
				t.Fatalf("node %v has self-loop on level 0", node.Value)
			}
		}
	}
	ix.Delete(nB)
	_ = ix.Links(nC, 0)
	res2, _ := ix.Search([]float32{1, 0}, 3, nil, 0)
	if len(res2) != 2 {
		t.Fatalf("after delete search returned %d nodes, want 2", len(res2))
	}
}

func TestQuantBinDistanceMasksTrailingPaddingBits(t *testing.T) {
	ix := New(4, QuantBin, 4)
	dirty := make([]byte, 8)
	binary.LittleEndian.PutUint64(dirty, ^uint64(0))
	params := []uint64{1, 1 << 24, 0, 8, 0, uint64(math.Float32bits(1.0))}
	if _, err := ix.Load(dirty, params, "dirty"); err != nil {
		t.Fatal(err)
	}
	if err := ix.FinishLoad(); err != nil {
		t.Fatal(err)
	}
	if _, d := ix.Search([]float32{1, 1, 1, 1}, 1, nil, 0); d[0] != 0 {
		t.Fatalf("identical QuantBin distance = %g, want 0", d[0])
	}
	if _, d := ix.Search([]float32{-1, -1, -1, -1}, 1, nil, 0); d[0] != 2 {
		t.Fatalf("opposite QuantBin distance = %g, want 2", d[0])
	}
}
