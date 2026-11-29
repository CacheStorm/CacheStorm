package command

import (
	"math/bits"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/store"
)

// streamStatsEnabled is the stream-stats config (Redis 8.12), default no.
var streamStatsEnabled atomic.Bool

var streamDistribNames = [3]string{
	"stream_distrib_streams_cgroups",
	"stream_distrib_cgroups_pel",
	"stream_distrib_cgroups_consumers",
}

// streamDistribBin is Redis' bin of a value: 0 for 0, otherwise
// floor(log2(value)) + 1, as the keysizes histograms bin.
func streamDistribBin(v int) int {
	if v <= 0 {
		return 0
	}
	return bits.Len(uint(v))
}

// streamsInfo is Redis 8.12's INFO Streams section. It is empty unless
// stream-stats is on; then each database with streams gets base-2
// histograms of the consumer groups per stream, and the pending entries and
// consumers per group. Redis keeps them up to date as commands run, and
// after a runtime enable counts a stream only once a group command touches
// it; CacheStorm counts every stream when INFO asks, so the figures are
// whole from the start.
func streamsInfo(ctx *Context) string {
	var sb strings.Builder
	sb.WriteString("# Streams\r\n")
	if streamStatsEnabled.Load() {
		ctx.databases().ForEach(func(index int, s *store.Store) {
			var hist [3][store.KeysizeBins]int64
			any := false
			err := s.ForEachLive(func(_ string, e *store.Entry) error {
				st, ok := e.Value.(*store.StreamValue)
				if !ok {
					return nil
				}
				any = true
				st.RLock()
				hist[0][min(streamDistribBin(len(st.Groups)), store.KeysizeBins-1)]++
				for _, g := range st.Groups {
					g.RLock()
					hist[1][min(streamDistribBin(len(g.Pending)), store.KeysizeBins-1)]++
					hist[2][min(streamDistribBin(len(g.Consumers)), store.KeysizeBins-1)]++
					g.RUnlock()
				}
				st.RUnlock()
				return nil
			})
			if err != nil || !any {
				return
			}
			for m, name := range streamDistribNames {
				// A row with no sample is left out, as Redis leaves it.
				first := true
				for b, n := range hist[m] {
					if n == 0 {
						continue
					}
					if first {
						sb.WriteString("db" + strconv.Itoa(index) + "_" + name + ":")
					} else {
						sb.WriteByte(',')
					}
					first = false
					sb.WriteString(keysizeLabels[b] + "=" + strconv.FormatInt(n, 10))
				}
				if !first {
					sb.WriteString("\r\n")
				}
			}
		})
	}
	sb.WriteString("\r\n")
	return sb.String()
}
