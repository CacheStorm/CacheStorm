package command

// lentArgs are the commands that keep of their arguments only copies they
// make. The server gives them the arguments as they lie in the connection's
// read buffer, which holds something else once the pipeline has run. A
// handler added here may keep ArgString, a copy, but not Arg, nor what is
// made of keyView.
var lentArgs = map[string]bool{
	"GET": true, "SET": true, "STRLEN": true, "MGET": true, "MSET": true,
	"INCR": true, "DECR": true, "INCRBY": true, "DECRBY": true,
	"EXISTS": true, "DEL": true, "TYPE": true, "TTL": true, "PTTL": true, "EXPIRE": true,
	"HGET": true, "HSET": true, "HMGET": true, "HGETALL": true, "HDEL": true, "HEXISTS": true, "HLEN": true, "HINCRBY": true,
	"SADD": true, "SREM": true, "SISMEMBER": true, "SCARD": true, "SMEMBERS": true,
	"ZADD": true, "ZREM": true, "ZSCORE": true, "ZINCRBY": true, "ZCARD": true, "ZRANGE": true, "ZRANK": true,
	"LLEN": true, "LRANGE": true, "LPOP": true, "RPOP": true, "LPUSH": true, "RPUSH": true,
	"JSON.SET": true, "JSON.MERGE": true,
}

// LendsArgs reports whether the command called name is one of lentArgs.
func LendsArgs(name string) bool { return lentArgs[CanonicalName(name)] }
