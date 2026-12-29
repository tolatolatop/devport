package engine

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func testProcess(t *testing.T, reply []byte) *Process {
	t.Helper()
	client, server := net.Pipe()
	client.SetDeadline(time.Now().Add(3 * time.Second))
	p := RemoteProcess(client, false)
	t.Cleanup(func() { p.Close() })
	go func() {
		defer server.Close()
		// Split even the stdcopy headers across individual reads.
		for i := range reply {
			if _, err := server.Write(reply[i : i+1]); err != nil {
				return
			}
		}
	}()
	return p
}

func TestRemoteProcessExit(t *testing.T) {
	var data, stderr bytes.Buffer
	frame := func(kind byte, size int) {
		data.Write([]byte{kind, 0, 0, 0})
		binary.Write(&data, binary.BigEndian, uint32(size))
	}
	frame(1, 3)
	data.WriteString("out")
	frame(2, 3)
	data.WriteString("err")
	frame(exitFrame, 17)
	reply := data.Bytes()
	p := testProcess(t, reply)
	p.Stderr = &stderr
	out, err := io.ReadAll(p)
	if err != nil || string(out) != "out" || stderr.String() != "err" {
		t.Fatal("bad split output", err)
	}
	if code, err := p.ExitCode(t.Context()); err != nil || code != 17 {
		t.Fatal("missing exit status", code, err)
	}
	for _, end := range []int{0, 6, 9, 11, len(reply) - 8, len(reply) - 1} {
		p := testProcess(t, reply[:end])
		if _, err := io.ReadAll(p); err == nil {
			t.Errorf("accepted truncated reply of %d bytes", end)
		}
		if code, err := p.ExitCode(t.Context()); code == 0 || !errors.Is(err, errMissingExit) {
			t.Errorf("implied success after disconnect at %d", end)
		}
	}
}

func TestRemoteProcessCloseWrite(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	p := RemoteProcess(client, false)
	defer p.Close()
	p.SetDeadline(time.Now().Add(3 * time.Second))
	server.SetDeadline(time.Now().Add(3 * time.Second))
	input := bytes.Repeat([]byte{0xff}, maxChunk+3)
	done := make(chan error, 1)
	go func() {
		n, err := p.Write(input)
		if err == nil && n != len(input) {
			err = io.ErrShortWrite
		}
		if err == nil {
			err = p.CloseWrite()
		}
		if err == nil {
			err = p.CloseWrite()
		}
		done <- err
	}()
	var got bytes.Buffer
	for _, size := range []uint32{maxChunk, 3, 0} {
		var n uint32
		if err := binary.Read(server, binary.BigEndian, &n); err != nil || n != size {
			t.Fatal("invalid input frame", n, err)
		}
		if _, err := io.CopyN(&got, server, int64(n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil || !bytes.Equal(input, got.Bytes()) {
		t.Fatal("input not transferred", err)
	}
	if _, err := p.Write([]byte("after EOF")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("write after EOF succeeded", err)
	}
	go func() { server.Write([]byte{exitFrame, 0, 0, 0, 0, 0, 0, 0}) }()
	if _, err := io.ReadAll(p); err != nil {
		t.Fatal("read after sending EOF failed", err)
	}
	if code, err := p.ExitCode(t.Context()); err != nil || code != 0 {
		t.Fatal("wrong status after half-close", code, err)
	}
}
