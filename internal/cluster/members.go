package cluster

import (
	"errors"
	"fmt"
	"net"

	"github.com/cachestorm/cachestorm/internal/logger"
)

var errInvalidAddress = errors.New("invalid address")

// Meet implements CLUSTER MEET: a handshake starts with the node at ip:port,
// bus port cport. Until that node answers with its ID it goes by a random
// one.
func (c *Cluster) Meet(ip string, port, cport int) error {
	addr := net.ParseIP(ip)
	if addr == nil || port <= 0 || port > 65535 || cport <= 0 || cport > 65535 {
		return errInvalidAddress
	}
	c.mu.Lock()
	defer c.release()
	c.handshakeLocked(addr.String(), port, cport, 0, true)
	return nil
}

// handshakeLocked starts a handshake unless one with that address is under
// way. meet asks the other node to add this one too.
func (c *Cluster) handshakeLocked(ip string, port, cport, tlsPort int, meet bool) {
	for _, n := range c.nodes {
		if n.Flags&FlagHandshake != 0 && n.IP == ip && n.CPort == cport {
			n.meet = n.meet || meet
			return
		}
	}
	c.addNodeLocked(&Node{ID: NewID(), IP: ip, Port: port, CPort: cport, TLSPort: tlsPort, Flags: FlagHandshake | FlagMaster, meet: meet})
}

// Forget implements CLUSTER FORGET: node id is removed and, for a minute,
// not added back from gossip.
func (c *Cluster) Forget(id string) error {
	c.mu.Lock()
	defer c.release()
	now := nowMs()
	n := c.nodes[id]
	switch {
	case n == nil && c.forgottenLocked(id, now):
		return nil
	case n == nil:
		return fmt.Errorf("ERR Unknown node %s", id)
	case n == c.myself:
		return errors.New("ERR I tried hard but I can't forget myself...") //nolint:staticcheck // Redis reply text
	case c.myself.replica() && c.myself.MasterID == id:
		return errors.New("ERR Can't forget my master!") //nolint:staticcheck // Redis reply text
	}
	if c.blacklist == nil {
		c.blacklist = make(map[string]int64)
	}
	c.blacklist[id] = now + blacklistTTL.Milliseconds()
	c.delNodeLocked(n)
	c.updateStateLocked()
	c.after.save = true
	return nil
}

func (c *Cluster) forgottenLocked(id string, now int64) bool {
	until, ok := c.blacklist[id]
	if ok && now >= until {
		delete(c.blacklist, id)
		return false
	}
	return ok
}

func (c *Cluster) addNodeLocked(n *Node) {
	n.ctime = nowMs()
	if n.ShardID == "" {
		n.ShardID = NewID() // until it tells its own
	}
	c.nodes[n.ID] = n
}

// delNodeLocked removes n: its slots become unassigned, open slots naming it
// close, its failure reports go and its links close.
func (c *Cluster) delNodeLocked(n *Node) {
	for slot := range Slots {
		if c.owner[slot] == n {
			c.delSlotLocked(slot)
		}
		if c.migrating[slot] == n {
			c.migrating[slot] = nil
		}
		if c.importing[slot] == n {
			c.importing[slot] = nil
		}
	}
	for _, other := range c.nodes {
		delete(other.failReports, n)
	}
	if c.handover.replica == n {
		c.endHandoverLocked()
	}
	c.closeLinkLocked(n.link)
	c.closeLinkLocked(n.inbound)
	delete(c.nodes, n.ID)
}

func (c *Cluster) renameNodeLocked(n *Node, id string) {
	delete(c.nodes, n.ID)
	n.ID = id
	c.nodes[id] = n
}

// masterLocked returns the master of a replica, nil when it is not known.
func (c *Cluster) masterLocked(n *Node) *Node {
	if !n.replica() {
		return nil
	}
	return c.nodes[n.MasterID]
}

// reachableAt reports whether the node has an address to connect to.
func (n *Node) reachableAt() bool { return n.IP != "" && n.CPort != 0 && n.Flags&FlagNoAddr == 0 }

// peerIP is the address a node announced, or the address its link comes from
// when it announced none.
func peerIP(l *link, announced string) string {
	if announced != "" || l.conn == nil {
		return announced
	}
	host, _, err := net.SplitHostPort(l.conn.RemoteAddr().String())
	if err != nil {
		return ""
	}
	return host
}

// moveNodeLocked records a new address of n and connects to it anew.
func (c *Cluster) moveNodeLocked(n *Node, ip string, port, cport, tlsPort int) {
	if ip == "" || cport == 0 {
		return
	}
	if n.reachableAt() && n.IP == ip && n.Port == port && n.CPort == cport && n.TLSPort == tlsPort {
		return
	}
	n.IP, n.Port, n.CPort, n.TLSPort = ip, port, cport, tlsPort
	n.Flags &^= FlagNoAddr
	n.nextDial, n.dialBackoff = 0, 0
	c.closeLinkLocked(n.link)
	c.after.save = true
	if c.masterLocked(c.myself) == n {
		c.after.role = true
	}
	logger.Info().Str("node", n.ID).Str("ip", ip).Int("port", port).Msg("cluster: node address updated")
}

// loseAddressLocked forgets the address of n, where another node answers.
// Gossip brings the new one.
func (c *Cluster) loseAddressLocked(n *Node, answered string) {
	logger.Warn().Str("node", n.ID).Str("answered", answered).Msg("cluster: a node answered with another ID, marking its address unknown")
	n.Flags |= FlagNoAddr
	n.IP, n.Port, n.CPort, n.TLSPort = "", 0, 0, 0
	c.closeLinkLocked(n.link)
	c.after.save = true
}

// completeHandshakeLocked gives the node that l was opened to, known by a
// random ID so far, the ID it answered with. It returns nil when that ID is
// not new: then only the address may be.
func (c *Cluster) completeHandshakeLocked(l *link, m *message) *Node {
	n := l.node
	if known := c.nodes[m.sender]; known != nil {
		ip, port, cport := n.IP, n.Port, n.CPort
		c.delNodeLocked(n)
		if known != c.myself {
			c.moveNodeLocked(known, ip, port, cport, m.tlsPort)
		}
		return nil
	}
	c.renameNodeLocked(n, m.sender)
	n.Flags &^= FlagHandshake
	c.after.save = true
	logger.Info().Str("node", n.ID).Msg("cluster: handshake completed")
	return n
}
