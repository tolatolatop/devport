package slave

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tolatolatop/devport/internal/engine"
)

func testConfig() Config {
	return Config{Name: "vm-east", Instance: strings.Repeat("b", 16), Token: strings.Repeat("c", 64), Master: "https://master.example.test"}
}

func TestPrivateConfig(t *testing.T) {
	c := testConfig()
	for _, origin := range []string{"https://master.example.test:8443", "http://localhost:3170", "http://127.0.0.1", "http://[::1]"} {
		c.Master = origin
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, origin := range []string{"https://", "http://vm.local", "http://127.0.0.1.example.test", "ws://localhost", "https://user:pwd@host", "https://master/path", "https://master?q=1", "https://master#token"} {
		c.Master = origin
		if c.Validate() == nil {
			t.Errorf("accepted origin %s", origin)
		}
	}
	c = testConfig()
	for _, socket := range []string{"https://docker:2376", "var/run/docker.sock", "/var/run/../socket", "/"} {
		c.DockerSocket = socket
		if c.Validate() == nil {
			t.Errorf("accepted socket %s", socket)
		}
	}
	c.DockerSocket = "/var/run/docker.sock"
	path := filepath.Join(t.TempDir(), "vm.json")
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if loaded, err := Load(path); err != nil || loaded != c {
		t.Fatal("private config did not round-trip", err)
	}
	if err = os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err = Load(path); err == nil {
		t.Fatal("accepted group-readable secret")
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		string(raw) + " {}",
		strings.Replace(string(raw), `"token"`, `"private_key":"abc","token"`, 1),
		strings.Replace(string(raw), c.Token, c.Token[1:], 1),
		strings.Replace(string(raw), c.Instance, "../abc", 1),
		strings.Repeat(" ", 16385) + string(raw),
	} {
		if err = os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = Load(path); err == nil || strings.Contains(err.Error(), c.Token) {
			t.Fatal("invalid config accepted or secret in error")
		}
	}
}

func TestCheckAndNoCredentialRedirect(t *testing.T) {
	c := testConfig()
	c.DockerSocket = filepath.Join(t.TempDir(), "docker")
	if err := Run(t.Context(), c, true); !errors.Is(err, ErrDockerCheck) {
		t.Fatalf("expected local Docker failure, got %v", err)
	}
	ln, err := net.Listen("unix", c.DockerSocket)
	if err != nil {
		t.Fatal(err)
	}
	daemon := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.44/_ping" || r.Header.Get("Authorization") != "" {
			t.Error("invalid Docker probe")
		}
		io.WriteString(w, "OK")
	})}
	go daemon.Serve(ln)
	defer daemon.Close()
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Store(true) }))
	defer target.Close()
	for _, on := range []string{"verify", "connect"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+c.Token || r.Header.Get("X-DevPort-Instance") != c.Instance {
				t.Error("missing credentials")
			}
			if r.URL.Path == "/api/slaves/vm-east/"+on {
				http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		c.Master = srv.URL
		err := Run(t.Context(), c, true)
		srv.Close()
		want := ErrMasterCheck
		if on == "connect" {
			want = ErrUpgradeCheck
		}
		if !errors.Is(err, want) || strings.Contains(err.Error(), c.Token) || redirected.Load() {
			t.Errorf("unsafe redirect or incorrect check stage for %s", on)
		}
	}
}

func TestOnlyWorkspaceOperations(t *testing.T) {
	const id = "0123456789abcdef01234567"
	spec := engine.Spec{ID: id, Name: "app", Image: "alpine:latest", Kind: "shell", CPU: 1, Memory: 128, Build: 1}
	if !validSpec(&spec) {
		t.Fatal("rejected valid spec")
	}
	for _, mutate := range []func(*engine.Spec){
		func(s *engine.Spec) { s.ID = "../not-an-id" },
		func(s *engine.Spec) { s.Name = "bad name" },
		func(s *engine.Spec) { s.Image = "repo/../image" },
		func(s *engine.Spec) { s.CPU = 0 },
		func(s *engine.Spec) { s.Memory = 262145 },
		func(s *engine.Spec) { s.Kind = "unknown" },
		func(s *engine.Spec) { s.Command = "shell override" },
		func(s *engine.Spec) { s.ModelAPI = true },
	} {
		bad := spec
		mutate(&bad)
		if validSpec(&bad) {
			t.Error("accepted invalid spec")
		}
	}
	// No Docker backend at all. Any attempt to reach it fails this test.
	for _, req := range []request{
		{Op: "docker", ID: id}, {Op: "shell", ID: id}, {Op: "exec", ID: id}, {Op: "exec", ID: "/bin/sh", Cmd: []string{"ls"}},
		{Op: "start"}, {Op: "stop", ID: "../../containers", Remove: true}, {Op: "running", ID: "not-a-workspace"},
		{Op: "exec", ID: id, Cmd: []string{"sh"}},
	} {
		a, b := net.Pipe()
		a.SetDeadline(time.Now().Add(2 * time.Second))
		done := make(chan struct{})
		go func() { defer close(done); defer b.Close(); handle(t.Context(), b, nil, make(chan struct{})) }()
		if err := writeMessage(a, req); err != nil {
			t.Fatal(err)
		}
		var out response
		if err := readMessage(a, &out, 4096); err != nil {
			t.Fatal(err)
		}
		a.Close()
		<-done
		want := invalid
		if req.Op == "exec" && len(req.Cmd) > 0 && req.ID == id {
			want = busy
		}
		if out.Status != want {
			t.Errorf("%s: expected %s, got %s", req.Op, want, out.Status)
		}
	}
	for _, size := range []uint32{0, (512 << 10) + 1, ^uint32(0)} {
		var frame bytes.Buffer
		binary.Write(&frame, binary.BigEndian, size)
		if err := readMessage(&frame, &request{}, 512<<10); !errors.Is(err, errInvalid) {
			t.Errorf("frame length %d: %v", size, err)
		}
	}
}
