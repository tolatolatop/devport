// Package slave implements DevPort's outbound, authenticated VM connection.
// Each yamux stream carries one length-prefixed request and reply. Only exec
// switches to a byte stream. No shared DB, HTTP listener or host shell.
package slave

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/tolatolatop/devport/internal/engine"
)

const Protocol = "devport.slave.v1"

var ErrOffline = errors.New("计算节点连接中断")
var errInvalid = errors.New("无效的计算节点请求")

type request struct {
	Op     string
	ID     string       `json:",omitempty"`
	Spec   *engine.Spec `json:",omitempty"`
	Remove bool         `json:",omitempty"`
	Cmd    []string     `json:",omitempty"`
	TTY    bool         `json:",omitempty"`
}

// Status codes are independent of display text. In particular an empty or
// malformed reply must never acknowledge a mutation or supply an audit string.
const (
	ok           = "ok"
	missingImage = "missing_image"
	notFound     = "not_found"
	foreign      = "foreign"
	offline      = "offline"
	invalid      = "invalid"
	failed       = "failed"
	busy         = "busy"
)

type response struct {
	Status    string
	Running   bool   `json:",omitempty"`
	Token     string `json:",omitempty"`
	Active    map[string]bool
	Resources *Resources `json:",omitempty"`
}

func writeMessage(c io.Writer, msg any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if err := binary.Write(c, binary.BigEndian, uint32(len(raw))); err != nil {
		return err
	}
	_, err = c.Write(raw)
	return err
}

func readMessage(c io.Reader, msg any, limit uint32) error {
	var n uint32
	if err := binary.Read(c, binary.BigEndian, &n); err != nil {
		return err
	}
	if n == 0 || n > limit {
		return errInvalid
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(c, data); err != nil {
		return err
	}
	return json.Unmarshal(data, msg)
}

func muxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.LogOutput = io.Discard
	c.KeepAliveInterval = 10 * time.Second
	c.ConnectionWriteTimeout = 6 * time.Second
	c.StreamOpenTimeout = 8 * time.Second
	c.StreamCloseTimeout = 15 * time.Second
	return c
}

// Close without waiting for another close handshake on a failed link.
type socketConn struct {
	net.Conn
	ws *websocket.Conn
}

func socket(ctx context.Context, ws *websocket.Conn) *socketConn {
	c := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	ws.SetReadLimit(512 << 10)
	return &socketConn{c, ws}
}

func (c *socketConn) Close() error {
	err := c.ws.CloseNow()
	_ = c.Conn.Close() // also release NetConn's derived contexts and timers
	return err
}

// Client lives on the master. A new connection gets an entirely new Client,
// so commands and open streams are never replayed onto a replacement session.
type Client struct{ session *yamux.Session }

func NewClient(ctx context.Context, ws *websocket.Conn) (*Client, error) {
	s, err := yamux.Client(socket(ctx, ws), muxConfig())
	if err != nil {
		return nil, err
	}
	return &Client{s}, nil
}
func (c *Client) Close()                { c.session.Close() }
func (c *Client) Done() <-chan struct{} { return c.session.CloseChan() }
func (c *Client) Connected() bool       { return !c.session.IsClosed() }

func (c *Client) call(ctx context.Context, req request, out *response) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, err := c.session.Open()
	if err != nil {
		return nil, ErrOffline
	}
	timeout := 15 * time.Second
	if req.Op == "start" || req.Op == "stop" {
		timeout = 85 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	err = writeMessage(conn, req)
	if err == nil {
		err = readMessage(conn, out, 4<<20)
	}
	if !stop() || err != nil {
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrOffline
	}
	if req.Op == "exec" && out.Status == ok {
		conn.SetDeadline(time.Time{})
		return conn, nil
	}
	conn.Close()
	switch out.Status {
	case ok:
		return nil, nil
	case missingImage:
		return nil, engine.ErrMissingImage
	case notFound:
		return nil, engine.ErrNotFound
	case foreign:
		return nil, engine.ErrForeign
	case offline:
		return nil, ErrOffline
	case failed:
		return nil, errors.New("计算节点 Docker 操作失败")
	case busy:
		return nil, errors.New("计算节点会话已满，请稍后重试")
	default:
		return nil, errInvalid
	}
}

func (c *Client) Start(ctx context.Context, spec engine.Spec) error {
	_, err := c.call(ctx, request{Op: "start", Spec: &spec}, &response{})
	return err
}
func (c *Client) Stop(ctx context.Context, id string, remove bool) error {
	_, err := c.call(ctx, request{Op: "stop", ID: id, Remove: remove}, &response{})
	return err
}
func (c *Client) Running(ctx context.Context, id string) (bool, error) {
	var out response
	_, err := c.call(ctx, request{Op: "running", ID: id}, &out)
	return out.Running, err
}
func (c *Client) Active(ctx context.Context) (map[string]bool, error) {
	var out response
	_, err := c.call(ctx, request{Op: "active"}, &out)
	if err == nil && out.Active == nil {
		return nil, errInvalid // never interpret a missing list as all stopped
	}
	return out.Active, err
}
func (c *Client) DSHToken(ctx context.Context, id string) (string, error) {
	var out response
	_, err := c.call(ctx, request{Op: "dsh", ID: id}, &out)
	return out.Token, err
}
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.call(ctx, request{Op: "ping"}, &response{})
	return err
}
func (c *Client) Report(ctx context.Context) (Resources, error) {
	var out response
	if _, err := c.call(ctx, request{Op: "report"}, &out); err != nil {
		return Resources{}, err
	}
	if out.Resources == nil || out.Resources.CPU < 1 || out.Resources.MemoryMB < 1 || len(out.Resources.Hostname) > 255 {
		return Resources{}, errInvalid
	}
	return *out.Resources, nil
}
func (c *Client) Exec(ctx context.Context, id string, cmd []string, tty bool) (*engine.Process, error) {
	conn, err := c.call(ctx, request{Op: "exec", ID: id, Cmd: cmd, TTY: tty}, &response{})
	if err != nil {
		return nil, err
	}
	return engine.RemoteProcess(conn, tty), nil
}

var _ engine.Runtime = (*Client)(nil)
