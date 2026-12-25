package command

import (
	"encoding/hex"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// The expected iids were read from the DUMP of streams that Redis filled
// with XADD IDMPAUTO.
func TestContentIID(t *testing.T) {
	pairs := func(kv ...string) []store.StreamField {
		out := make([]store.StreamField, 0, len(kv)/2)
		for i := 0; i < len(kv); i += 2 {
			out = append(out, store.StreamField{Name: kv[i], Value: []byte(kv[i+1])})
		}
		return out
	}
	for _, tc := range []struct {
		pairs []store.StreamField
		want  string
	}{
		{pairs("f", "v"), "6e95729ee727f0814aedffba55730079"},
		{pairs("temperature", "21.5", "sensor", "kitchen-01", "field-with-a-much-longer-name-to-pass-sixteen-bytes", "x"), "cd2a1239b479a56ce1c154c605f8a783"},
		{pairs("a", "1"), "034b44ffc743320ce2cb07999104fc02"},
		{pairs("a", "1", "a", "1"), "7cd8847868842eaf3c2706c3f301a55b"},
		{pairs("ab", "c"), "16a40e6f34744cb4db57cd2b7d195a72"},
		{pairs("a", "bc"), "cd716045a670276ba36d448ef5da2ace"},
		{pairs("f", ""), "7dc0e33b43cbaa233b7b444e09e18e9c"},
		{pairs("", "v"), "c76387c34fe0678eac774a8d61d2eba9"},
		{pairs("sensor", "kitchen-01", "temperature", "21.5"), "785dfc6f7424a0f4b1599df054a9550a"},
		// The pairs' order does not matter.
		{pairs("temperature", "21.5", "sensor", "kitchen-01"), "785dfc6f7424a0f4b1599df054a9550a"},
	} {
		if got := hex.EncodeToString([]byte(contentIID(tc.pairs))); got != tc.want {
			t.Errorf("contentIID(%v) = %s, want %s", tc.pairs, got, tc.want)
		}
	}
}
