package engine

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

// Runtime is the full set of operations a control plane can delegate. In
// particular it doesn't expose a raw Docker socket, host exec or file access.
type Runtime interface {
	Start(context.Context, Spec) error
	Stop(context.Context, string, bool) error
	Running(context.Context, string) (bool, error)
	Active(context.Context) (map[string]bool, error)
	DSHToken(context.Context, string) (string, error)
	Exec(context.Context, string, []string, bool) (*Process, error)
	Ping(context.Context) error
}

// After an exec is accepted, forward Docker's stdcopy frames unchanged. An
// extra frame carries the final exit code, so a broken link never means success.
// In the other direction, a zero length signals stdin EOF (git, SSH, model);
// closing the whole stream also releases a blocked Docker reader.
const (
	exitFrame = 4
	maxChunk  = 1 << 20
)

type processConn struct {
	net.Conn
	mu  sync.Mutex
	eof bool
}

func RemoteProcess(c net.Conn, tty bool) *Process {
	return &Process{Conn: &processConn{Conn: c}, reader: bufio.NewReader(c), tty: tty}
}

func (c *processConn) Write(data []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.eof {
		return 0, io.ErrClosedPipe
	}
	var total int
	for len(data) > 0 {
		n := min(len(data), maxChunk)
		if err := binary.Write(c.Conn, binary.BigEndian, uint32(n)); err != nil {
			return total, err
		}
		sent, err := c.Conn.Write(data[:n])
		total += sent
		if err != nil {
			return total, err
		}
		data = data[n:]
	}
	return total, nil
}

func (c *processConn) CloseWrite() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.eof {
		return nil
	}
	c.eof = true
	return binary.Write(c.Conn, binary.BigEndian, uint32(0))
}

func (c *processConn) Close() error {
	// A yamux stream's Close alone is a half-close.
	c.SetDeadline(time.Now())
	return c.Conn.Close()
}

func (p *Process) Forward(ctx context.Context, c net.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer p.Close()
		eof := false
		for {
			var n uint32
			if binary.Read(c, binary.BigEndian, &n) != nil || n > maxChunk || eof {
				return
			}
			if n == 0 {
				eof = true
				_ = p.CloseWrite()
			} else if _, err := io.CopyN(p.Conn, c, int64(n)); err != nil {
				return
			}
		}
	}()
	defer func() {
		p.Close()
		c.SetDeadline(time.Now())
		<-done
	}()
	stop := context.AfterFunc(ctx, func() { p.Close() })
	defer stop()
	if _, err := io.Copy(c, p.reader); err != nil {
		return
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if code, err := p.ExitCode(wait); err == nil {
		var hdr [8]byte
		hdr[0] = exitFrame
		binary.BigEndian.PutUint32(hdr[4:], uint32(code))
		_, _ = c.Write(hdr[:])
	}
}

var errMissingExit = errors.New("远程进程中断，未收到退出码")
