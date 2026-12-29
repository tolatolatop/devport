package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tolatolatop/devport/internal/slave"
	"golang.org/x/crypto/ssh"
)

// A real SSH server on a temporary loopback port. It captures the fixed script
// and archive, but never executes privileged installation commands on the host.
type sshInvocation struct {
	command string
	body    []byte
	status  chan uint32
}

const disconnectSSH = ^uint32(0)

func captureSSH(t *testing.T, cfg *ssh.ServerConfig) (int, <-chan sshInvocation) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	calls := make(chan sshInvocation)
	go func() {
		for {
			socket, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer socket.Close()
				socket.SetDeadline(time.Now().Add(12 * time.Second))
				client, chans, reqs, err := ssh.NewServerConn(socket, cfg)
				if err != nil {
					return
				}
				defer client.Close()
				go ssh.DiscardRequests(reqs)
				ch, ok := <-chans
				if !ok || ch.ChannelType() != "session" {
					return
				}
				session, requests, err := ch.Accept()
				if err != nil {
					return
				}
				defer session.Close()
				r := <-requests
				var req struct{ Command string }
				if r == nil || r.Type != "exec" || ssh.Unmarshal(r.Payload, &req) != nil {
					return
				}
				r.Reply(true, nil)
				input, err := io.ReadAll(io.LimitReader(session, 32<<20))
				if err != nil {
					return
				}
				call := sshInvocation{req.Command, input, make(chan uint32, 1)}
				select {
				case calls <- call:
				case <-t.Context().Done():
					return
				}
				select {
				case status := <-call.status:
					if status == disconnectSSH {
						return
					}
					session.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
				case <-t.Context().Done():
				}
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, calls
}

func TestMasterSSHDeployment(t *testing.T) {
	if _, err := os.Stat("internal/deploy/assets/slave.gz"); os.IsNotExist(err) {
		t.Skip("make test embeds the Linux slave")
	}
	f := masterFixture(t)
	_, hostKey, _ := ed25519.GenerateKey(rand.Reader)
	key, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	passphrase, password := random(16), random(16)
	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "VM", []byte(passphrase))
	if err != nil {
		t.Fatal(err)
	}
	keyText := string(pem.EncodeToMemory(block))
	var auths atomic.Int32
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			auths.Add(1)
			if meta.User() == "operator" && string(p) == password {
				return nil, nil
			}
			return nil, io.ErrUnexpectedEOF
		},
		PublicKeyCallback: func(meta ssh.ConnMetadata, p ssh.PublicKey) (*ssh.Permissions, error) {
			expected, _ := ssh.NewPublicKey(public)
			if meta.User() == "operator" && bytes.Equal(expected.Marshal(), p.Marshal()) {
				return nil, nil
			}
			return nil, io.ErrUnexpectedEOF
		},
	}
	cfg.AddHostKey(key)
	port, calls := captureSSH(t, cfg)
	path := "slaves/test-vm/"
	target := obj{"host": "127.0.0.1", "port": port, "user": "operator", "host_key_sha256": "SHA256:" + strings.Repeat("A", 43), "password": password}
	f.call(f.admin, "POST", path+"deploy", target, 502)
	if auths.Load() != 0 || len(f.a.slaveRecords()) != 0 {
		t.Fatal("host pin not checked before authentication or registration left behind")
	}
	target["host_key_sha256"] = ssh.FingerprintSHA256(key.PublicKey())
	secrets := []string{password, passphrase, keyText}
	invoke := func(op string, body obj, status uint32, want int, inspect func(sshInvocation)) {
		t.Helper()
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() { result <- f.request(f.admin, defaultOrg, "POST", "/api/"+path+op, body) }()
		select {
		case call := <-calls:
			if !strings.HasPrefix(call.command, "sudo -n -- /bin/sh -c ") {
				t.Fatal("expected non-interactive sudo")
			}
			for _, s := range secrets {
				if strings.Contains(call.command, s) || bytes.Contains(call.body, []byte(s)) {
					t.Fatal("credential in shell or archive")
				}
			}
			inspect(call)
			call.status <- status
		case resp := <-result:
			t.Fatalf("failed before SSH %d", resp.Code)
		case <-time.After(10 * time.Second):
			t.Fatal("SSH command timeout")
		}
		resp := <-result
		if resp.Code != want {
			t.Fatalf("SSH %s: status %d", op, resp.Code)
		}
		for _, s := range secrets {
			if strings.Contains(resp.Body.String(), s) {
				t.Fatal("credential in HTTP response")
			}
		}
	}
	socket := pingSocket(t)
	var agent slave.Config
	unpack := func(call sshInvocation) {
		t.Helper()
		reader := tar.NewReader(bytes.NewReader(call.body))
		parts := map[string][]byte{}
		for {
			header, err := reader.Next()
			if err == io.EOF {
				break
			}
			if err != nil || header.Mode != 0600 {
				t.Fatal("invalid or public deployment payload")
			}
			data, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			parts[header.Name] = data
		}
		if string(parts["owner"]) != f.a.Instance+"/test-vm\n" || !bytes.Contains(parts["uninstall"], []byte("disable --now")) || !bytes.Contains(parts["devport-slave.service"], []byte("Restart=always")) {
			t.Fatal("incomplete or incorrectly scoped installation")
		}
		z, err := gzip.NewReader(bytes.NewReader(parts["devport-slave.gz"]))
		if err != nil {
			t.Fatal(err)
		}
		defer z.Close()
		header := make([]byte, 4)
		if _, err = io.ReadFull(z, header); err != nil || string(header) != "\x7fELF" {
			t.Fatal("not a Linux binary")
		}
		agent = parse[slave.Config](string(parts["config.json"]))
		if agent.Master != f.a.cfg.URL.String() || agent.Instance != f.a.Instance || agent.Name != "test-vm" {
			t.Fatal("invalid config")
		}
		secrets = append(secrets, agent.Token, digest(agent.Token))
		agent.DockerSocket = socket
	}
	install := func(call sshInvocation) {
		unpack(call)
		runAgent(t, agent)
	}
	// Lose the SSH result after transfer and boot the VM only after the
	// HTTP request has failed. Its new token must still be able to connect.
	invoke("deploy", target, disconnectSSH, 502, unpack)
	if len(f.a.slaveRecords()) != 1 {
		t.Fatal("lost a potentially installed VM on SSH disconnect")
	}
	runAgent(t, agent)
	awaitCluster(t, "delayed agent after SSH loss", func() bool {
		n, _ := f.a.fleet.get(agent.Name)
		return n.online()
	})
	f.call(f.admin, "POST", path+"rotate", obj{"confirm": agent.Name}, 409)
	original := agent
	// An SSH failure must not evict the previous healthy session or token.
	invoke("deploy", obj{"password": password}, 46, 502, func(sshInvocation) {})
	if slave.Run(t.Context(), original, true) != nil {
		t.Fatal("failed upgrade revoked old key")
	}
	invoke("deploy", obj{"password": password}, 47, 502, func(call sshInvocation) {
		install(call)
		awaitCluster(t, "provisional connection", func() bool {
			n, _ := f.a.fleet.get(agent.Name)
			return n.online() && n.hash == digest(agent.Token)
		})
	})
	if slave.Run(t.Context(), original, true) != nil || slave.Run(t.Context(), agent, true) == nil {
		t.Fatal("rollback after a successful heartbeat did not restore old credentials")
	}
	awaitCluster(t, "old agent after rollback", func() bool {
		n, _ := f.a.fleet.get(original.Name)
		return n.online() && n.hash == digest(original.Token)
	})
	invoke("deploy", obj{"private_key": keyText, "passphrase": passphrase}, 0, 200, install)
	if original.Token == agent.Token || slave.Run(t.Context(), original, true) == nil {
		t.Fatal("old credential not revoked")
	}
	remove := obj{"confirm": agent.Name, "password": password}
	checkRemove := func(c sshInvocation) {
		if string(c.body) != f.a.Instance+"/test-vm\n" || !strings.Contains(c.command, " --remote") {
			t.Fatal("wrong uninstall target")
		}
	}
	invoke("uninstall", remove, 45, 502, checkRemove)
	if len(f.a.slaveRecords()) != 1 {
		t.Fatal("lost registration on failed uninstall")
	}
	invoke("uninstall", remove, 0, 200, checkRemove)
	if len(f.a.slaveRecords()) != 0 || slave.Run(t.Context(), agent, true) == nil {
		t.Fatal("uninstall did not revoke VM access")
	}
	audit := f.call(f.admin, "GET", "audit", nil, 200)
	for _, s := range secrets {
		if strings.Contains(audit, s) {
			t.Fatal("credential written to audit")
		}
	}
}
