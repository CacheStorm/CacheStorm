package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/cachestorm/cachestorm/internal/config"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// feedConn is a client without a socket: it hands the server the same
// pipeline until its commands are used up and drops the replies.
type feedConn struct {
	net.Conn
	batch []byte
	// batches, when there are any, are sent in turn in place of batch.
	batches [][]byte
	rest    []byte
	left    int
	// failed is the first error reply.
	failed string
}

func (c *feedConn) Read(p []byte) (int, error) {
	if len(c.rest) == 0 {
		if c.left == 0 {
			return 0, io.EOF
		}
		c.left--
		c.rest = c.batch
		if n := len(c.batches); n > 0 {
			c.rest = c.batches[c.left%n]
		}
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func (c *feedConn) Write(p []byte) (int, error) {
	if i := bytes.Index(p, []byte("-")); i >= 0 && c.failed == "" {
		c.failed = string(p[i:])
	}
	return len(p), nil
}
func (c *feedConn) Close() error                     { return nil }
func (c *feedConn) RemoteAddr() net.Addr             { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }
func (c *feedConn) LocalAddr() net.Addr              { return c.RemoteAddr() }
func (c *feedConn) SetDeadline(time.Time) error      { return nil }
func (c *feedConn) SetReadDeadline(time.Time) error  { return nil }
func (c *feedConn) SetWriteDeadline(time.Time) error { return nil }

// BenchmarkCommandCost is what a command costs the server without its share of
// the socket calls: pipelines of 16 commands over 1,000 keys, from the bytes
// a client sends to the bytes of the reply.
func BenchmarkCommandCost(b *testing.B) {
	defer func(check func(*Connection)) { checkFollowed = check }(checkFollowed)
	checkFollowed, resp.SpoilReturnedArgs = nil, false
	defer func() { resp.SpoilReturnedArgs = true }()
	cfg := &config.Config{}
	cfg.Server.Bind = "127.0.0.1"
	srv, err := New(cfg)
	if err != nil {
		b.Fatal(err)
	}
	if err := srv.Start(context.Background()); err != nil {
		b.Fatal(err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()
	for i := range 16 {
		if err := srv.store.Set(fmt.Sprintf("key:%012d", i*61), &store.StringValue{Data: []byte("xxxxxxxxxxxxxxxx")}, store.SetOptions{}); err != nil {
			b.Fatal(err)
		}
	}
	const depth = 16
	run := func(b *testing.B, n int, cmd func(i int) []string) {
		var batch []byte
		for i := range depth {
			batch = append(batch, encodeArgs(cmd(i)...)...)
		}
		conn := &feedConn{batch: batch, left: (n + depth - 1) / depth}
		c := newConnection(1<<40, conn, srv.store, srv.router, srv.pluginMgr, connectionOptions{})
		c.srv, c.dbs = srv, srv.dbs
		c.Handle()
		if conn.failed != "" {
			b.Fatalf("%.200s", conn.failed)
		}
	}
	for _, bc := range []struct {
		name string
		cmd  func(i int) []string
	}{
		{"SET", func(i int) []string { return []string{"SET", fmt.Sprintf("key:%012d", i*61), "xxxxxxxxxxxxxxxx"} }},
		{"GET", func(i int) []string { return []string{"GET", fmt.Sprintf("key:%012d", i*61)} }},
		{"INCR", func(i int) []string { return []string{"INCR", fmt.Sprintf("num:%012d", i*61)} }},
		{"HSET", func(i int) []string { return []string{"HSET", "hash", fmt.Sprintf("f:%012d", i*61), "xxx"} }},
		{"HGET", func(i int) []string { return []string{"HGET", "hash", fmt.Sprintf("f:%012d", i*61)} }},
		{"SADD", func(i int) []string { return []string{"SADD", "set", fmt.Sprintf("m:%012d", i*61)} }},
		{"ZADD", func(i int) []string { return []string{"ZADD", "zset", fmt.Sprint(i), fmt.Sprintf("m:%012d", i*61)} }},
		{"RPUSHLPOP", func(i int) []string {
			if i%2 == 0 {
				return []string{"RPUSH", "list", "xxx"}
			}
			return []string{"LPOP", "list"}
		}},
		{"RPUSHKEYS", func(i int) []string { return []string{"RPUSH", fmt.Sprintf("list:%012d", i*61), "xxx"} }},
		{"SADDKEYS", func(i int) []string { return []string{"SADD", fmt.Sprintf("set:%012d", i*61), "xxx"} }},
		{"HSETKEYS", func(i int) []string {
			return []string{"HSET", fmt.Sprintf("hash:%012d", i*61), "f", strconv.Itoa(i % 900)}
		}},
		{"ZADDKEYS", func(i int) []string {
			return []string{"ZADD", fmt.Sprintf("zset:%012d", i*61), strconv.Itoa(i % 900), "xxx"}
		}},
		{"HSETCHANGE", func(i int) []string {
			return []string{"HSET", fmt.Sprintf("hash:%012d", i/2*61), "f", strconv.Itoa(i % 2)}
		}},
		{"ZADDCHANGE", func(i int) []string {
			return []string{"ZADD", fmt.Sprintf("zset:%012d", i/2*61), strconv.Itoa(i % 2), "xxx"}
		}},
		{"ZINCRBY", func(i int) []string { return []string{"ZINCRBY", "zset", "1", fmt.Sprintf("m:%012d", i*61)} }},
		{"MIXED", mixedPipeline},
		{"MIXEDINDEX", mixedPipeline},
		{"PING", func(int) []string { return []string{"PING"} }},
	} {
		b.Run(bc.name, func(b *testing.B) {
			if bc.name == "MIXEDINDEX" {
				run(b, depth, func(i int) []string {
					return []string{"FT.CREATE", fmt.Sprint("ix", i), "PREFIX", "1", fmt.Sprintf("doc%d:", i), "SCHEMA", "t", "TEXT"}
				})
				defer srv.router.SearchIndexes().Reset()
			}
			run(b, 160, bc.cmd)
			b.ReportAllocs()
			b.ResetTimer()
			run(b, b.N, bc.cmd)
		})
	}
}

// mixedPipeline is a pipeline of 16 different commands.
func mixedPipeline(i int) []string {
	return [][]string{
		{"SET", "key:000000000000", "xxxxxxxxxxxxxxxx"}, {"GET", "key:000000000000"},
		{"HSET", "hash", "f:000000000000", "xxx"}, {"HGET", "hash", "f:000000000000"},
		{"INCR", "num:000000000000"}, {"EXPIRE", "num:000000000000", "100"},
		{"SADD", "set", "m:000000000000"}, {"SISMEMBER", "set", "m:000000000000"},
		{"ZADD", "zset", "1", "m:000000000000"}, {"ZSCORE", "zset", "m:000000000000"},
		{"RPUSH", "list", "xxx"}, {"LPOP", "list"},
		{"HINCRBY", "hash", "n", "1"}, {"EXISTS", "key:000000000000"},
		{"TTL", "num:000000000000"}, {"SREM", "set", "m:nothing"},
	}[i%16]
}
