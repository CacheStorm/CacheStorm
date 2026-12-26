package store

import "testing"

// Values from XINFO GROUPS of Redis 8.12; -1 is a nil lag.
func TestGroupLag(t *testing.T) {
	for _, c := range []struct {
		name            string
		deleted         []StreamID
		last            string
		read, lag, next int64 // next is the counter after entry 4-0
	}{
		{"from the start", nil, "0-0", EntriesReadInvalid, 5, EntriesReadInvalid},
		{"at the first", nil, "1-0", EntriesReadInvalid, 4, EntriesReadInvalid},
		{"inside, not counted", nil, "3-0", EntriesReadInvalid, -1, EntriesReadInvalid},
		{"inside, counted", nil, "3-0", 3, 2, 4},
		{"at the last", nil, "5-0", EntriesReadInvalid, 0, EntriesReadInvalid},
		{"deleted ahead", []StreamID{{Ms: 4}}, "3-0", 3, -1, EntriesReadInvalid},
		{"deleted behind", []StreamID{{Ms: 2}}, "3-0", 3, 2, 4},
		{"first deleted", []StreamID{{Ms: 1}}, "0-0", 0, 4, EntriesReadInvalid},
		{"all deleted", []StreamID{{Ms: 1}, {Ms: 2}, {Ms: 3}, {Ms: 4}, {Ms: 5}}, "0-0", 0, 0, 0},
	} {
		v := NewStreamValue(0)
		for ms := uint64(1); ms <= 5; ms++ {
			if _, err := v.Add(StreamID{Ms: ms}.String(), map[string][]byte{"f": []byte("v")}); err != nil {
				t.Fatal(err)
			}
		}
		v.DeleteIDs(c.deleted)
		g := &ConsumerGroup{LastID: c.last, EntriesRead: c.read}
		lag, ok := v.groupLagLocked(g)
		if !ok {
			lag = -1
		}
		if lag != c.lag {
			t.Errorf("%s: lag %d, want %d", c.name, lag, c.lag)
		}
		if v.Len() == 0 {
			continue // nothing left to deliver
		}
		before := g.EntriesRead
		v.advanceGroupLocked(g, StreamID{Ms: 4})
		if c.last == "5-0" {
			if g.LastID != "5-0" || g.EntriesRead != before {
				t.Errorf("%s: went back to %s", c.name, g.LastID)
			}
		} else if g.EntriesRead != c.next || g.LastID != "4-0" {
			t.Errorf("%s: %d read at %s, want %d", c.name, g.EntriesRead, g.LastID, c.next)
		}
	}
}
