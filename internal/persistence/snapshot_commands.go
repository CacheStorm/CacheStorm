package persistence

// SnapshotCommands are the commands a rewritten AOF consists of. A full
// synchronization sends the same commands, and a replica runs no others from
// it, so a command that the rewriter starts to write belongs here too.
func SnapshotCommands() []string {
	return []string{
		"SELECT", "FUNCTION", "RESTORE",
		"SET", "HSET", "HPEXPIREAT", "RPUSH", "SADD", "SPEXPIREAT", "ZADD", "GEOADD", "PEXPIREAT",
		"XGROUP", "XADD", "XSETID", "XCLAIM", "XNACK", "XCFGSET", "XIDMPRECORD",
		"ARMSET", "ARSEEK", "JSON.SET", "TS.CREATE", "TS.ADD",
		"ADDTAG", "TAGLINK", "TAGUNLINK",
		"FT.CREATE", "FT.ADD", "FT.ALIASADD",
	}
}
