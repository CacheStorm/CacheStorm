package server

import "github.com/cachestorm/cachestorm/internal/command"

// nameTraits are the per-name command properties the connection path asks
// about on every command, gathered so one map lookup answers them all.
type nameTraits uint8

const (
	ntWrite nameTraits = 1 << iota
	ntBatchBreak
	ntBlocking
	ntExclusive
	ntUngated
	// ntTallied marks a command a pipeline counts for itself, see
	// batchTally.
	ntTallied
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
		}
	}
	return m
}()

func traitsOfName(name string) nameTraits { return nameTraitTable[name] }

// traits returns the traits of the canonical command name, remembering the
// last name asked about: a pipeline mostly repeats one command.
func (c *Connection) traits(name string) nameTraits {
	return traitsIn(&c.dispatch, name)
}

// traitsIn is traitsOfName through what d remembers, when there is a d.
func traitsIn(d *command.Dispatch, name string) nameTraits {
	if d == nil {
		return traitsOfName(name)
	}
	if name != d.TraitName {
		d.TraitName, d.Traits = name, uint8(traitsOfName(name))
	}
	return nameTraits(d.Traits)
}

func (t nameTraits) has(bit nameTraits) bool { return t&bit != 0 }
