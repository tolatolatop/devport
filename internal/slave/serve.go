package slave

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/tolatolatop/devport/internal/engine"
)

var workspaceID = regexp.MustCompile("^[a-f0-9]{24}$")
var imageRef = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_./:@-]{0,255}$")

func validSpec(s *engine.Spec) bool {
	if s == nil || !workspaceID.MatchString(s.ID) || !nameRE.MatchString(s.Name) ||
		!imageRef.MatchString(s.Image) || strings.Contains(s.Image, "..") ||
		s.CPU < 1 || s.CPU > 64 || s.Memory < 128 || s.Memory > 262144 ||
		len(s.Command) > 4096 || s.ModelAPI && s.Kind != "dsh" {
		return false
	}
	return s.Kind == "web" && s.Command != "" || (s.Kind == "shell" || s.Kind == "dsh") && s.Command == ""
}

func serve(ctx context.Context, ws *websocket.Conn, e engine.Runtime) error {
	s, err := yamux.Server(socket(ctx, ws), muxConfig())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		s.Close()
		wg.Wait()
	}()
	// Long-lived exec sessions must leave capacity for health and control.
	slots := make(chan struct{}, 128)
	execs := make(chan struct{}, 96)
	for {
		c, err := s.AcceptStreamWithContext(ctx)
		if err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				defer c.Close()
				handle(ctx, c, e, execs)
			}()
		default:
			c.Close()
		}
	}
}

func handle(parent context.Context, c net.Conn, e engine.Runtime, execs chan struct{}) {
	c.SetDeadline(time.Now().Add(10 * time.Second))
	var req request
	if readMessage(c, &req, 512<<10) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 85*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	if req.Op != "exec" {
		// A cancelled RPC closes its stream, even if the session stays up.
		defer func() { c.SetReadDeadline(time.Now()) }()
		go func() {
			var b [1]byte
			_, _ = c.Read(b[:])
			cancel()
		}()
	}
	out := response{Status: ok}
	var proc *engine.Process
	var err error
	switch req.Op {
	case "report":
		r := resources()
		probe, end := context.WithTimeout(ctx, 2*time.Second)
		r.Docker = e.Ping(probe) == nil
		end()
		out.Resources = &r
	case "ping":
		err = e.Ping(ctx)
	case "active":
		out.Active, err = e.Active(ctx)
	case "start":
		if !validSpec(req.Spec) {
			err = errInvalid
		} else {
			err = e.Start(ctx, *req.Spec)
		}
	default:
		if !workspaceID.MatchString(req.ID) {
			err = errInvalid
			break
		}
		switch req.Op {
		case "stop":
			err = e.Stop(ctx, req.ID, req.Remove)
		case "running":
			out.Running, err = e.Running(ctx, req.ID)
		case "dsh":
			out.Token, err = e.DSHToken(ctx, req.ID)
		case "exec":
			if len(req.Cmd) == 0 || len(req.Cmd) > 64 {
				err = errInvalid
			} else {
				select {
				case execs <- struct{}{}:
					defer func() { <-execs }()
					proc, err = e.Exec(ctx, req.ID, req.Cmd, req.TTY)
				default:
					out.Status = busy
				}
			}
		default:
			err = errInvalid
		}
	}
	if err != nil {
		// Never copy Docker diagnostics (which can include private paths)
		// or arbitrary daemon output into audit records.
		var networkError net.Error
		switch {
		case errors.Is(err, engine.ErrMissingImage):
			out.Status = missingImage
		case errors.Is(err, engine.ErrForeign):
			out.Status = foreign
		case errors.Is(err, engine.ErrNotFound):
			out.Status = notFound
		case errors.Is(err, errInvalid):
			out.Status = invalid
		case errors.As(err, &networkError):
			out.Status = offline
		default:
			out.Status = failed
		}
	}
	if proc != nil {
		defer proc.Close()
	}
	if writeMessage(c, &out) == nil && proc != nil {
		cancel()
		c.SetDeadline(time.Time{})
		proc.Forward(parent, c)
	}
}
