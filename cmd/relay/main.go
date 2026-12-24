// The relay runs unprivileged inside the workspace. Its only transport is a
// Docker exec stream. No published port, API credential or Docker socket.
package main

import (
	"encoding/binary"
	"fmt"
	"github.com/hashicorp/yamux"
	"io"
	"net"
	"os"
	"time"
)

type stdio struct{}

func (stdio) Read(b []byte) (int, error)  { return os.Stdin.Read(b) }
func (stdio) Write(b []byte) (int, error) { return os.Stdout.Write(b) }
func (stdio) Close() error                { return os.Stdin.Close() }
func main() {
	if len(os.Args) == 2 && os.Args[1] == "model" {
		model()
		return
	}
	if len(os.Args) > 2 && os.Args[1] == "pty" {
		os.Exit(terminal(os.Args[2:]))
	}
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	s, err := yamux.Server(stdio{}, cfg)
	if err != nil {
		return
	}
	for {
		c, err := s.Accept()
		if err != nil {
			return
		}
		go relay(c)
	}
}
func relay(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	var port uint16
	if binary.Read(c, binary.BigEndian, &port) != nil || port == 0 {
		return
	}
	target, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 5*time.Second)
	if err != nil {
		c.Write([]byte{0})
		return
	}
	defer target.Close()
	if _, err = c.Write([]byte{1}); err != nil {
		return
	}
	c.SetDeadline(time.Time{})
	go func() { io.Copy(target, c); target.(*net.TCPConn).CloseWrite() }()
	io.Copy(c, target)
}
