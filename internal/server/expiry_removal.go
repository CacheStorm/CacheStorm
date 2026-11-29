package server

import (
	"github.com/cachestorm/cachestorm/internal/logger"
	"github.com/cachestorm/cachestorm/internal/store"
)

func (s *Server) recordRemoval(st *store.Store, key string) {
	dbIndex := -1
	for db := 0; db < s.dbs.Count(); db++ {
		if s.dbs.Existing(db) == st {
			dbIndex = db
			break
		}
	}
	if dbIndex < 0 {
		return
	}
	if s.tracker != nil && s.tracker.active() {
		s.tracker.invalidate(0, []string{key})
	}
	if s.repl != nil {
		s.repl.MarkLocalWrite()
	}
	if aof := s.aof(); aof != nil {
		if err := aof.AppendDB(dbIndex, "DEL", [][]byte{[]byte(key)}); err != nil {
			logger.Error().Err(err).Msg("AOF removal append failed")
		} else {
			s.syncRemoval(aof)
		}
	}
	if s.repl != nil {
		s.repl.FeedDelete(st, key)
	}
}

// recordFieldRemoval records the expiry of hash fields as HDEL in the AOF
// and the replication stream, and invalidates tracking clients' caches of
// the key. It is called with the key's shard lock held.
func (s *Server) recordFieldRemoval(st *store.Store, key string, fields []string) {
	s.router.TouchSearchKey(st, key)
	dbIndex := -1
	for db := 0; db < s.dbs.Count(); db++ {
		if s.dbs.Existing(db) == st {
			dbIndex = db
			break
		}
	}
	if dbIndex < 0 {
		return
	}
	if s.tracker != nil && s.tracker.active() {
		s.tracker.invalidate(0, []string{key})
	}
	if s.repl != nil {
		s.repl.MarkLocalWrite()
	}
	if aof := s.aof(); aof != nil {
		for _, f := range fields {
			if err := aof.AppendDB(dbIndex, "HDEL", [][]byte{[]byte(key), []byte(f)}); err != nil {
				logger.Error().Err(err).Msg("AOF field expiry append failed")
			}
		}
		s.syncRemoval(aof)
	}
	if s.repl != nil {
		s.repl.FeedHashFieldDeletes(st, key, fields)
	}
}

// recordMemberRemoval records the expiry of set members as SREM in the AOF
// and the replication stream, one per member as Redis propagates it, and
// invalidates tracking clients' caches of the key. It is called with the
// key's shard lock held.
func (s *Server) recordMemberRemoval(st *store.Store, key string, members []string) {
	dbIndex := -1
	for db := 0; db < s.dbs.Count(); db++ {
		if s.dbs.Existing(db) == st {
			dbIndex = db
			break
		}
	}
	if dbIndex < 0 {
		return
	}
	if s.tracker != nil && s.tracker.active() {
		s.tracker.invalidate(0, []string{key})
	}
	if s.repl != nil {
		s.repl.MarkLocalWrite()
	}
	if aof := s.aof(); aof != nil {
		for _, m := range members {
			if err := aof.AppendDB(dbIndex, "SREM", [][]byte{[]byte(key), []byte(m)}); err != nil {
				logger.Error().Err(err).Msg("AOF member expiry append failed")
			}
		}
		s.syncRemoval(aof)
	}
	if s.repl != nil {
		s.repl.FeedSetMemberDeletes(st, key, members)
	}
}

// withFieldExpiryHooks adds the propagation of hash field and set member
// expiry to h.
func (s *Server) withFieldExpiryHooks(h store.StoreHooks) store.StoreHooks {
	h.OnHashFieldsExpiredLocked = s.recordFieldRemoval
	h.OnSetMembersExpiredLocked = s.recordMemberRemoval
	return h
}
