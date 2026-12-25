package persistence

import (
	"encoding/hex"
	"math"
	"testing"

	"github.com/cachestorm/cachestorm/internal/store"
)

// DUMPs of RedisJSON 8.10 documents (encoding version 4, CBOR) taken from
// Redis 8.10.3, with what JSON.GET answers there: typed int arrays of each
// width, maps, every scalar, and float16, bfloat16, float32 and float64
// arrays (FPHA), whose elements Redis prints in their own precision.
var goldenJSONCBOR = [][2]string{
	{"078145e25238df912c0405c34064406b1faa6161d848430102036162d84d44ffff2c016163d84e480100000090eefeff610364d84f50400c600002f2052a400b1c6165a26178f661796671225c0ac3a9616684f5f4f93e00617361671bffa000126168f980006169fb4415af1d78b58c40616a80000f005f679919e066ad2a", `{"a":[1,2,3],"b":[-1,300],"c":[1,-70000],"d":[1,5000000000],"e":{"x":null,"y":"q\"\\\né"},"f":[true,false,1.5,"s"],"g":18446744073709551615,"h":-0.0,"i":1e20,"j":[]}`},
	{"078145e25238df912c040510da000100004acd3df74215502dc2e346000f001629e059b5980c2c", `[0.1,123.5,9999220736.0,-43.3,29056.0]`},
	{"078145e25238df912c04050bd85448cd34cd3e662eff7b000f006b14c63b2bc68039", `[0.3,1.7,0.1,65504.0]`},
	{"078145e25238df912c040513d855509a99993e9a99d93ff9021550cdcccc3d000f001d5b50eae32a11d3", `[0.3,1.7,10000000000.0,0.1]`},
	{"078145e25238df912c040524d8565820000000000000f83f00000000000002409a9999999999b93f48afbc9af2d77a3e000f00a6deea09697e4b2f", `[1.5,2.25,0.1,1e-7]`},
}

func TestDecodeRedisJSONCBOR(t *testing.T) {
	for _, g := range goldenJSONCBOR {
		payload, err := hex.DecodeString(g[0])
		if err != nil {
			t.Fatal(err)
		}
		v, err := DecodeDump(payload)
		if err != nil {
			t.Fatalf("%s: %v", g[1], err)
		}
		j, ok := v.(*store.JSONValue)
		if !ok {
			t.Fatalf("%s: decoded %T", g[1], v)
		}
		if got := j.String(); got != g[1] {
			t.Fatalf("decoded %s, want %s", got, g[1])
		}
	}
}

func TestCBORJSONRejectsMalformed(t *testing.T) {
	for _, bad := range []string{
		"",           // nothing
		"9f01ff",     // indefinite array
		"8201",       // array cut short
		"a10102",     // map key not text
		"4101",       // a lone byte string
		"d8544101",   // f16 array of an odd byte count
		"d9ffff4100", // unknown typed array tag
		"6180",       // invalid UTF-8
		"0102",       // trailing bytes
		"3bffffffffffffffff",
	} {
		b, _ := hex.DecodeString(bad)
		if out, err := cborJSON(b); err == nil {
			t.Fatalf("%s decoded to %v", bad, out)
		}
	}
	deep := make([]byte, 0, 200)
	for range 200 {
		deep = append(deep, 0x81)
	}
	if _, err := cborJSON(append(deep, 0x01)); err == nil {
		t.Fatal("200 nested arrays decoded")
	}
}

// The float16 and bfloat16 conversions agree with each other over every
// value of the type.
// Elements of a bfloat16 array come out with the digits RedisJSON 8.12 gives
// them, whose last one is not always the shortest form's.
func TestTinyBfloat16Elements(t *testing.T) {
	for in, want := range map[float64]string{
		4.819999999999999e-37:  "4.819999999999999e-37",
		-9.199999999999999e-24: "-9.199999999999999e-24",
		6.1000000000000005e-30: "6.1000000000000005e-30",
		1.5:                    "1.5",
		0.1:                    "0.1",
	} {
		bits := uint16(math.Float32bits(float32(in)) >> 16)
		if math.Float32bits(float32(in))&0x8000 != 0 {
			bits++
		}
		j, err := cborJSON([]byte{0xda, 0, 1, 0, 0, 0x42, byte(bits), byte(bits >> 8)})
		if err != nil {
			t.Fatal(err)
		}
		if got := string(store.AppendJSON(nil, j)); got != "["+want+"]" {
			t.Errorf("%v came out as %s", in, got)
		}
	}
}

func TestHalfFloatRoundTrip(t *testing.T) {
	for h := 0; h < 1<<16; h++ {
		u := uint16(h)
		if f := halfToFloat(u); !math.IsNaN(f) && floatToHalf(f) != u {
			t.Fatalf("f16 %#04x -> %v -> %#04x", u, f, floatToHalf(f))
		}
		if f := bf16ToFloat(u); !math.IsNaN(f) && floatToBF16(f) != u {
			t.Fatalf("bf16 %#04x -> %v -> %#04x", u, f, floatToBF16(f))
		}
	}
}
