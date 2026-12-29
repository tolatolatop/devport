package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

// Process is a hijacked Docker exec stream. Non-TTY streams have an 8-byte
// stdcopy header per frame, which must be removed even across short reads.
type Process struct {
	net.Conn
	id        string
	engine    *Engine
	exit      *int
	reader    *bufio.Reader
	tty       bool
	input     sync.Mutex
	remaining int64
	stderr    bool
	Stderr    io.Writer
}

func (p *Process) Read(b []byte) (int, error) {
	if p.exit != nil {
		return 0, io.EOF
	}
	for p.remaining == 0 {
		var header [8]byte
		if _, err := io.ReadFull(p.reader, header[:]); err != nil {
			if p.engine == nil && errors.Is(err, io.EOF) {
				return 0, errMissingExit
			}
			return 0, err
		}
		if p.engine == nil && header[0] == exitFrame {
			code := int(binary.BigEndian.Uint32(header[4:]))
			p.exit = &code
			return 0, io.EOF
		}
		if header[0] != 1 && header[0] != 2 {
			return 0, errors.New("unexpected Docker stream")
		}
		p.remaining = int64(binary.BigEndian.Uint32(header[4:]))
		p.stderr = header[0] == 2
		if p.stderr && p.Stderr != nil {
			if _, err := io.CopyN(p.Stderr, p.reader, p.remaining); err != nil {
				return 0, err
			}
			p.remaining = 0
		}
	}
	n, err := p.reader.Read(b[:min(int64(len(b)), p.remaining)])
	p.remaining -= int64(n)
	if errors.Is(err, io.EOF) && p.remaining > 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}
func (p *Process) Write(b []byte) (int, error) {
	if !p.tty {
		return p.Conn.Write(b)
	}
	p.input.Lock()
	defer p.input.Unlock()
	if err := json.NewEncoder(p.Conn).Encode(struct{ Data []byte }{b}); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (p *Process) Resize(ctx context.Context, cols, rows int) error {
	if cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		return errors.New("invalid terminal size")
	}
	p.input.Lock()
	defer p.input.Unlock()
	return json.NewEncoder(p.Conn).Encode(struct{ Cols, Rows int }{cols, rows})
}
func (p *Process) ExitCode(ctx context.Context) (int, error) {
	if p.engine == nil {
		if p.exit == nil {
			return 1, errMissingExit
		}
		return *p.exit, nil
	}
	var r struct {
		Running  bool
		ExitCode int
	}
	for range 20 {
		if err := p.engine.request(ctx, "GET", "/exec/"+p.id+"/json", nil, &r); err != nil {
			return 1, err
		}
		if !r.Running {
			return r.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return 1, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	return 1, errors.New("process still active")
}
func (p *Process) CloseWrite() error {
	if c, ok := p.Conn.(interface{ CloseWrite() error }); ok {
		return c.CloseWrite()
	}
	return errors.New("half-close unavailable")
}
func (e *Engine) Exec(ctx context.Context, id string, cmd []string, tty bool) (*Process, error) {
	c, err := e.inspect(ctx, id)
	if err != nil {
		return nil, err
	}
	if !c.State.Running {
		return nil, errors.New("工作区未运行")
	}
	if tty {
		cmd = append([]string{"/devport-relay", "pty"}, cmd...)
	}
	var resp struct{ ID string }
	err = e.request(ctx, "POST", "/containers/"+c.ID+"/exec", M{"Cmd": cmd, "Tty": false, "AttachStdin": true, "AttachStdout": true, "AttachStderr": true, "WorkingDir": "/workspace"}, &resp)
	if err != nil {
		return nil, err
	}
	conn, err := e.dial(ctx)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	body, _ := json.Marshal(M{"Detach": false, "Tty": false})
	req, err := http.NewRequestWithContext(ctx, "POST", e.base+"/exec/"+resp.ID+"/start", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	req.Header.Set("Content-Type", "application/json")
	if err = req.Write(conn); err != nil {
		return nil, err
	}
	rd := bufio.NewReader(conn)
	res, err := http.ReadResponse(rd, req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 101 {
		return nil, fmt.Errorf("启动 Docker exec 失败 (%s)", res.Status)
	}
	conn.SetDeadline(time.Time{})
	ok = true
	return &Process{Conn: conn, id: resp.ID, engine: e, reader: rd, tty: tty}, nil
}

type Tunnel struct {
	engine Runtime
	id     string
	mu     sync.Mutex
	mux    *yamux.Session
	closed bool
}

func (e *Engine) Tunnel(id string) *Tunnel   { return NewTunnel(e, id) }
func NewTunnel(e Runtime, id string) *Tunnel { return &Tunnel{engine: e, id: id} }
func (t *Tunnel) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	if t.mux != nil {
		t.mux.Close()
	}
}
func (t *Tunnel) session(ctx context.Context) (*yamux.Session, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, net.ErrClosed
	}
	if t.mux != nil && !t.mux.IsClosed() {
		return t.mux, nil
	}
	proc, err := t.engine.Exec(ctx, t.id, []string{"/devport-relay"}, false)
	if err != nil {
		return nil, err
	}
	proc.Stderr = io.Discard
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.StreamOpenTimeout = 8 * time.Second
	t.mux, err = yamux.Client(proc, cfg)
	if err != nil {
		proc.Close()
	}
	return t.mux, err
}
func (t *Tunnel) Dial(ctx context.Context, port int) (net.Conn, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("invalid port")
	}
	s, err := t.session(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s.Open()
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(7 * time.Second))
	if err = binary.Write(c, binary.BigEndian, uint16(port)); err != nil {
		c.Close()
		return nil, err
	}
	var status [1]byte
	if _, err = io.ReadFull(c, status[:]); err != nil || status[0] != 1 {
		c.Close()
		return nil, errors.New("容器内端口未就绪")
	}
	c.SetDeadline(time.Time{})
	return c, nil
}
