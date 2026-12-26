package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/cachestorm/cachestorm/internal/cluster"
)

// peerBulkMax bounds one argument a node may send, above the largest value.
const peerBulkMax = 1 << 30

// appendCommand appends a command in the form clients send it.
func appendCommand(buf []byte, name string, args [][]byte) []byte {
	buf = append(buf, '*')
	buf = strconv.AppendInt(buf, int64(len(args)+1), 10)
	buf = append(buf, "\r\n$"...)
	buf = strconv.AppendInt(buf, int64(len(name)), 10)
	buf = append(buf, "\r\n"...)
	buf = append(buf, name...)
	for _, a := range args {
		buf = append(buf, "\r\n$"...)
		buf = strconv.AppendInt(buf, int64(len(a)), 10)
		buf = append(buf, "\r\n"...)
		buf = append(buf, a...)
	}
	return append(buf, "\r\n"...)
}

// appendSyncSlots appends CLUSTER SYNCSLOTS with the given words.
func appendSyncSlots(buf []byte, words ...string) []byte {
	args := make([][]byte, 0, len(words)+1)
	args = append(args, []byte("SYNCSLOTS"))
	for _, w := range words {
		args = append(args, []byte(w))
	}
	return appendCommand(buf, "CLUSTER", args)
}

// peerCommand is a command another node sent, with its length on the wire.
type peerCommand struct {
	name string
	args [][]byte
	size int64
}

// syncSlots returns the words after CLUSTER SYNCSLOTS, nil for any other
// command.
func (p *peerCommand) syncSlots() []string {
	if len(p.args) < 2 || !strings.EqualFold(p.name, "CLUSTER") || !strings.EqualFold(string(p.args[0]), "SYNCSLOTS") {
		return nil
	}
	words := make([]string, len(p.args)-1)
	for i, a := range p.args[1:] {
		words[i] = string(a)
	}
	return words
}

// peerConn is a connection to the node that has the slots.
type peerConn struct {
	net.Conn
	br *bufio.Reader
}

func dialPeer(ctx context.Context, addr cluster.Addr, conf *tls.Config, timeout time.Duration) (*peerConn, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	target := net.JoinHostPort(addr.IP, strconv.Itoa(addr.Port))
	var conn net.Conn
	var err error
	if conf != nil {
		conn, err = (&tls.Dialer{Config: conf}).DialContext(ctx, "tcp", target)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", target)
	}
	if err != nil {
		return nil, err
	}
	return &peerConn{Conn: conn, br: bufio.NewReaderSize(conn, 64<<10)}, nil
}

// ask sends data and returns the line the node answers with, '+' or '-' and
// all. A node that needs time sends empty lines first.
func (p *peerConn) ask(data []byte, timeout time.Duration) (string, error) {
	_ = p.SetWriteDeadline(time.Now().Add(timeout))
	if _, err := p.Write(data); err != nil {
		return "", errors.New("sending the command failed: " + err.Error())
	}
	for {
		_ = p.SetReadDeadline(time.Now().Add(timeout))
		line, err := p.br.ReadString('\n')
		if err != nil {
			if timedOut(err) {
				return "", errors.New("the source did not answer in time")
			}
			return "", errors.New("the source closed the connection")
		}
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			return line, nil
		}
	}
}

func timedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// command reads the next command, over the empty lines before it.
func (p *peerConn) command() (peerCommand, error) {
	for {
		b, err := p.br.Peek(1)
		if err != nil {
			return peerCommand{}, err
		}
		if b[0] != '\r' && b[0] != '\n' {
			break
		}
		if _, err := p.br.Discard(1); err != nil {
			return peerCommand{}, err
		}
	}
	var cmd peerCommand
	count, err := p.header('*', 1<<20, &cmd.size)
	if err != nil {
		return cmd, err
	}
	if count == 0 {
		return cmd, errors.New("a command without a name")
	}
	words := make([][]byte, 0, min(count, 1024))
	for range count {
		n, err := p.header('$', peerBulkMax, &cmd.size)
		if err != nil {
			return cmd, err
		}
		word := make([]byte, n+2)
		if _, err := io.ReadFull(p.br, word); err != nil {
			return cmd, err
		}
		if word[n] != '\r' || word[n+1] != '\n' {
			return cmd, errors.New("an argument does not end where it should")
		}
		cmd.size += int64(n + 2)
		words = append(words, word[:n:n])
	}
	cmd.name, cmd.args = string(words[0]), words[1:]
	return cmd, nil
}

// header reads a line of a type byte and a number up to limit.
func (p *peerConn) header(kind byte, limit int, size *int64) (int, error) {
	line, err := p.br.ReadSlice('\n')
	if err != nil {
		return 0, err
	}
	*size += int64(len(line))
	text := strings.TrimRight(string(line), "\r\n")
	if text == "" || text[0] != kind {
		return 0, fmt.Errorf("unexpected line %.40q", text)
	}
	n, err := strconv.Atoi(text[1:])
	if err != nil || n < 0 || n > limit {
		return 0, fmt.Errorf("invalid length %.40q", text)
	}
	return n, nil
}
