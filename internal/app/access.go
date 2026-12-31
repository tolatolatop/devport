package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/tolatolatop/devport/internal/engine"
	"golang.org/x/crypto/ssh"
)

func (a *App) accessRoutes() {
	a.mutate("POST", "workspaces/{id}/grant", a.grant)
	a.get("workspaces/{id}/terminal", a.terminal)
	a.get("workspaces/{id}/ssh", a.ssh)
	a.mux.HandleFunc("POST /api/workspaces/{id}/exec", a.execCommand)
}
func (a *App) stream(r *http.Request, i Identity, isSSH bool) (Workspace, engine.Runtime, context.Context, context.CancelFunc) {
	w := a.authorized(i, r.PathValue("id"))
	initialPorts := i.Org.Policy.NoPorts
	allow := func(i Identity, w Workspace) bool {
		p := i.Org.Policy
		if p.BrowserOnly && (isSSH || r.PathValue("id") == "" || !strings.HasSuffix(r.URL.Path, "/terminal") || bearer(r) != "" || r.Header.Get("Origin") != a.cfg.URL.String() || !i.browser()) {
			return false
		}
		return canUse(i, w) && !p.NoShell && (!isSSH || !p.NoSSH && p.NoPorts == initialPorts)
	}
	must(allow(i, w))
	e := a.requireBackend(w)
	a.touch(w.ID)
	ctx, cancel := a.watch(r.Context(), w.ID, func() bool {
		user, ok := a.session(i.Session, w.Org, i.IP)
		cur, exists := a.ws(w.ID)
		return ok && exists && cur.Build == w.Build && a.backend(cur) == e && allow(user, cur)
	}, true)
	return w, e, ctx, cancel
}
func (a *App) terminal(i Identity, rw http.ResponseWriter, r *http.Request) any {
	w, e, ctx, cancel := a.stream(r, i, false)
	defer cancel()
	socket, err := websocket.Accept(rw, r, nil)
	if err != nil {
		return nil
	}
	defer socket.CloseNow()
	socket.SetReadLimit(256 << 10)
	a.event(i, "terminal.open", w.ID, "")
	defer a.event(i, "terminal.close", w.ID, "")
	p, err := e.Exec(ctx, w.ID, []string{"/bin/sh", "-c", "if command -v bash >/dev/null; then exec bash -i; else exec sh -i; fi"}, true)
	if err != nil {
		socket.Close(websocket.StatusInternalError, "terminal unavailable")
		return nil
	}
	defer p.Close()
	go func() {
		defer cancel()
		defer p.Close()
		for {
			typ, b, err := socket.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err = p.Write(b); err != nil {
					return
				}
			} else {
				var size struct{ Cols, Rows int }
				if json.Unmarshal(b, &size) == nil {
					p.Resize(ctx, size.Cols, size.Rows)
				}
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := p.Read(buf)
		if n > 0 && socket.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
			return nil
		}
		if err != nil {
			break
		}
	}
	socket.Close(websocket.StatusNormalClosure, "shell exited")
	return nil
}

type output struct {
	bytes.Buffer
	overflow bool
}

func (o *output) Write(b []byte) (int, error) {
	room := (1 << 20) - o.Len()
	if len(b) > room {
		o.overflow = true
	}
	o.Buffer.Write(b[:min(len(b), room)])
	return len(b), nil
}
func (a *App) commandEvent(i Identity, w Workspace, cmd string) {
	detail := ""
	if i.Org.Policy.LogCommands {
		detail = cmd
	}
	a.event(i, "command.exec", w.ID, detail)
}
func (a *App) execCommand(rw http.ResponseWriter, r *http.Request) {
	i := a.identity(a.query, r)
	in := read[struct{ Command string }](r)
	valid(len(in.Command) > 0 && len(in.Command) <= 8192, "命令长度需在 1–8192 字节内")
	w, e, ctx, cancel := a.stream(r, i, false)
	defer cancel()
	ctx, end := context.WithTimeout(ctx, 120*time.Second)
	defer end()
	a.commandEvent(i, w, in.Command)
	p, err := e.Exec(ctx, w.ID, []string{"/bin/sh", "-c", in.Command}, false)
	require(err == nil, 502, "无法创建容器进程")
	defer p.Close()
	stop := context.AfterFunc(ctx, func() { p.Close() })
	defer stop()
	var stdout, stderr output
	p.Stderr = &stderr
	// Call Write explicitly: bytes.Buffer.ReadFrom would bypass the cap.
	_, err = io.Copy(struct{ io.Writer }{&stdout}, p)
	require(err == nil && ctx.Err() == nil, 504, "执行中断，容器进程可能仍在运行")
	code, err := p.ExitCode(ctx)
	require(err == nil, 502, "无法获取退出码")
	respond(rw, 200, map[string]any{"stdout": stdout.String(), "stderr": stderr.String(), "code": code, "truncated": stdout.overflow || stderr.overflow})
}
func hostKey(dir string) ssh.Signer {
	path := filepath.Join(dir, "ssh_host_key")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		check(err)
		block, err := ssh.MarshalPrivateKey(key, "DevPort")
		check(err)
		raw = pem.EncodeToMemory(block)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		check(err)
		_, err = f.Write(raw)
		check(f.Close())
		check(err)
	} else {
		check(err)
	}
	s, err := ssh.ParsePrivateKey(raw)
	check(err)
	return s
}

// SSH is available only inside a session-authenticated WebSocket. There is no
// public SSH listener. NoClientAuth means that the outer authenticated transport
// has already bound the user and the authorized workspace.
func (a *App) ssh(i Identity, rw http.ResponseWriter, r *http.Request) any {
	w, e, ctx, cancel := a.stream(r, i, true)
	defer cancel()
	ws, err := websocket.Accept(rw, r, nil)
	if err != nil {
		return nil
	}
	defer ws.CloseNow()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	defer conn.Close()
	cfg := &ssh.ServerConfig{NoClientAuth: true, ServerVersion: "SSH-2.0-DevPort"}
	cfg.AddHostKey(a.sshKey)
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	c, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return nil
	}
	defer c.Close()
	conn.SetDeadline(time.Time{})
	a.event(i, "ssh.open", w.ID, "")
	defer a.event(i, "ssh.close", w.ID, "")
	go ssh.DiscardRequests(reqs)
	sem := make(chan struct{}, 16)
	for ch := range chans {
		select {
		case sem <- struct{}{}:
		default:
			ch.Reject(ssh.ResourceShortage, "too many channels")
			continue
		}
		go func() {
			defer func() { <-sem }()
			a.background("ssh channel", func() {
				switch ch.ChannelType() {
				case "session":
					a.sessionChannel(ctx, ch, i, w, e)
				case "direct-tcpip":
					a.forward(ctx, ch, i, w, e)
				default:
					ch.Reject(ssh.UnknownChannelType, "unsupported channel")
				}
			})
		}()
	}
	return nil
}
func (a *App) forward(ctx context.Context, ch ssh.NewChannel, i Identity, w Workspace, e engine.Runtime) {
	if i.Org.Policy.NoPorts {
		ch.Reject(ssh.Prohibited, "port forwarding disabled")
		return
	}
	var req struct {
		Host       string
		Port       uint32
		Origin     string
		OriginPort uint32
	}
	if ssh.Unmarshal(ch.ExtraData(), &req) != nil || (req.Host != "localhost" && req.Host != "127.0.0.1" && req.Host != "::1") || req.Port == 0 || req.Port > 65535 {
		ch.Reject(ssh.Prohibited, "only workspace loopback is available")
		return
	}
	if a.backend(w) != e {
		ch.Reject(ssh.ConnectionFailed, "workspace disconnected")
		return
	}
	c, err := a.gatewayFor(w, e).tunnel.Dial(ctx, int(req.Port))
	if err != nil {
		ch.Reject(ssh.ConnectionFailed, "unavailable")
		return
	}
	defer c.Close()
	client, reqs, err := ch.Accept()
	if err != nil {
		return
	}
	defer client.Close()
	go ssh.DiscardRequests(reqs)
	a.event(i, "ssh.forward", w.ID, fmt.Sprint(req.Port))
	go func() { io.Copy(c, client); c.Close() }()
	io.Copy(client, c)
}
func (a *App) sessionChannel(ctx context.Context, ch ssh.NewChannel, i Identity, w Workspace, e engine.Runtime) {
	client, reqs, err := ch.Accept()
	if err != nil {
		return
	}
	defer client.Close()
	tty := false
	cols, rows := 80, 24
	var cmd []string
	for req := range reqs {
		switch req.Type {
		case "pty-req":
			var t struct {
				Term                            string
				Width, Height, PixelsW, PixelsH uint32
				Modes                           string
			}
			if ssh.Unmarshal(req.Payload, &t) != nil {
				req.Reply(false, nil)
				continue
			}
			tty = true
			cols = int(t.Width)
			rows = int(t.Height)
			req.Reply(true, nil)
			continue
		case "exec":
			var x struct{ Command string }
			if ssh.Unmarshal(req.Payload, &x) != nil || len(x.Command) > 65536 {
				req.Reply(false, nil)
				continue
			}
			cmd = []string{"/bin/sh", "-c", x.Command}
			a.commandEvent(i, w, x.Command)
		case "shell":
			cmd = []string{"/bin/sh", "-l"}
		case "subsystem":
			var x struct{ Name string }
			if ssh.Unmarshal(req.Payload, &x) != nil || x.Name != "sftp" {
				req.Reply(false, nil)
				continue
			}
			cmd = []string{"sh", "-c", "for f in /usr/lib/openssh/sftp-server /usr/lib/ssh/sftp-server; do if [ -x \"$f\" ]; then exec \"$f\"; fi; done; exit 127"}
		default:
			req.Reply(false, nil)
			continue
		}
		p, err := e.Exec(ctx, w.ID, cmd, tty)
		if err != nil {
			req.Reply(false, nil)
			return
		}
		defer p.Close()
		if tty {
			p.Resize(ctx, cols, rows)
		} else {
			p.Stderr = client.Stderr()
		}
		req.Reply(true, nil)
		stop := context.AfterFunc(ctx, func() { p.Close() })
		defer stop()
		go func() {
			for req := range reqs {
				var sz struct{ Width, Height, PixelsW, PixelsH uint32 }
				ok := req.Type == "window-change" && ssh.Unmarshal(req.Payload, &sz) == nil
				if ok {
					p.Resize(ctx, int(sz.Width), int(sz.Height))
				}
				req.Reply(ok, nil)
			}
			p.Close()
		}()
		go func() { io.Copy(p, client); p.CloseWrite() }()
		io.Copy(client, p)
		code, err := p.ExitCode(ctx)
		if err != nil {
			code = 1
		}
		client.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
		return
	}
}
