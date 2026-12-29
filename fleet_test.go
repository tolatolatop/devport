package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tolatolatop/devport/internal/engine"
	"github.com/tolatolatop/devport/internal/slave"
)

// Every test gets an isolated database and a real loopback HTTP/WS listener.
func masterFixture(t *testing.T) *fixture {
	t.Helper()
	site := httptest.NewUnstartedServer(nil)
	dir := t.TempDir()
	t.Setenv("DP_ADMIN_PASSWORD", random(16))
	t.Setenv("DP_OIDC_ISSUER", "")
	t.Setenv("DP_GIT_PROVIDERS_FILE", "")
	ctx, cancel := context.WithCancel(context.Background())
	cfg := config{Mode: "master", Dir: dir, URL: parseURL("http://" + site.Listener.Addr().String()), Workers: 4, SessionHours: 2, Node: "master-test"}
	a := newApp(ctx, cfg, "", map[string]region{"local": {Host: "invalid-must-be-ignored"}})
	site.Config.Handler = a
	site.Start()
	t.Cleanup(func() { cancel(); site.Close(); a.close() })
	return &fixture{t: t, a: a, admin: a.issue("admin", 3600, "CLI"), pass: os.Getenv("DP_ADMIN_PASSWORD")}
}

func (f *fixture) enroll(name string) slave.Config {
	f.t.Helper()
	return parse[slave.Config](f.call(f.admin, "POST", "slaves", obj{"name": name}, 201))
}

func runAgent(t *testing.T, c slave.Config) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- slave.Run(ctx, c, false) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("agent: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("agent did not shut down")
		}
	})
	return cancel
}

func awaitCluster(t *testing.T, what string, ready func() bool) {
	t.Helper()
	end := time.Now().Add(10 * time.Second)
	for !ready() {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A unix Docker endpoint keeps the default test suite independent of Docker.
func pingSocket(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "docker.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1.44/_ping", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "OK") })
	mux.HandleFunc("GET /v1.44/containers/json", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "[]") })
	server := http.Server{Handler: mux}
	go server.Serve(l)
	t.Cleanup(func() { server.Close() })
	return path
}

func TestMasterPermissionsAndCredentialIsolation(t *testing.T) {
	standalone := setup(t)
	standalone.call(standalone.admin, "GET", "slaves", nil, 404)
	if standalone.a.cfg.Mode != "standalone" {
		t.Fatal("wrong default mode")
	}
	f := masterFixture(t)
	if len(f.a.engines) > 0 {
		t.Fatal("master must not operate on the local Docker engine")
	}
	member := f.user("orgadmin", "admin")
	for _, route := range []struct{ method, path string }{
		{"GET", "slaves"}, {"GET", "slaves/watch"}, {"POST", "slaves"}, {"POST", "slaves/east/deploy"},
		{"PATCH", "slaves/east"}, {"DELETE", "slaves/east"}, {"POST", "slaves/east/uninstall"}, {"POST", "slaves/east/rotate"},
	} {
		f.call("", route.method, route.path, obj{}, 401)
		f.call(member, route.method, route.path, obj{}, 403)
	}
	for _, name := range []string{"local", "auto", "-abc", "a/../b", ""} {
		f.call(f.admin, "POST", "slaves", obj{"name": name}, 400)
	}
	c := f.enroll("machine")
	f.call(f.admin, "POST", "slaves", obj{"name": c.Name}, 409)
	f.call(c.Token, "GET", "slaves", nil, 401)
	f.call(f.admin, "GET", "slaves/machine/connect", nil, 401)
	f.call(c.Token, "GET", "slaves/machine/verify", nil, 401)
	f.call(f.admin, "POST", "workspaces", obj{"name": "demo", "template": "alpine"}, 503)
	c.DockerSocket = pingSocket(t)
	if err := slave.Run(t.Context(), c, true); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.Token = random(32)
	if err := slave.Run(t.Context(), bad, true); err == nil {
		t.Fatal("wrong secret accepted")
	}
	bad = c
	bad.Instance = random(8)
	if err := slave.Run(t.Context(), bad, true); err == nil {
		t.Fatal("wrong instance accepted")
	}
	bad = c
	bad.Name = f.enroll("second").Name
	if err := slave.Run(t.Context(), bad, true); err == nil {
		t.Fatal("another node token accepted")
	}
	password := random(15)
	f.call(f.admin, "POST", "slaves/example/deploy", obj{"host": "localhost", "user": "root", "password": password}, 400)
	f.call(f.admin, "POST", "slaves/machine/uninstall", obj{"confirm": c.Name, "password": password}, 409)
	f.call(f.admin, "DELETE", "slaves/machine", obj{"confirm": "incorrect"}, 400)
	var data, tokenHash, pending string
	if !f.a.one("SELECT data,token_hash,pending_hash FROM slaves WHERE name=?", c.Name).into(&data, &tokenHash, &pending) || tokenHash != digest(c.Token) || pending != "" {
		t.Fatal("invalid stored credential")
	}
	for _, path := range []string{"slaves", "status", "organization", "audit"} {
		body := f.call(f.admin, "GET", path, nil, 200) + data
		for _, secret := range []string{c.Token, tokenHash, password} {
			if strings.Contains(body, secret) {
				t.Fatalf("credential leak in %s", path)
			}
		}
	}
	f.call(f.admin, "DELETE", "slaves/machine", obj{"confirm": c.Name}, 200)
	if err := slave.Run(t.Context(), c, true); err == nil {
		t.Fatal("removed credential accepted")
	}
}

func TestMasterRotateWithWorkspace(t *testing.T) {
	f := masterFixture(t)
	cfg := f.enroll("vm")
	cfg.DockerSocket = pingSocket(t)
	stop := runAgent(t, cfg)
	online := func() bool { n, _ := f.a.fleet.get(cfg.Name); return n.online() && n.resources.Docker }
	awaitCluster(t, "manual agent", online)
	w := parse[Workspace](f.call(f.admin, "POST", "workspaces", obj{"name": "test", "template": "alpine", "slave": "auto"}, 200))
	f.call(f.admin, "POST", "slaves/vm/rotate", obj{"confirm": "other"}, 400)
	if !online() || w.Slave != cfg.Name {
		t.Fatal("failed confirmation modified the node")
	}
	next := parse[slave.Config](f.call(f.admin, "POST", "slaves/vm/rotate", obj{"confirm": cfg.Name}, 200))
	stop()
	if online() || cfg.Token == next.Token || slave.Run(t.Context(), cfg, true) == nil {
		t.Fatal("old connection or credential remained valid")
	}
	next.DockerSocket = cfg.DockerSocket
	runAgent(t, next)
	awaitCluster(t, "new credential", online)
	if cur, ok := f.a.ws(w.ID); !ok || cur.Slave != cfg.Name || f.a.backend(cur) == nil {
		t.Fatal("lost the original workspace binding")
	}
	if audit := f.call(f.admin, "GET", "audit", nil, 200); strings.Contains(audit, next.Token) || !strings.Contains(audit, "slave.rotate") {
		t.Fatal("missing or unsafe audit record")
	}
}

func TestMasterWatchLogout(t *testing.T) {
	f := masterFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, f.a.cfg.URL.String()+"/api/slaves/watch", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + f.admin}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, data, err := ws.Read(ctx); err != nil || string(data) != "[]" {
		t.Fatal("missing initial snapshot", err)
	}
	f.call(f.admin, "POST", "logout", nil, 200)
	if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("status feed was not revoked after logout")
	}
}

func TestMasterRetireNode(t *testing.T) {
	f := masterFixture(t)
	c := f.enroll("retired")
	o, _ := f.a.org(defaultOrg)
	tpl := o.Templates["alpine"]
	tpl.Name, tpl.Version, tpl.Region = "retired-template", 0, c.Name
	path := "templates/" + tpl.Name
	tpl = parse[Template](f.call(f.admin, "PUT", path, tpl, 200))
	f.call(f.admin, "DELETE", "slaves/"+c.Name, obj{"confirm": c.Name}, 200)
	tpl.Disabled = true
	tpl = parse[Template](f.call(f.admin, "PUT", path, tpl, 200))
	tpl.Disabled = false
	f.call(f.admin, "PUT", path, tpl, 400)
	f.a.cfg.URL = parseURL("http://external.example.test")
	f.call(f.admin, "POST", "slaves", obj{"name": "insecure"}, 403)
	f.call(f.admin, "POST", "slaves/insecure/deploy", obj{}, 403)
}

func TestMaster32ConcurrentSlaves(t *testing.T) {
	f := masterFixture(t)
	sock := pingSocket(t)
	const count = 32
	for n := 0; n < count; n++ {
		c := f.enroll(fmt.Sprintf("vm-%02d", n))
		c.DockerSocket = sock
		runAgent(t, c)
	}
	awaitCluster(t, "32 real WebSocket sessions", func() bool {
		for _, n := range f.a.slaveList() {
			if !n.Online || !n.Resources.Docker || n.Resources.CPU < 1 || n.Resources.MemoryMB < 1 {
				return false
			}
		}
		return true
	})
	status := parse[struct {
		Mode    string
		Regions map[string]bool
	}](f.call(f.admin, "GET", "status", nil, 200))
	if status.Mode != "master" || len(status.Regions) != count {
		t.Fatal("incomplete node status")
	}
	if len(f.a.regions()) != count+1 {
		t.Fatal("regions missing")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, f.a.cfg.URL.String()+"/api/slaves/watch", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + f.admin}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_, data, err := ws.Read(ctx)
	if err != nil || len(parse[[]slaveView](string(data))) != count {
		t.Fatalf("status stream: %v", err)
	}
	var calls atomic.Int64
	var wg sync.WaitGroup
	for name, ok := range status.Regions {
		if !ok {
			t.Fatalf("offline node %s", name)
		}
		s, _ := f.a.fleet.get(name)
		for range 4 {
			wg.Go(func() {
				if err := s.client.Ping(ctx); err != nil {
					t.Errorf("ping %s: %v", name, err)
					return
				}
				active, err := s.client.Active(ctx)
				if err != nil || len(active) != 0 {
					t.Errorf("active %s: %v", name, err)
					return
				}
				calls.Add(2)
			})
		}
	}
	wg.Wait()
	if calls.Load() != count*8 {
		t.Fatalf("only %d completed RPCs", calls.Load())
	}
	// All 32 agents report identical VM capacities. Concurrent requests
	// should reserve a slot on each VM before reusing any of them.
	o, _ := f.a.org(defaultOrg)
	o.Policy.MaxWorkspaces, o.Policy.UserBudget = count, count
	f.call(f.admin, "PUT", "policy", o.Policy, 200)
	for n := range count {
		wg.Go(func() {
			req := obj{"name": fmt.Sprintf("lab-%02d", n), "template": "alpine"}
			res := f.request(f.admin, defaultOrg, "POST", "/api/workspaces", req)
			if res.Code != 200 {
				t.Errorf("concurrent placement: HTTP %d", res.Code)
			}
		})
	}
	wg.Wait()
	for _, n := range f.a.slaveList() {
		if n.Workspaces != 1 || n.CPU != 1 || n.Memory != 512 {
			t.Fatalf("unexpected placement for %s: %+v", n.Name, n.allocation)
		}
	}
	// A short outage must replace just one session.
	old, _ := f.a.fleet.get("vm-00")
	old.client.Close()
	awaitCluster(t, "automatic reconnect", func() bool {
		s, _ := f.a.fleet.get("vm-00")
		return s.online() && old.client != s.client
	})
	f.a.fleet.detach("vm-00", old.client)
	for _, s := range f.a.slaveList() {
		if !s.Online {
			t.Fatalf("stale disconnect removed active client: %s", s.Name)
		}
	}
	t.Logf("%d online slaves, %d multiplexed requests, %d concurrent reservations and reconnect", count, calls.Load(), count)
}

func TestMasterPlacementDrainAndDisconnect(t *testing.T) {
	f := masterFixture(t)
	sock := pingSocket(t)
	var stop context.CancelFunc
	for _, name := range []string{"east", "west"} {
		c := f.enroll(name)
		c.DockerSocket = sock
		stop = runAgent(t, c)
	}
	awaitCluster(t, "east and west", func() bool {
		for _, s := range f.a.slaveList() {
			if !s.Online {
				return false
			}
		}
		return true
	})
	for _, name := range []string{"east", "west"} {
		s, _ := f.a.fleet.get(name)
		f.a.fleet.report(name, s.client, slave.Resources{CPU: 2, MemoryMB: 1024, Docker: true})
	}
	east := f.workspace(f.admin, "first")
	west := f.workspace(f.admin, "second")
	if east.Slave != "east" || west.Slave != "west" {
		t.Fatal("expected automatic placement on distinct nodes")
	}
	f.call(f.admin, "PATCH", "slaves/east", obj{"draining": true}, 200)
	next := f.workspace(f.admin, "third")
	if next.Slave != "west" {
		t.Fatal("assigned to draining node")
	}
	f.call(f.admin, "POST", "workspaces", obj{"name": "full", "template": "alpine"}, 503)
	f.call(f.admin, "PATCH", "slaves/east", obj{"draining": false}, 200)
	eastTemplate := east.Template
	eastTemplate.Name = "fixed"
	eastTemplate.Region = "east"
	eastTemplate.Version = 0
	f.call(f.admin, "PUT", "templates/fixed", eastTemplate, 200)
	f.call(f.admin, "POST", "workspaces", obj{"name": "wrong", "template": "fixed", "slave": "west"}, 400)
	pinned := parse[Workspace](f.call(f.admin, "POST", "workspaces", obj{"name": "pin", "template": "fixed"}, 200))
	if pinned.Slave != "east" {
		t.Fatal("explicit region was ignored")
	}
	east.Status = "stopped"
	f.a.save(east)
	f.call(f.admin, "DELETE", "slaves/east", obj{"confirm": "east"}, 409)
	restarted := parse[Workspace](f.call(f.admin, "POST", "workspaces/"+east.ID+"/update", obj{}, 200))
	if restarted.Slave != east.Slave {
		t.Fatal("lost volume placement")
	}
	stop()
	awaitCluster(t, "disconnect", func() bool { s, _ := f.a.fleet.get("west"); return !s.online() })
	f.a.build(t.Context(), west)
	retry, _ := f.a.ws(west.ID)
	var lease int64
	f.a.one("SELECT lease FROM workspaces WHERE id=?", west.ID).into(&lease)
	if retry.Slave != "west" || retry.Status != "starting" || retry.Problem == "" || lease <= now() {
		t.Fatal("lost or busy-looping job on disconnect")
	}
	f.running(next)
	f.a.maintain(t.Context())
	if cur, _ := f.a.ws(next.ID); cur.Status != "running" {
		t.Fatal("transport loss marked workspace stopped")
	}
}

func TestMasterDockerWorkspace(t *testing.T) {
	if os.Getenv("DP_TEST_DOCKER") != "1" {
		t.Skip("set DP_TEST_DOCKER=1")
	}
	f := masterFixture(t)
	cfg := f.enroll("docker-vm")
	runAgent(t, cfg)
	awaitCluster(t, "docker agent", func() bool { n, _ := f.a.fleet.get(cfg.Name); return n.online() && n.resources.Docker })
	w := f.workspace(f.admin, "remote")
	id := w.ID
	local, err := engine.New(f.a.Instance, "unix:///var/run/docker.sock", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := local.Stop(ctx, id, true); err != nil {
			t.Error(err)
		}
	})
	build := func(want string) {
		t.Helper()
		job, ok := f.a.claim()
		if !ok || job.ID != w.ID {
			t.Fatal("job missing")
		}
		f.a.build(t.Context(), job)
		w, ok = f.a.ws(job.ID)
		if want == "deleted" && !ok {
			return
		}
		if !ok || w.Status != want || w.Problem != "" {
			t.Fatalf("expected %s, got %s %s", want, w.Status, w.Problem)
		}
	}
	build("running")
	path := "workspaces/" + w.ID + "/"
	run := func(cmd string) (string, string, int) {
		t.Helper()
		r := parse[struct {
			Stdout, Stderr string
			Code           int
		}](f.call(f.admin, "POST", path+"exec", obj{"command": cmd}, 200))
		return r.Stdout, r.Stderr, r.Code
	}
	out, stderr, code := run("echo persistent > /workspace/probe; echo alive > /tmp/alive; printf ok; printf warn >&2; exit 17")
	if out != "ok" || stderr != "warn" || code != 17 {
		t.Fatalf("unexpected remote exec %s %s %d", out, stderr, code)
	}
	peer, _ := f.a.fleet.get(w.Slave)
	if err := peer.client.Start(t.Context(), engine.Spec{ID: w.ID, Name: w.Name, Image: "alpine:latest", Kind: "shell", CPU: 1, Memory: 512, Build: w.Build}); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := run("cat /tmp/alive"); out != "alive\n" {
		t.Fatal("duplicate start replaced container")
	}
	p, err := peer.client.Exec(t.Context(), w.ID, []string{"sh", "-c", "cat; echo end"}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.SetDeadline(time.Now().Add(10 * time.Second))
	_, err = io.WriteString(p, "input\n")
	if err != nil || p.CloseWrite() != nil {
		t.Fatal("stdin")
	}
	echo, err := io.ReadAll(p)
	if err != nil || string(echo) != "input\nend\n" {
		t.Fatalf("half-close %q %v", echo, err)
	}
	peer.client.Close()
	awaitCluster(t, "docker reconnect", func() bool { n, _ := f.a.fleet.get(w.Slave); return n.online() && n.client != peer.client })
	if out, _, _ := run("cat /tmp/alive"); out != "alive\n" {
		t.Fatal("disconnect affected container")
	}
	f.call(f.admin, "POST", path+"stop", obj{}, 200)
	build("stopped")
	f.call(f.admin, "POST", path+"start", obj{}, 200)
	build("running")
	if out, _, _ := run("cat /workspace/probe"); out != "persistent\n" {
		t.Fatal("volume missing after restart")
	}
	f.call(f.admin, "POST", path+"delete", obj{"confirm": w.Name}, 200)
	build("deleted")
	f.call(f.admin, "DELETE", "slaves/"+cfg.Name, obj{"confirm": cfg.Name}, 200)
}
