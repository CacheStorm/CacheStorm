package server

import (
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/names"
)

// nameTraits are the per-name command properties the connection path asks
// about on every command, gathered so one map lookup answers them all.
type nameTraits uint16

const (
	ntWrite nameTraits = 1 << iota
	ntBatchBreak
	ntBlocking
	ntExclusive
	ntUngated
	// ntTallied marks a command a pipeline counts for itself, see
	// batchTally.
	ntTallied
	// ntSoleKey marks a command whose first argument is its only key.
	ntSoleKey
	// ntAllKeys marks a command whose arguments are all keys.
	ntAllKeys
	// ntKeyPairs marks a command whose arguments are keys and values in turn.
	ntKeyPairs
)

var nameTraitTable = func() map[string]nameTraits {
	m := make(map[string]nameTraits)
	for set, bit := range map[*map[string]bool]nameTraits{
		&writeCommands: ntWrite, &batchBreakers: ntBatchBreak, &blockingCommands: ntBlocking,
		&exclusiveWrites: ntExclusive, &ungatedCommands: ntUngated,
	} {
		for name, on := range *set {
			if on {
				m[name] |= bit
			}
		}
	}
	for _, name := range command.PipelineCounted() {
		if !m[name].has(ntBlocking) {
			m[name] |= ntTallied
			if _, ok := command.SoleFirstKey(name, [][]byte{nil}); ok {
				m[name] |= ntSoleKey
			} else if command.AllArgsAreKeys(name, nil) {
				m[name] |= ntAllKeys
			} else if command.PairsOfKeys(name) {
				m[name] |= ntKeyPairs
			}
		}
	}
	return m
}()

// sharedTraits is nameTraitTable for the shared strings the reader gives the
// command names as.
var sharedTraits atomic.Pointer[names.Table[nameTraits]]

func shareNameTraits(all []string) {
	m := make(map[string]nameTraits, len(all))
	for _, name := range all {
		m[name] = nameTraitTable[name]
	}
	sharedTraits.Store(names.New(m))
}

// traitsOfName returns the traits of the canonical command name.
func traitsOfName(name string) nameTraits {
	if t, ok := sharedTraits.Load().Get(name); ok {
		return t
	}
	return nameTraitTable[name]
}

// traits is traitsOfName, faster for the name it was last asked about: a
// pipeline mostly repeats one command.
func (c *Connection) traits(name string) nameTraits {
	if name != c.lastName {
		c.lastName, c.lastTraits = name, traitsOfName(name)
	}
	return c.lastTraits
}

func (t nameTraits) has(bit nameTraits) bool { return t&bit != 0 }

// keyStep is 1 for a command whose arguments are all keys, 2 for one whose
// arguments are keys and values in turn, and 0 for any other. t are the traits
// of name, which are silent about the commands a pipeline does not count.
func (t nameTraits) keyStep(name string) int {
	switch {
	case t.has(ntAllKeys):
		return 1
	case t.has(ntKeyPairs):
		return 2
	case t.has(ntSoleKey | ntTallied):
		return 0
	case command.AllArgsAreKeys(name, nil):
		return 1
	case command.PairsOfKeys(name):
		return 2
	}
	return 0
}
