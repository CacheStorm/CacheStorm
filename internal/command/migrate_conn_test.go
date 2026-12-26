package command

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// fakeMigrateTarget accepts connections and answers +OK to every command,
// recording the command names it saw and how many connections it accepted.
type fakeMigrateTarget struct {
	ln    net.Listener
	conns atomic.Int32
	mu    sync.Mutex
	cmds  []string
	open  []net.Conn
}

func newFakeMigrateTarget(t *testing.T) *fakeMigrateTarget {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMigrateTarget{ln: ln}
	t.Cleanup(func() {
		_ = ln.Close()
		f.dropConns()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.conns.Add(1)
			f.mu.Lock()
			f.open = append(f.open, c)
			f.mu.Unlock()
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeMigrateTarget) serve(c net.Conn) {
	rd := resp.NewReader(c)
	w := resp.NewWriter(c)
	for {
		v, err := rd.ReadValue()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.cmds = append(f.cmds, strings.ToUpper(string(v.Array[0].Bulk)))
		f.mu.Unlock()
		_ = w.WriteSimpleString("OK")
		_ = w.Flush()
	}
}

func (f *fakeMigrateTarget) dropConns() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.open {
		_ = c.Close()
	}
	f.open = nil
}

func (f *fakeMigrateTarget) commands() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.cmds, " ")
}

func TestMigrateReusesTheTargetConnection(t *testing.T) {
	f := newFakeMigrateTarget(t)
	port := strconv.Itoa(f.ln.Addr().(*net.TCPAddr).Port)
	s := store.NewStore()
	for _, k := range []string{"a", "b", "c"} {
		migrateRun(t, s, "SET", k, "v")
	}

	for _, k := range []string{"a", "b"} {
		if v := migrateRun(t, s, "MIGRATE", "127.0.0.1", port, k, "0", "1000"); v.Type != resp.TypeSimpleString {
			t.Fatalf("MIGRATE %s: %v %q", k, v.Type, v.Err)
		}
	}
	if n := f.conns.Load(); n != 1 {
		t.Fatalf("two MIGRATEs opened %d connections, want 1", n)
	}
	if got := f.commands(); got != "SELECT RESTORE RESTORE" {
		t.Fatalf("target saw %q, want SELECT once", got)
	}

	// The target drops the cached connection; the next MIGRATE retries on a
	// new one instead of failing.
	f.dropConns()
	if v := migrateRun(t, s, "MIGRATE", "127.0.0.1", port, "c", "1", "1000"); v.Type != resp.TypeSimpleString {
		t.Fatalf("MIGRATE after the target closed the connection: %v %q", v.Type, v.Err)
	}
	if n := f.conns.Load(); n != 2 {
		t.Fatalf("connections %d, want 2 after the reconnect", n)
	}
	if got := f.commands(); got != "SELECT RESTORE RESTORE SELECT RESTORE" {
		t.Fatalf("target saw %q", got)
	}
	if migrateExists(t, s, "c") != 0 {
		t.Fatal("the migrated key is still here")
	}
	migrateLinks.mu.Lock()
	idle := len(migrateLinks.idle)
	migrateLinks.mu.Unlock()
	if idle == 0 {
		t.Fatal("the connection was not cached after the transfer")
	}
}

func TestMigrateKeepsLoginsApart(t *testing.T) {
	f := newFakeMigrateTarget(t)
	port := strconv.Itoa(f.ln.Addr().(*net.TCPAddr).Port)
	s := store.NewStore()
	for _, login := range [][]string{{"AUTH", "secret"}, nil, {"AUTH", "secret"}} {
		migrateRun(t, s, "SET", "k", "v")
		args := append([]string{"MIGRATE", "127.0.0.1", port, "k", "0", "9223372036854775807"}, login...)
		if v := migrateRun(t, s, args...); v.Str != "OK" {
			t.Fatalf("MIGRATE %v: %+v", login, v)
		}
	}
	if n := f.conns.Load(); n != 2 {
		t.Fatalf("%d connections, want one for each login", n)
	}
	if got, want := f.commands(), "AUTH SELECT RESTORE SELECT RESTORE AUTH RESTORE"; got != want {
		t.Fatalf("target saw %q, want %q", got, want)
	}
}

// The target takes the first key, refuses the second and hangs up on the
// third.
func TestMigrateDeletesWhatTheTargetTook(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		rd := resp.NewReader(c)
		for _, reply := range []string{"+OK\r\n", "+OK\r\n", "-ERR no\r\n", ""} {
			if _, err := rd.ReadValue(); err != nil {
				return
			}
			_, _ = c.Write([]byte(reply))
		}
	}()
	s := store.NewStore()
	for _, k := range []string{"a", "b", "c"} {
		migrateRun(t, s, "SET", k, "v")
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	v := migrateRun(t, s, "MIGRATE", "127.0.0.1", port, "", "0", "1000", "KEYS", "a", "b", "c")
	if v.Type != resp.TypeError || !strings.HasPrefix(v.Err, "IOERR") {
		t.Fatalf("MIGRATE = %+v, want IOERR", v)
	}
	if migrateExists(t, s, "a") != 0 || migrateExists(t, s, "b") != 1 || migrateExists(t, s, "c") != 1 {
		t.Fatal("want a gone, b and c still here")
	}
}
