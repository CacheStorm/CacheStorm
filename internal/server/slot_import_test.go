package server

import (
	"bufio"
	"context"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/command"
)

// A command the source ran but this node refuses must fail the import: the
// slots would come over without the write otherwise.
func TestSlotImportFailsOnARefusedCommand(t *testing.T) {
	dst := startShardedCluster(t).masters[1]
	im := &slotImport{m: dst.s.slotMoves, mv: &slotMove{}, ctx: context.Background(), tx: command.NewTransaction()}
	k := keyInSlot(t, "refused", 7000)
	word := func(name string, args ...string) peerCommand {
		p := peerCommand{name: name}
		for _, a := range args {
			p.args = append(p.args, []byte(a))
		}
		return p
	}
	if ok, err := im.apply([]peerCommand{word("SELECT", "0"), word("SET", k, "v")}); !ok || err != nil {
		t.Fatalf("a good batch: %v, %v", ok, err)
	}
	for want, cmd := range map[string]peerCommand{
		"'nosuch' received from the source node was rejected: unknown command": word("NOSUCH", k),
		"'lpush' received from the source node was rejected: WRONGTYPE":        word("LPUSH", k, "x"),
		"'restore' received from the source node was rejected: ":               word("RESTORE", k+"2", "0", "junk", "ABSTTL"),
	} {
		if ok, err := im.apply([]peerCommand{cmd}); ok || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, %v", cmd.name, ok, err)
		}
	}
}

// The snapshot is taken in pieces while clients write to all the slots, some
// before their slot is read and some after. Each write must arrive once.
func TestSlotMoveInPiecesUnderWrites(t *testing.T) {
	sc := startShardedCluster(t)
	src, dst := sc.masters[0], sc.masters[1]
	const slots = 24
	var keys []string
	for i := range slots {
		k := keyInSlot(t, "piece", 100+i)
		keys = append(keys, k)
		if got := src.c.str("RPUSH", k, strings.Repeat("x", 300<<10), "0"); got != "2" {
			t.Fatalf("RPUSH: %s", got)
		}
	}
	acked := make([]int, slots)
	var wg sync.WaitGroup
	for w := range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := dialRepl(t, src.s)
			for n := w; ; n += 3 {
				got := c.str("RPUSH", keys[n%slots], strconv.Itoa(acked[n%slots]+1))
				if strings.HasPrefix(got, "ERR:") {
					if !strings.HasPrefix(got, "ERR:MOVED") {
						t.Errorf("RPUSH: %s", got)
					}
					return
				}
				acked[n%slots]++
			}
		}()
	}
	time.Sleep(30 * time.Millisecond)
	id := dst.c.str("CLUSTER", "MIGRATION", "IMPORT", "100", strconv.Itoa(100+slots-1))
	waitMigration(t, dst, id, "completed")
	wg.Wait()
	for i, k := range keys {
		v := dst.c.do("LRANGE", k, "1", "-1")
		if len(v.Array) != acked[i]+1 {
			t.Fatalf("%s has %d elements, %d were acknowledged", k, len(v.Array), acked[i]+1)
		}
		for j := range v.Array {
			if str(v.Array[j]) != strconv.Itoa(j) {
				t.Fatalf("%s: element %d is %s", k, j, str(v.Array[j]))
			}
		}
	}
}

func TestPeerCommand(t *testing.T) {
	const ack = "*4\r\n$7\r\nCLUSTER\r\n$9\r\nsyncslots\r\n$3\r\nACK\r\n$0\r\n\r\n"
	p := &peerConn{br: bufio.NewReader(strings.NewReader("\r\n\n" + ack + "*1\r\n$4\r\nPING\r\n*1\r\n$4\r\nPI"))}
	cmd, err := p.command()
	if err != nil || cmd.size != int64(len(ack)) || strings.Join(cmd.syncSlots(), "|") != "ACK|" {
		t.Fatalf("%+v, %v", cmd, err)
	}
	if cmd, err = p.command(); err != nil || cmd.name != "PING" || cmd.syncSlots() != nil {
		t.Fatalf("%+v, %v", cmd, err)
	}
	if _, err = p.command(); err != io.ErrUnexpectedEOF {
		t.Fatalf("a cut command: %v", err)
	}
	for _, in := range []string{"PING\r\n", "*0\r\n", "*-1\r\n", "*1\r\n$-1\r\n", "*1\r\n$1\r\nabc", "*1\r\n:1\r\n"} {
		p := &peerConn{br: bufio.NewReader(strings.NewReader(in))}
		if cmd, err := p.command(); err == nil {
			t.Errorf("%q: %+v, want an error", in, cmd)
		}
	}
	if got := string(appendSyncSlots(nil, "ACK", "")); !strings.EqualFold(got, ack) {
		t.Errorf("appendSyncSlots: %q", got)
	}
}
