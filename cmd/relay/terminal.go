package main

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// Docker keeps detached TTY execs alive. Owning the PTY here lets us close its
// master on EOF from the control plane, even after an unexpected disconnect.
func terminal(args []string) int {
	cmd := exec.Command(args[0], args[1:]...)
	pt, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		return 126
	}
	defer pt.Close()
	inputClosed := make(chan struct{})
	outputClosed := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(inputClosed)
		d := json.NewDecoder(os.Stdin)
		for {
			var msg struct {
				Data       []byte
				Cols, Rows uint16
			}
			if d.Decode(&msg) != nil {
				return
			}
			if msg.Cols > 0 && msg.Rows > 0 {
				pty.Setsize(pt, &pty.Winsize{Cols: msg.Cols, Rows: msg.Rows})
			}
			if len(msg.Data) > 0 {
				if _, err := pt.Write(msg.Data); err != nil {
					return
				}
			}
		}
	}()
	go func() { io.Copy(os.Stdout, pt); close(outputClosed) }()
	go func() { cmd.Wait(); close(exited) }()
	select {
	case <-exited:
		select {
		case <-outputClosed:
		case <-time.After(250 * time.Millisecond):
		}
	case <-inputClosed:
		pt.Close()
		cmd.Process.Signal(syscall.SIGHUP)
		select {
		case <-exited:
		case <-time.After(time.Second):
			cmd.Process.Kill()
			<-exited
		}
	}
	return cmd.ProcessState.ExitCode()
}
