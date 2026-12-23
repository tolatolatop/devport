package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fixture struct {
	t           testing.TB
	a           *App
	admin, pass string
}
type obj = map[string]any

func setup(t testing.TB) *fixture {
	return setupAt(t, "")
}
func setupAt(t testing.TB, dsn string) *fixture {
	t.Helper()
	dir := t.TempDir()
	pass := random(18)
	t.Setenv("DP_ADMIN_PASSWORD", pass)
	t.Setenv("DP_OIDC_ISSUER", "")
	t.Setenv("DP_GIT_PROVIDERS_FILE", "")
	ctx, cancel := context.WithCancel(context.Background())
	a := newApp(ctx, config{Dir: dir, URL: parseURL("http://127.0.0.1:3190"), Workers: 2, SessionHours: 2, SCIM: random(24), Node: "test"}, dsn, map[string]region{"local": {Host: "unix:///var/run/docker.sock"}})
	t.Cleanup(func() { cancel(); a.close() })
	return &fixture{t: t, a: a, pass: pass, admin: a.issue("admin", 3600, "CLI")}
}
func (f *fixture) request(token, org, method, path string, in any) *httptest.ResponseRecorder {
	b := ""
	if in != nil {
		b = encode(in)
	}
	r := httptest.NewRequest(method, f.a.cfg.URL.String()+path, strings.NewReader(b))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("X-DevPlatform", "1")
	r.Header.Set("Content-Type", "application/json")
	if org != "" {
		r.Header.Set("X-Organization", org)
	}
	rw := httptest.NewRecorder()
	f.a.ServeHTTP(rw, r)
	return rw
}
func (f *fixture) call(token, method, path string, in any, status int) string {
	f.t.Helper()
	rw := f.request(token, defaultOrg, method, "/api/"+path, in)
	if rw.Code != status {
		f.t.Fatalf("%s %s status %d want %d", method, path, rw.Code, status)
	}
	return rw.Body.String()
}
func (f *fixture) user(name, role string) string {
	f.t.Helper()
	f.call(f.admin, "POST", "users", obj{"name": name, "email": name + "@example.test", "password": f.pass, "role": role}, 201)
	return f.a.issue(name, 3600, "CLI")
}
func (f *fixture) workspace(token, name string) Workspace {
	f.t.Helper()
	return parse[Workspace](f.call(token, "POST", "workspaces", obj{"name": name, "template": "alpine"}, 200))
}
func (f *fixture) running(w Workspace) Workspace {
	w.Status = "running"
	w.Started = now()
	f.a.save(w)
	return w
}
func TestAuthLifecycle(t *testing.T) {
	f := setup(t)
	f.call("", "GET", "me", nil, 401)
	f.call("", "POST", "login", obj{"login": "admin", "password": "bad"}, 401)
	raw := f.call("", "POST", "login", obj{"login": "admin@dev.local", "password": f.pass, "cli": true}, 200)
	token := parse[map[string]any](raw)["token"].(string)
	var n int
	f.a.one("SELECT count(*) FROM sessions WHERE token=?", token).into(&n)
	if n != 0 {
		t.Fatal("plaintext token stored")
	}
	rw := f.request("", "", "POST", "/api/login", obj{"login": "admin", "password": f.pass})
	if rw.Code != 200 || strings.Contains(rw.Body.String(), "token") {
		t.Fatal("browser sign-in should use a cookie")
	}
	cookies := rw.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatal("cookie attributes")
	}
	for _, path := range []string{"users", "sessions", "audit", "organization"} {
		out := f.call(token, "GET", path, nil, 200)
		if strings.Contains(out, f.pass) || strings.Contains(out, "$2a$") || strings.Contains(out, token) {
			t.Fatal("credential exposed")
		}
	}
	pat := parse[map[string]string](f.call(token, "POST", "sessions", obj{"label": "ci", "days": 1}, 200))["token"]
	f.call(pat, "POST", "sessions", obj{"label": "nested", "days": 1}, 403)
	f.call(pat, "GET", "me", nil, 200)
	f.call(token, "POST", "password", obj{"current": f.pass, "password": random(18)}, 200)
	f.call(pat, "GET", "me", nil, 401)
	f.call(token, "POST", "logout", nil, 200)
	f.call(token, "GET", "me", nil, 401)
	f.call("", "POST", "login", obj{"login": "admin", "password": f.pass}, 401)
}
func TestBrowserBoundary(t *testing.T) {
	f := setup(t)
	for _, origin := range []string{"", "null", "http://elsewhere.example", "http://evil.localhost:3190"} {
		r := httptest.NewRequest("POST", f.a.cfg.URL.String()+"/api/logout", nil)
		r.AddCookie(&http.Cookie{Name: sessionName, Value: f.admin})
		r.Header.Set("Origin", origin)
		rw := httptest.NewRecorder()
		f.a.ServeHTTP(rw, r)
		if rw.Code != 403 {
			t.Fatal("cross-origin mutation accepted")
		}
	}
	f.call(f.admin, "GET", "me", nil, 200)
	r := httptest.NewRequest("GET", "http://wrong.invalid/api/users", nil)
	rw := httptest.NewRecorder()
	f.a.ServeHTTP(rw, r)
	if rw.Code != 421 {
		t.Fatal("unrecognized host")
	}
	f.call(f.admin, "POST", "workspaces", obj{"name": "../dev", "template": "alpine"}, 400)
	f.call(f.admin, "POST", "workspaces", obj{"name": "test", "template": "alpine", "bind": "/"}, 400)
}
func TestRightsAndSharing(t *testing.T) {
	f := setup(t)
	first := f.user("alice", "developer")
	second := f.user("bob", "developer")
	ops := f.user("ops", "operator")
	auditor := f.user("auditor", "auditor")
	w := f.running(f.workspace(first, "source"))
	path := "workspaces/" + w.ID
	for _, p := range []string{"audit", "users", "status", "insights"} {
		f.call(second, "GET", p, nil, 403)
	}
	f.call(auditor, "GET", "audit", nil, 200)
	f.call(auditor, "POST", "workspaces", obj{"name": "sandbox", "template": "alpine"}, 403)
	f.call(second, "GET", path, nil, 404)
	f.call(second, "GET", path+"/history", nil, 404)
	f.call(ops, "POST", path+"/exec", obj{"command": "id"}, 403)
	f.call(first, "PATCH", path, obj{"shares": obj{"bob": "view"}}, 200)
	f.call(second, "GET", path, nil, 200)
	f.call(second, "POST", path+"/grant", obj{"port": 8080}, 403)
	f.call(first, "PATCH", path, obj{"shares": obj{"bob": "connect"}}, 200)
	f.call(second, "POST", path+"/stop", obj{}, 403)
	f.call(second, "PATCH", path, obj{"shares": obj{}}, 403)
	grant := parse[map[string]string](f.call(second, "POST", path+"/grant", obj{"port": 8080}, 200))
	exchange := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", grant["url"], strings.NewReader("ticket="+grant["ticket"]))
		r.Header.Set("Origin", f.a.cfg.URL.String())
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rw := httptest.NewRecorder()
		f.a.ServeHTTP(rw, r)
		return rw
	}
	rw := exchange()
	if rw.Code != 303 || exchange().Code != 401 {
		t.Fatal("one use ticket required")
	}
	appCookie := rw.Result().Cookies()[0]
	if !appCookie.HttpOnly || appCookie.Domain != "" {
		t.Fatal("app cookie must be host-only")
	}
	auth := func(port int) bool { _, _, ok := f.a.appIdentity(digest(appCookie.Value), w.ID, port, ""); return ok }
	if !auth(8080) || auth(9000) {
		t.Fatal("port restrictions")
	}
	f.call(first, "PATCH", path, obj{"shares": obj{}}, 200)
	if auth(8080) {
		t.Fatal("revoked share survived")
	}
	f.call(f.admin, "POST", "organizations", obj{"name": "other", "title": "Other"}, 200)
	if f.request(second, "other", "GET", "/api/workspaces", nil).Code != 403 {
		t.Fatal("cross-organization list")
	}
	if f.request(f.admin, "other", "GET", "/api/"+path, nil).Code != 404 {
		t.Fatal("cross-organization target")
	}
	f.call(f.admin, "PATCH", "users/alice", obj{"disabled": true}, 200)
	f.call(first, "GET", "me", nil, 401)
	if cur, _ := f.a.ws(w.ID); cur.Status != "stopping" {
		t.Fatal("deactivation must stop workspace")
	}
}
func TestGroupsTemplateACLAndVersion(t *testing.T) {
	f := setup(t)
	dev := f.user("member", "developer")
	f.call(f.admin, "PUT", "roles/reviewer", []string{audit, insights}, 200)
	f.call(f.admin, "PUT", "groups/design", Group{Bonus: 2, Role: "reviewer"}, 200)
	f.call(f.admin, "PUT", "roles/admin", []string{create}, 400)
	f.call(dev, "PUT", "groups/a", obj{}, 403)
	o, _ := f.a.org(defaultOrg)
	tmpl := o.Templates["alpine"]
	tmpl.Groups = []string{"design"}
	tmpl.Cost = 3
	f.call(f.admin, "PUT", "templates/alpine", tmpl, 200)
	f.call(f.admin, "PUT", "templates/alpine", tmpl, 409)
	f.call(dev, "POST", "workspaces", obj{"name": "denied", "template": "alpine"}, 404)
	f.call(f.admin, "PUT", "members/member", Member{Role: "developer", Budget: 1, Groups: []string{"design", "design"}}, 400)
	f.call(f.admin, "PUT", "members/member", Member{Role: "developer", Budget: 1, Groups: []string{"design"}}, 200)
	f.call(dev, "GET", "audit", nil, 200)
	w := f.running(f.workspace(dev, "granted"))
	f.call(dev, "POST", "workspaces", obj{"name": "more", "template": "alpine"}, 409)
	tmpl.Version++
	tmpl.CPU = 2
	f.call(f.admin, "PUT", "templates/alpine", tmpl, 200)
	o.Policy.RequireLatest = true
	f.call(f.admin, "PUT", "policy", o.Policy, 200)
	f.call(dev, "POST", "workspaces/"+w.ID+"/grant", obj{"port": 3000}, 403)
	w.Status = "stopped"
	f.a.save(w)
	updated := parse[Workspace](f.call(dev, "POST", "workspaces/"+w.ID+"/start", obj{}, 200))
	if updated.Template.Version != 3 || updated.Template.CPU != 2 {
		t.Fatal("update requirement")
	}
	f.call(f.admin, "DELETE", "groups/design", nil, 409)
	f.call(f.admin, "DELETE", "roles/reviewer", nil, 409)
}
func TestConcurrentQuota(t *testing.T) {
	f := setup(t)
	o, _ := f.a.org(defaultOrg)
	o.Policy.Budget = 3
	o.Policy.MaxWorkspaces = 0
	f.a.saveOrg(o)
	var count atomic.Int64
	var wg sync.WaitGroup
	for n := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rw := f.request(f.admin, defaultOrg, "POST", "/api/workspaces", obj{"name": fmt.Sprintf("box-%02d", n), "template": "alpine"})
			switch rw.Code {
			case 200:
				count.Add(1)
			case 409:
			default:
				t.Errorf("unexpected %d", rw.Code)
			}
		}()
	}
	wg.Wait()
	if count.Load() != 3 || len(f.a.inOrg(defaultOrg)) != 3 {
		t.Fatalf("over/under allocation %d", count.Load())
	}
	for range 3 {
		if _, ok := f.a.claim(); !ok {
			t.Fatal("unclaimed job")
		}
	}
	if _, ok := f.a.claim(); ok {
		t.Fatal("double lease")
	}
}
func TestScheduleRetentionAndPool(t *testing.T) {
	f := setup(t)
	a := f.a
	o, _ := a.org(defaultOrg)
	o.Policy.Zone = "UTC"
	o.Policy.QuietStart = 22
	o.Policy.QuietEnd = 6
	o.Policy.Idle = 10
	o.Policy.Dormant = 1
	o.Policy.DeleteAfter = 2
	a.saveOrg(o)
	w := f.running(f.workspace(f.admin, "scheduled"))
	w.Active = now() - 700
	a.save(w)
	scan := func(clock time.Time, want string) {
		t.Helper()
		a.write(func(q query) { a.schedule(q, o, clock) })
		w, _ = a.ws(w.ID)
		if w.Status != want {
			t.Fatalf("got %s want %s", w.Status, want)
		}
	}
	scan(time.Now(), "stopping")
	n := time.Date(2026, 2, 15, 23, 0, 0, 0, time.UTC)
	w.Status = "stopped"
	w.Changed = n.Unix()
	w.Schedule = "0 * * * *"
	w.NextStart = n.Unix()
	a.save(w)
	scan(n, "stopped")
	scan(n.Add(7*time.Hour), "starting")
	w.Status = "stopped"
	w.Changed = now() - 86401
	w.NextStart = 0
	a.save(w)
	scan(time.Now(), "dormant")
	scan(time.Now().Add(49*time.Hour), "deleting")
	tmpl := o.Templates["alpine"]
	tmpl.Warm = 1
	o.Templates["alpine"] = tmpl
	a.saveOrg(o)
	scan(n.Add(8*time.Hour), "deleting")
	var pooled Workspace
	for _, v := range a.inOrg(o.Name) {
		if v.Owner == "" {
			pooled = f.running(v)
		}
	}
	if pooled.ID == "" {
		t.Fatal("no pool")
	}
	start := f.workspace(f.admin, "claim")
	if start.ID != pooled.ID || start.Status != "running" {
		t.Fatal("did not claim")
	}
	for _, bad := range []string{"@weekly", "not valid", "CRON_TZ=UTC 0 0 * * *"} {
		if _, err := nextTime(bad, o.Policy, n); err == nil {
			t.Fatal("unexpected cron")
		}
	}
}
func TestSCIMLifecycle(t *testing.T) {
	f := setup(t)
	path := "/scim/v2/Users"
	post := func(tok, m, p string, v any, status int) string {
		t.Helper()
		r := f.request(tok, "", m, path+p, v)
		if r.Code != status {
			t.Fatalf("%s %s got %d", m, p, r.Code)
		}
		return r.Body.String()
	}
	post(f.admin, "GET", "", nil, 401)
	svc := f.a.cfg.SCIM
	post(svc, "POST", "", obj{"userName": "managed", "emails": []obj{{"value": "managed@example.test"}}}, 201)
	post(svc, "GET", "/admin", nil, 404)
	raw := post(svc, "GET", "?filter=userName%20eq%20%22managed%22", nil, 200)
	if !strings.Contains(raw, "managed@example.test") {
		t.Fatal("missing filter result")
	}
	session := f.a.issue("managed", 3600, "OIDC")
	post(svc, "PATCH", "/managed", obj{"Operations": []obj{{"op": "replace", "path": "active", "value": false}}}, 200)
	f.call(session, "GET", "me", nil, 401)
	post(svc, "DELETE", "/managed", nil, 204)
}
func TestConfigAndStorage(t *testing.T) {
	f := setup(t)
	f.call(f.admin, "PUT", "site", obj{"brand": "Studio", "banner": "local"}, 200)
	if !strings.Contains(f.call("", "GET", "public", nil, 200), "Studio") {
		t.Fatal("branding")
	}
	if f.request(f.admin, "", "GET", "/metrics", nil).Code != 200 {
		t.Fatal("metrics")
	}
	if f.request("", "", "GET", "/healthz", nil).Code != 200 {
		t.Fatal("health")
	}
	info, err := os.Stat(f.a.cfg.Dir + "/platform.db")
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("database mode")
	}
	data := f.call(f.admin, "GET", "organization", nil, 200)
	if !json.Valid([]byte(data)) {
		t.Fatal("invalid JSON")
	}
}

func TestBatchRollbackAndServiceAccount(t *testing.T) {
	f := setup(t)
	svc := parse[map[string]string](f.call(f.admin, "POST", "service-accounts", obj{"name": "build-bot", "role": "developer", "days": 7}, 200))["token"]
	f.call(svc, "POST", "sessions", obj{"label": "renew", "days": 1}, 403)
	a := f.workspace(svc, "a")
	b := f.workspace(svc, "b")
	a.Status = "stopped"
	b.Status = "stopped"
	f.a.save(a)
	f.a.save(b)
	o, _ := f.a.org(defaultOrg)
	o.Policy.UserBudget = 1
	f.a.saveOrg(o)
	batch := obj{"action": "start", "ids": []string{a.ID, b.ID}}
	f.call(svc, "POST", "workspaces/batch", batch, 409)
	for _, w := range f.a.inOrg(defaultOrg) {
		if w.Status != "stopped" {
			t.Fatal("partial batch")
		}
	}
	o.Policy.UserBudget = 2
	f.a.saveOrg(o)
	f.call(svc, "POST", "workspaces/batch", batch, 200)
	for _, w := range f.a.inOrg(defaultOrg) {
		if w.Status != "starting" {
			t.Fatal("uncommitted batch")
		}
	}
	rotated := parse[map[string]string](f.call(f.admin, "POST", "service-accounts/build-bot/rotate", obj{"days": 7}, 200))["token"]
	f.call(svc, "GET", "me", nil, 401)
	f.call(rotated, "GET", "me", nil, 200)
	f.call("", "POST", "login", obj{"login": "build-bot", "password": f.pass}, 401)
	o.Policy.MaxMembers = 2
	f.a.saveOrg(o)
	f.call(f.admin, "POST", "service-accounts", obj{"name": "extra", "role": "developer", "days": 7}, 409)
	if _, ok := f.a.user("extra"); ok {
		t.Fatal("member limit rollback")
	}
}

func TestPortAndBrowserRestrictions(t *testing.T) {
	f := setup(t)
	w := f.running(f.workspace(f.admin, "ports"))
	w.Template.Port = 9000
	f.a.save(w)
	path := "workspaces/" + w.ID
	o, _ := f.a.org(defaultOrg)
	o.Policy.NoPorts = true
	f.a.saveOrg(o)
	f.call(f.admin, "POST", path+"/grant", obj{"port": 8080}, 403)
	f.call(f.admin, "POST", path+"/grant", obj{"port": 9000}, 200)
	o.Policy.BrowserOnly = true
	f.a.saveOrg(o)
	f.call(f.admin, "POST", path+"/grant", obj{}, 403)
	f.call(f.admin, "POST", path+"/exec", obj{"command": "id"}, 403)
	f.call(f.admin, "GET", path+"/ssh", nil, 403)
	f.call(f.admin, "GET", path+"/terminal", nil, 403)
}

func TestTemplateSchedule(t *testing.T) {
	p := Policy{Zone: "Asia/Shanghai", MaxRuntime: 240, Idle: 180}
	w := Workspace{Started: time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC).Unix()}
	w.Active = w.Started
	tmpl := Template{StopSchedule: "30 17 * * *", Idle: 40, MaxRuntime: 90}
	if reason := stopReason(p, tmpl, w, w.Started+29*60); reason != "" {
		t.Fatal("early stop", reason)
	}
	if reason := stopReason(p, tmpl, w, w.Started+30*60); reason != "template schedule" {
		t.Fatal("timezone", reason)
	}
	tmpl.StopSchedule = ""
	if reason := stopReason(p, tmpl, w, w.Started+41*60); reason != "idle" {
		t.Fatal("idle", reason)
	}
	w.Active = w.Started + 89*60
	if reason := stopReason(p, tmpl, w, w.Started+90*60); reason != "max runtime" {
		t.Fatal("runtime", reason)
	}
}
func TestShareIndexLifecycle(t *testing.T) {
	f := setup(t)
	dev := f.user("developer", "developer")
	w := f.running(f.workspace(f.admin, "private"))
	path := "workspaces/" + w.ID
	visible := func() int { return len(parse[[]Workspace](f.call(dev, "GET", "workspaces", nil, 200))) }
	if visible() != 0 {
		t.Fatal("private workspace visible")
	}
	f.call(f.admin, "PATCH", path, obj{"shares": obj{"developer": "view"}}, 200)
	if visible() != 1 {
		t.Fatal("missing share")
	}
	f.call(f.admin, "PATCH", path, obj{"shares": obj{}}, 200)
	if visible() != 0 {
		t.Fatal("unrevoked share")
	}
}
