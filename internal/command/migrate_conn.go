package command

import (
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/cachestorm/cachestorm/internal/resp"
)

// tagSupport tells whether a target's RESTORE takes CacheStorm's TAGS.
type tagSupport uint8

const (
	tagsUnknown tagSupport = iota
	tagsTaken
	tagsRefused
)

// linkTarget is where a link goes and who it logged in as: nobody gets a
// link that another login opened.
type linkTarget struct {
	addr, login string
	tls         *tls.Config
}

// A migrateLink is a connection to a target of MIGRATE.
type migrateLink struct {
	to      linkTarget
	conn    net.Conn
	replies *resp.Reader
	// db is the database the target has selected, if selected.
	db       int64
	selected bool
	tags     tagSupport
	// answered and failed are of the MIGRATE that uses the link: whether
	// the target answered anything, and the error that broke the link.
	answered bool
	failed   error
	expiry   *time.Timer
}

// linkPool keeps one idle link to each target for the next MIGRATE, as
// moving a slot takes many.
type linkPool struct {
	mu   sync.Mutex
	idle map[linkTarget]*migrateLink
}

const (
	linkIdleTime = 10 * time.Second
	maxIdleLinks = 64
)

var migrateLinks = linkPool{idle: map[linkTarget]*migrateLink{}}

// open returns a link to the target, and whether it was used before.
func (p *linkPool) open(to linkTarget, timeout time.Duration) (*migrateLink, bool, error) {
	p.mu.Lock()
	l := p.idle[to]
	delete(p.idle, to)
	p.mu.Unlock()
	if l != nil {
		l.expiry.Stop()
		l.answered = false
		return l, true, nil
	}
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if to.tls != nil {
		conn, err = tls.DialWithDialer(dialer, "tcp", to.addr, to.tls)
	} else {
		conn, err = dialer.Dial("tcp", to.addr)
	}
	if err != nil {
		return nil, false, err
	}
	return &migrateLink{to: to, conn: conn, replies: resp.NewReader(conn)}, false, nil
}

// park keeps l for the next MIGRATE to its target, for a while.
func (p *linkPool) park(l *migrateLink) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.idle[l.to] != nil || len(p.idle) >= maxIdleLinks {
		l.conn.Close()
		return
	}
	p.idle[l.to] = l
	l.expiry = time.AfterFunc(linkIdleTime, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.idle[l.to] == l {
			delete(p.idle, l.to)
			l.conn.Close()
		}
	})
}

func isTimeout(err error) bool {
	var n net.Error
	return errors.As(err, &n) && n.Timeout()
}
