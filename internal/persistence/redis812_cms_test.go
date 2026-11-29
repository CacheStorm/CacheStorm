package persistence

import (
	"bytes"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// TestRedis812CMSCellSize: RedisBloom 8.12 saves CMSk-TYPE as encver 1 with
// the cell size; such payloads load, and a sketch goes out as encver 1 only
// when its cell size is not the default, so Redis before 8.12 still loads
// the rest.
func TestRedis812CMSCellSize(t *testing.T) {
	for _, c := range []struct {
		name, payload string
		cellSize      uint8
		count, a, b   uint64
	}{
		// CMS.INITBYDIM cz1 10 3 CELL_SIZE 1, CMS.INCRBY cz1 a 200 b 100
		{"cell size 1", "078108c4a4f9360f1001020a020302412c020105c3191e0600000000c800642005400400c820062000200640110100000011008f5c6c2b1d71cc79", 1, 300, 200, 100},
		// CMS.INITBYDIM cz4 10 3
		{"cell size 4", "078108c4a4f9360f1001020a02030200020405c3094078010000e06b0001000000110046fab9919c2b2667", 4, 0, 0, 0},
	} {
		v, err := DecodeDump(mustHex(t, c.payload))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		m := v.(*store.CMSValue)
		if m.CellSize != c.cellSize || m.Width != 10 || m.Depth != 3 || m.Count != c.count ||
			m.Query([]byte("a")) != c.a || m.Query([]byte("b")) != c.b {
			t.Fatalf("%s: loaded %dx%d size %d count %d a %d b %d", c.name, m.Width, m.Depth, m.CellSize, m.Count, m.Query([]byte("a")), m.Query([]byte("b")))
		}
		out, err := EncodeDump(m)
		if err != nil {
			t.Fatal(err)
		}
		// The module id's low ten bits are the encver.
		encver := byte(1)
		if c.cellSize == store.CMSDefaultCellSize {
			encver = 0
		}
		if !bytes.HasPrefix(out, []byte{rdbTypeModule2, 0x81, 0x08, 0xc4, 0xa4, 0xf9, 0x36, 0x0f, 0x10, encver}) {
			t.Fatalf("%s: encoded as % x", c.name, out[:10])
		}
		back, err := DecodeDump(out)
		if err != nil {
			t.Fatal(err)
		}
		if b := back.(*store.CMSValue); b.CellSize != c.cellSize || !bytes.Equal(b.Cells, m.Cells) || b.Count != m.Count {
			t.Fatalf("%s: round trip lost the sketch", c.name)
		}
	}
	// A cell size RedisBloom refuses.
	bad := mustHex(t, "078108c4a4f9360f1001020a020302412c020105c3191e0600000000c800642005400400c820062000200640110100000011008f5c6c2b1d71cc79")
	bad[17] = 3
	if _, err := DecodeDump(bad); err == nil {
		t.Fatal("cell size 3 loaded")
	}
}
