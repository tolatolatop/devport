package main

import (
	"io"
	"net"
	"os"
	"time"
)

// Bridge one loopback request from the DSH provider to the owner-authorized
// DevPort handler. A detached exec must never leave a listener behind.
func model() {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 31809})
	if err != nil {
		return
	}
	defer l.Close()
	l.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err = os.Stdout.Write([]byte{1}); err != nil {
		return
	}
	c, err := l.AcceptTCP()
	if err != nil {
		return
	}
	l.Close()
	defer c.Close()
	c.SetDeadline(time.Now().Add(95 * time.Second))
	go func() { io.Copy(os.Stdout, c) }()
	// Closing stdin (including on API cancellation) terminates the connection.
	io.Copy(c, os.Stdin)
}
