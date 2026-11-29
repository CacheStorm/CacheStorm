package command

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// RedisBloom's argument checks in its own order: the key first for the
// t-digest and top-k commands, each value checked as it is read, BF.INSERT's
// and CF.INSERT's own wordings, CF.RESERVE's options looked up in a fixed
// order (unknown ones ignored). A t-digest of one sample answers its
// queries, as RedisBloom 8.10 and 8.12 do. The replies are Redis 8.12.0's.
func TestRedisBloomArgumentOrder(t *testing.T) {
	router := NewRouter()
	RegisterProbabilisticCommands(router)
	RegisterStatsCommands(router)
	st := store.NewStore()
	for _, c := range []struct{ cmd, want string }{
		{"BF.RESERVE b 0.01 100", "+OK\r\n"},
		{"BF.RESERVE b 0 10", "-ERR error rate must be in the range (0.000000, 1.000000)\r\n"},
		{"BF.RESERVE b 0.1 0", "-ERR capacity must be in the range [1, 1073741824]\r\n"},
		{"BF.RESERVE b 0.1 10 EXPANSION 40000", "-ERR expansion must be in the range [0, 32768]\r\n"},
		{"BF.RESERVE n 0 x", "-ERR error rate must be in the range (0.000000, 1.000000)\r\n"},
		{"BF.INSERT n CAPACITY 0 ITEMS a", "-Bad capacity\r\n"},
		{"BF.INSERT n ERROR 2 ITEMS a", "-Bad error rate\r\n"},
		{"BF.INSERT n EXPANSION 40000 ITEMS a", "-Bad expansion\r\n"},
		{"CF.RESERVE c 100 FOO 1", "+OK\r\n"},
		{"CF.RESERVE c 0 MAXITERATIONS 0", "-MAXITERATIONS: value must be in the range [1, 65535]\r\n"},
		{"CF.RESERVE c2 100 MAXITERATIONS 0 BUCKETSIZE 0", "-MAXITERATIONS: value must be in the range [1, 65535]\r\n"},
		{"CF.RESERVE c2 100 EXPANSION x BUCKETSIZE 0", "-BUCKETSIZE: value must be in the range [1, 255]\r\n"},
		{"CF.INSERT c3 CAPACITY 1 ITEMS a", "-Capacity must be in the range [cf-bucket-size * 2, 1073741824]\r\n"},
		{"TOPK.RESERVE k 3", "+OK\r\n"},
		{"TOPK.RESERVE k 0", "-TopK: key already exists\r\n"},
		{"TDIGEST.ADD nokey inf", "-ERR T-Digest: key does not exist\r\n"},
		{"TDIGEST.QUANTILE nokey 2", "-ERR T-Digest: key does not exist\r\n"},
		{"TDIGEST.CREATE t", "+OK\r\n"},
		{"TDIGEST.CREATE t COMPRESSION x", "-ERR T-Digest: key already exists\r\n"},
		{"TDIGEST.ADD t -3 inf x", "-ERR T-Digest: val parameter needs to be a finite number\r\n"},
		{"TDIGEST.ADD t 7", "+OK\r\n"},
		{"TDIGEST.QUANTILE t 2 x", "-ERR T-Digest: quantile should be in [0,1]\r\n"},
		{"TDIGEST.QUANTILE t 0.5", "*1\r\n$1\r\n7\r\n"},
		{"TDIGEST.CDF t 7", "*1\r\n$3\r\n0.5\r\n"},
	} {
		args := strings.Fields(c.cmd)
		var out bytes.Buffer
		ctx := NewContext(strings.ToUpper(args[0]), bytesArgs(args[1:]...), st, resp.NewWriter(&out))
		if err := router.Execute(ctx); err != nil {
			t.Fatalf("%s: %v", c.cmd, err)
		}
		ctx.Writer.Flush()
		if out.String() != c.want {
			t.Errorf("%s = %q, want %q", c.cmd, out.String(), c.want)
		}
	}
}
