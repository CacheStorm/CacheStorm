package command

import (
	"errors"
	"math/rand/v2"
	"strings"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/hashslot"
)

// A server outside a cluster can count what a cluster would refuse, so that
// an application is checked before it moves to one: keys of one command,
// transaction or script in several slots, databases other than 0, SORT
// patterns that reach other slots and scripts marked no-cluster. INFO shows
// the count as cluster_incompatible_ops. cluster-compatibility-sample-ratio
// is the share of commands looked at, in percent; 0 turns it off.
var (
	clusterCompatRatio     atomic.Int64
	clusterIncompatibleOps atomic.Int64
)

func noteClusterIncompatible() { clusterIncompatibleOps.Add(1) }

func sampleClusterCompat() bool {
	return rand.Int64N(100) < clusterCompatRatio.Load()
}

// clusterCompatSampling reports whether this server counts at all.
func (ctx *Context) clusterCompatSampling() bool {
	return clusterCompatRatio.Load() != 0 && ctx.clusterState() == nil
}

// Context.compatSlot is the slot of the running command plus one, for the
// commands that it runs as a script, or one of these.
const (
	compatOff    = 0  // not looked at, or counted already
	compatNoSlot = -1 // no key so far
)

// checkClusterCompat looks at the command in ctx, if it is in the sample.
func checkClusterCompat(ctx *Context) {
	ctx.compatSlot = compatOff
	cmds, ok := commandsToRun(ctx)
	if !ok || !sampleClusterCompat() {
		return
	}
	slot, same := slotOfKeys(cmds)
	switch {
	case !same:
		noteClusterIncompatible()
	case slot < 0:
		ctx.compatSlot = compatNoSlot
	default:
		ctx.compatSlot = slot + 1
	}
}

// compatCheck looks at a command of a script. The script counts once at most.
func (s *scriptRun) compatCheck(name string, args [][]byte) {
	if s.compatSlot == compatOff {
		return
	}
	slot, same := slotOfKeys([]queuedCommand{{cmd: name, args: args}})
	switch {
	case !same:
	case slot < 0 || s.crossSlot || s.compatSlot == slot+1:
		return
	case s.compatSlot == compatNoSlot:
		s.compatSlot = slot + 1
		return
	}
	noteClusterIncompatible()
	s.compatSlot = compatOff
}

// patternSlot returns the slot of every key that a pattern of SORT can name,
// or -1 when they are not all in one: the part that is hashed must not
// depend on what takes the place of the '*'.
func patternSlot(pattern string) int {
	if keyPart, _, ok := strings.Cut(pattern, "->"); ok {
		pattern = keyPart
	}
	star := strings.IndexByte(pattern, '*')
	if star < 0 {
		return hashslot.Key(pattern)
	}
	open := strings.IndexByte(pattern, '{')
	if open < 0 || star < open {
		return -1
	}
	size := strings.IndexByte(pattern[open+1:], '}')
	if size <= 0 || star < open+1+size {
		return -1
	}
	return hashslot.Key(pattern)
}

// sortPatternSlotCheck is for the pattern of a SORT option, BY or GET. A
// cluster refuses one that can name keys outside the slot of the sorted key;
// another server counts it.
func sortPatternSlotCheck(ctx *Context, key, pattern, option string) error {
	inCluster := ctx.clusterRefuses()
	if !inCluster && !ctx.clusterCompatSampling() || patternSlot(pattern) == hashslot.Key(key) {
		return nil
	}
	if inCluster {
		return errors.New("ERR " + option + " option of SORT denied in Cluster mode when keys formed by the pattern may be in different slots.")
	}
	if sampleClusterCompat() {
		noteClusterIncompatible()
	}
	return nil
}
