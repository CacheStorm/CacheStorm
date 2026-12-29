package command

import (
	"bufio"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/persistence"
	"github.com/cachestorm/cachestorm/internal/resp"
	"github.com/cachestorm/cachestorm/internal/store"
)

// migrateWait is how long MIGRATE waits on the network when it is told to
// wait 0 milliseconds or less.
const migrateWait = time.Second

var (
	errMigrateKeyAndKeys = errors.New("ERR When using MIGRATE KEYS option, the key argument must be set to the empty string")
	errMigrateConnect    = errors.New("IOERR error or timeout connecting to the client")
	errMigrateSend       = errors.New("IOERR error or timeout writing to target instance")
	errMigrateReceive    = errors.New("IOERR error or timeout reading to target instance")
)

// A migration is what one MIGRATE is asked to do.
type migration struct {
	host, port string
	keys       []string
	db         int64
	timeout    time.Duration
	keep       bool // COPY
	replace    bool
	login      [][]byte // the arguments of AUTH, if any
	restore    string   // the target's command that takes the keys

	entries []movingKey
}

type movingKey struct {
	name  string
	entry *store.Entry
	tags  []string
}

// cmdMIGRATE moves keys to another server: each goes as a RESTORE with its
// value, the time it has left and its tags, and is deleted here once the
// target took it. The command holds the write gate alone, so no key changes
// in between.
func cmdMIGRATE(ctx *Context) error {
	m, err := readMigration(ctx)
	if err != nil {
		return ctx.WriteError(err)
	}
	ctx.PropagateAs()
	if !m.find(ctx.Store) {
		return ctx.WriteSimpleString("NOKEY")
	}
	taken, err := m.send(ctx)
	if !m.keep {
		dropMigrated(ctx, taken)
	}
	if err != nil {
		return ctx.WriteError(err)
	}
	return ctx.WriteOK()
}

func readMigration(ctx *Context) (*migration, error) {
	if ctx.ArgCount() < 5 {
		return nil, arityError("migrate")
	}
	m := &migration{host: ctx.ArgString(0), port: ctx.ArgString(1), restore: "RESTORE"}
	if ctx.ClusterEnabled() {
		// The target may still be importing the keys' slot.
		m.restore = "RESTORE-ASKING"
	}
	if key := ctx.ArgString(2); key != "" {
		m.keys = []string{key}
	}
	for rest := ctx.Args[5:]; len(rest) > 0; {
		option := strings.ToUpper(string(rest[0]))
		rest = rest[1:]
		words := 0
		switch option {
		case "COPY":
			m.keep = true
		case "REPLACE":
			m.replace = true
		case "AUTH":
			words = 1
		case "AUTH2":
			words = 2
		case "KEYS":
			if len(m.keys) > 0 {
				return nil, errMigrateKeyAndKeys
			}
			for _, key := range rest {
				m.keys = append(m.keys, string(key))
			}
			rest = nil
		default:
			return nil, ErrSyntaxError
		}
		if words > len(rest) {
			return nil, ErrSyntaxError
		}
		if words > 0 {
			m.login, rest = rest[:words], rest[words:]
		}
	}
	db, okDB := parseRedisInt(ctx.Arg(3))
	ms, okWait := parseRedisInt(ctx.Arg(4))
	if !okDB || !okWait {
		return nil, ErrNotInteger
	}
	m.db, m.timeout = db, migrateWait
	if ms > 0 {
		m.timeout = time.Duration(min(ms, int64(blockForever/time.Millisecond))) * time.Millisecond
	}
	return m, nil
}

// find looks the keys up and reports whether any of them is there.
func (m *migration) find(s *store.Store) bool {
	for _, name := range m.keys {
		if entry, ok := s.Peek(name); ok && !entry.IsExpired() {
			m.entries = append(m.entries, movingKey{name, entry, entry.TagList()})
		}
	}
	return len(m.entries) > 0
}

// dropMigrated deletes the keys the target took, which the AOF and the
// replicas get as one DEL.
func dropMigrated(ctx *Context, taken []string) {
	args := make([][]byte, 0, len(taken))
	for _, name := range taken {
		if ctx.Store.Delete(name) {
			args = append(args, []byte(name))
			ctx.notify(store.NotifyGeneric, "del", name)
		}
	}
	if len(args) > 0 {
		ctx.PropagateAs(ExecutedCommand{Name: "DEL", Args: args, DB: ctx.DB})
	}
}

// send sends the keys and returns those the target took, together with the
// first thing that went wrong.
func (m *migration) send(ctx *Context) ([]string, error) {
	if n, err := strconv.ParseUint(m.port, 10, 16); err != nil || n == 0 {
		return nil, errMigrateSend
	}
	to := linkTarget{addr: net.JoinHostPort(m.host, m.port), login: string(appendWire(nil, m.login...))}
	if r := ctx.dispatcher(); r != nil {
		to.tls = r.MigrateTLSConfig()
	}
	for {
		link, used, err := migrateLinks.open(to, m.timeout)
		if err != nil {
			var unknown *net.DNSError
			if errors.As(err, &unknown) || isTimeout(err) {
				return nil, errMigrateConnect
			}
			return nil, errMigrateSend
		}
		taken, err := m.over(link)
		if link.failed == nil {
			migrateLinks.park(link)
			return taken, err
		}
		link.conn.Close()
		if used && !link.answered && !isTimeout(link.failed) {
			// The target had closed the link while it lay idle, before
			// this migration sent anything.
			continue
		}
		return taken, err
	}
}

// over sends the keys over link.
func (m *migration) over(link *migrateLink) ([]string, error) {
	var opening [][][]byte
	if m.login != nil {
		opening = append(opening, append([][]byte{[]byte("AUTH")}, m.login...))
	}
	if !link.selected || link.db != m.db {
		opening = append(opening, [][]byte{[]byte("SELECT"), strconv.AppendInt(nil, m.db, 10)})
	}
	var refused error
	note := func(v *resp.Value) {
		if v.Type == resp.TypeError && refused == nil {
			refused = errors.New("ERR Target instance replied with error: " + v.Err)
		}
	}
	// Where the target refuses the login or the database, it may put the
	// keys somewhere else: they stay here.
	shut := false
	opened := func(v *resp.Value) {
		note(v)
		shut = shut || v.Type == resp.TypeError
		link.db, link.selected = m.db, !shut
	}

	if link.tags == tagsUnknown && m.tagged() {
		// Ask before the first key goes. The value is no value, so a
		// target that knows the option refuses that instead.
		ask := [][]byte{[]byte(m.restore), []byte(m.entries[0].name), []byte("0"), nil, []byte("TAGS"), []byte("t")}
		err := link.pipeline(len(opening)+1, m.timeout, func(i int, buf []byte) ([]byte, error) {
			return appendWire(buf, append(opening, ask)[i]...), nil
		}, func(i int, v *resp.Value) {
			if i < len(opening) {
				opened(v)
			} else {
				link.tags = tagsAnswer(v)
			}
		})
		if err != nil {
			return nil, err
		}
		opening = nil
	}

	var taken []string
	err := link.pipeline(len(opening)+len(m.entries), m.timeout, func(i int, buf []byte) ([]byte, error) {
		if i < len(opening) {
			return appendWire(buf, opening[i]...), nil
		}
		return m.appendRestore(buf, &m.entries[i-len(opening)], link.tags == tagsTaken)
	}, func(i int, v *resp.Value) {
		if i < len(opening) {
			opened(v)
			return
		}
		if note(v); v.Type != resp.TypeError && !shut {
			taken = append(taken, m.entries[i-len(opening)].name)
		}
	})
	if err == nil {
		err = refused
	}
	return taken, err
}

func (m *migration) tagged() bool {
	for i := range m.entries {
		if len(m.entries[i].tags) > 0 {
			return true
		}
	}
	return false
}

func (m *migration) appendRestore(buf []byte, k *movingKey, tags bool) ([]byte, error) {
	value, err := persistence.EncodeDump(k.entry.Value())
	if err != nil {
		return nil, err
	}
	left := int64(0)
	if k.entry.ExpiresAt.Load() != 0 {
		left = max(k.entry.TTLMillis(), 1)
	}
	args := [][]byte{[]byte(m.restore), []byte(k.name), strconv.AppendInt(nil, left, 10), value}
	if m.replace {
		args = append(args, []byte("REPLACE"))
	}
	if tags && len(k.tags) > 0 {
		args = append(args, []byte("TAGS"))
		for _, tag := range k.tags {
			args = append(args, []byte(tag))
		}
	}
	return appendWire(buf, args...), nil
}

// tagsAnswer reads the reply to a RESTORE with TAGS and no value.
func tagsAnswer(v *resp.Value) tagSupport {
	switch {
	case v.Type != resp.TypeError:
		return tagsUnknown
	case strings.HasPrefix(v.Err, "ERR syntax error"):
		return tagsRefused
	case strings.HasPrefix(v.Err, "BUSYKEY"), strings.Contains(v.Err, "DUMP payload"), strings.Contains(v.Err, "Bad data format"):
		return tagsTaken
	}
	return tagsUnknown
}

// appendWire appends a command in the form clients send it.
func appendWire(buf []byte, words ...[]byte) []byte {
	buf = append(buf, '*')
	buf = strconv.AppendInt(buf, int64(len(words)), 10)
	for _, w := range words {
		buf = append(buf, "\r\n$"...)
		buf = strconv.AppendInt(buf, int64(len(w)), 10)
		buf = append(buf, "\r\n"...)
		buf = append(buf, w...)
	}
	return append(buf, "\r\n"...)
}

// pipeline sends n commands and hands their replies to got as they come, so
// neither side waits for the other to read. The timeout is for each step on
// the network, however long the whole takes. An error of the network is left
// in link.failed; one of command ends the pipeline after the commands before.
func (l *migrateLink) pipeline(n int, timeout time.Duration, command func(i int, buf []byte) ([]byte, error), got func(i int, v *resp.Value)) error {
	const enough = 64 << 10
	sent := make(chan int, n) // the number of commands that are on their way
	var stopped, broken error
	go func() {
		defer close(sent)
		out := bufio.NewWriterSize(steadyWriter{l.conn, timeout}, enough)
		var buf []byte
		for i := range n {
			next, err := command(i, buf[:0])
			if err != nil {
				stopped = err
				if broken = out.Flush(); broken == nil {
					sent <- i
				}
				return
			}
			if _, broken = out.Write(next); broken != nil {
				return
			}
			if i == n-1 || out.Buffered() >= enough/2 {
				if broken = out.Flush(); broken != nil {
					return
				}
				sent <- i + 1
			}
			if buf = next; cap(buf) > 1<<20 {
				buf = nil
			}
		}
	}()
	done := 0
	for upTo := range sent {
		for ; done < upTo; done++ {
			_ = l.conn.SetReadDeadline(time.Now().Add(timeout))
			v, err := l.replies.ReadValue()
			if err != nil {
				l.failed = err
				l.conn.Close()
				for range sent {
					continue
				}
				return errMigrateReceive
			}
			l.answered = true
			got(done, v)
		}
	}
	if broken != nil {
		l.failed = broken
		return errMigrateSend
	}
	return stopped
}

// steadyWriter writes to conn a piece at a time, each within the timeout.
type steadyWriter struct {
	conn    net.Conn
	timeout time.Duration
}

func (w steadyWriter) Write(p []byte) (int, error) {
	const piece = 256 << 10
	n := 0
	for n < len(p) {
		_ = w.conn.SetWriteDeadline(time.Now().Add(w.timeout))
		k, err := w.conn.Write(p[n:min(n+piece, len(p))])
		n += k
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
