package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tolatolatop/devport/internal/database"
)

// Use an isolated file by default. The database test scripts supply a fresh,
// disposable server database shared by every connection pool in this test.
func TestDatabaseReplicas(t *testing.T) {
	dsn := os.Getenv("DP_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = (&url.URL{Scheme: "sqlite", Path: filepath.Join(t.TempDir(), "replicas.db")}).String()
	}
	// Simultaneous first boot must create one deployment, including on a
	// brand-new SQLite file where both pools attempt to enable WAL.
	var stores [2]*Store
	var group sync.WaitGroup
	start := make(chan struct{})
	for n := range stores {
		dir := t.TempDir()
		group.Go(func() {
			<-start
			stores[n] = openStore(dir, dsn)
		})
	}
	close(start)
	group.Wait()
	primary, replica := stores[0], stores[1]
	defer primary.db.Close()
	defer replica.db.Close()
	if primary.Instance == "" || primary.Instance != replica.Instance {
		t.Fatal("inconsistent deployment identity")
	}
	var n int
	primary.one("SELECT count(*) FROM users").into(&n)
	if n != 0 {
		t.Fatal("expected empty test database")
	}
	t.Setenv("DP_ADMIN_PASSWORD", random(18))
	for _, s := range stores {
		dir := t.TempDir()
		group.Go(func() { s.bootstrap(dir) })
	}
	group.Wait()
	primary.one("SELECT count(*) FROM events WHERE action='site.init'").into(&n)
	if n != 1 {
		t.Fatalf("expected one site initialization, got %d", n)
	}
	token := primary.issue("admin", 600, "Web")
	if _, ok := replica.session(digest(token), defaultOrg, ""); !ok {
		t.Fatal("replica rejected session")
	}
	first := &App{Store: primary}
	second := &App{Store: replica}
	for n := range 30 {
		group.Go(func() {
			target := []*App{first, second}[n%2]
			target.write(func(q query) {
				o, _ := q.org(defaultOrg)
				w := Workspace{ID: random(12), Name: fmt.Sprintf("box-%d", n), Owner: "admin", Org: o.Name, Template: o.Templates["alpine"]}
				if quota(o, q.inOrg(o.Name), w, true) == "" {
					q.transition(system(o.Name), &w, "starting", "test")
				}
			})
		})
	}
	group.Wait()
	if len(primary.inOrg(defaultOrg)) != 8 {
		t.Fatal("replica quota race")
	}
	seen := sync.Map{}
	for n := range 2 {
		group.Go(func() {
			target := []*App{first, second}[n]
			for {
				w, ok := target.claim()
				if !ok {
					return
				}
				if _, loaded := seen.LoadOrStore(w.ID, true); loaded {
					t.Errorf("duplicate lease: %s", w.ID)
				}
			}
		})
	}
	group.Wait()
	primary.one("SELECT count(*) FROM workspaces WHERE lease>?", time.Now().Unix()).into(&n)
	if n != 8 {
		t.Fatalf("leases %d", n)
	}
	primary.exec("UPDATE workspaces SET lease=1 WHERE id=?", primary.inOrg(defaultOrg)[0].ID)
	if _, ok := second.claim(); !ok {
		t.Fatal("failed to recover expired lease")
	}
	grant := digest(random(32))
	primary.exec("INSERT INTO grants(token,session_id,workspace,port,expires,kind) VALUES(?,?,?,?,?,'app')",
		grant, digest(token), primary.inOrg(defaultOrg)[0].ID, 3080, now()+600)
	primary.db.Close()
	if _, ok := replica.session(digest(token), defaultOrg, ""); !ok {
		t.Fatal("session lost on failover")
	}
	replica.revoke("admin")
	if _, ok := replica.session(digest(token), defaultOrg, ""); ok {
		t.Fatal("revoked session accepted")
	}
	if replica.one("SELECT 1 FROM grants WHERE token=?", grant).into(&n) {
		t.Fatal("revoked session did not cascade to grants")
	}
	t.Run("slave assignments", func(t *testing.T) { exerciseSlaveAssignments(t, replica) })
	t.Run("directory", func(t *testing.T) { exerciseDirectory(t, setupAt(t, dsn)) })
	t.Run("inbox", func(t *testing.T) { exerciseInbox(t, setupAt(t, dsn)) })
	t.Run("registration", func(t *testing.T) { exerciseRegistration(t, setupAt(t, dsn)) })
	t.Run("persistence", func(t *testing.T) { exercisePersistence(t, setupAt(t, dsn)) })
	t.Run("unique keys", func(t *testing.T) { exerciseUniqueKeys(t, replica) })
	t.Run("OIDC links", func(t *testing.T) { exerciseSubjects(t, replica) })
}

func exerciseSubjects(t *testing.T, s *Store) {
	oidc := &SSO{auto: true}
	issuer := "https://identity.example.test/" + strings.Repeat("tenant/", 120) + "\n"
	// Same long issuer, case-sensitive subjects. Both users must be able to
	// return to their own account, and neither link can be reused for admin.
	s.write(func(q query) {
		for range 2 {
			for name, subject := range map[string]string{"first-oidc": "Employee", "second-oidc": "employee"} {
				u := oidc.sync(q, issuer+subject, obj{"email": name + "@example.test", "email_verified": true, "preferred_username": name})
				if u.Name != name {
					t.Fatalf("subject resolved to %q, want %q", u.Name, name)
				}
			}
		}
	})
	if err := s.db.Write(t.Context(), func(q database.Queries) error {
		_, err := q.Exec("INSERT INTO subjects(subject,username) VALUES(?,'admin')", issuer+"Employee")
		return err
	}); err == nil {
		t.Fatal("duplicate OIDC subject accepted")
	}
}

func exercisePersistence(t *testing.T, f *fixture) {
	a := f.a
	at := now()
	payload := strings.Repeat("中文🔐", 7000)
	a.write(func(q query) {
		q.put("brand", "old")
		q.put("brand", "工作区🚀")
		check(q.Heartbeat(a.cfg.Node, at-60))
		check(q.Heartbeat(a.cfg.Node, at))
		check(q.SaveGitLink("admin", "git", "old"))
		check(q.SaveGitLink("admin", "git", payload))
		check(q.RecordStart(defaultOrg, "alpine"))
		check(q.AddSeconds(defaultOrg, "alpine", 42))
		check(q.RecordStart(defaultOrg, "alpine"))
		check(q.RecordStart("outside", "alpine"))
	})
	var stored string
	if !a.one("SELECT payload FROM git_links WHERE username='admin' AND provider='git'").into(&stored) || stored != payload || a.setting("brand", "") != "工作区🚀" {
		t.Fatal("lost data in setting or large UTF-8 payload")
	}
	status := parse[struct {
		Database database.Kind
		Postgres bool
		Nodes    map[string]int64
	}](f.call(f.admin, "GET", "status", nil, 200))
	if status.Database != a.db.Kind() || status.Postgres != (status.Database == database.Postgres) || status.Nodes[a.cfg.Node] != at {
		t.Fatalf("incorrect database or heartbeat in status: %+v", status)
	}
	totals := parse[map[string]usage](f.call(f.admin, "GET", "insights", nil, 200))
	if u := totals["alpine"]; u.Starts != 2 || u.Seconds != 42 {
		t.Fatalf("incorrect organization counters: %+v", u)
	}
	metrics := f.request(f.admin, "", "GET", "/metrics", nil)
	if metrics.Code != 200 || !strings.Contains(metrics.Body.String(), `devport_starts_total{org="outside",template="alpine"} 1`) {
		t.Fatal("metrics omitted an organization")
	}
}

func exerciseUniqueKeys(t *testing.T, s *Store) {
	w := s.inOrg(defaultOrg)[0]
	w.Shares = map[string]string{"inbox": "view"}
	s.write(func(q query) {
		q.save(w)
		q.save(w)
		q.indexShares(w)
		for range 2 {
			check(q.SaveDirectory("Groups", "first", "研发", "研发", "ID-1", "研发"))
		}
		check(q.SaveDirectory("Groups", "second", "support", "support", "id-1", "support"))
	})
	for name, conflict := range map[string]func(database.Queries) error{
		"workspace name": func(q database.Queries) error {
			return q.SaveWorkspace(random(12), w.Org, w.Owner, w.Name, "wrong", "{}")
		},
		"directory name": func(q database.Queries) error {
			return q.SaveDirectory("Groups", "other", "研发", "研发", "another", "wrong")
		},
		"directory external ID": func(q database.Queries) error {
			return q.SaveDirectory("Groups", "other", "other", "other", "ID-1", "wrong")
		},
	} {
		if err := s.db.Write(t.Context(), conflict); err == nil {
			t.Errorf("%s conflict silently updated an unrelated row", name)
		}
	}
	var lease int64
	if got, ok := s.ws(w.ID); !ok || encode(got) != encode(w) || !s.one("SELECT lease FROM workspaces WHERE id=?", w.ID).into(&lease) || lease == 0 {
		t.Fatal("workspace changed or lease lost during save")
	}
	var display string
	if !s.one("SELECT display_name FROM directory WHERE kind='Groups' AND id='first'").into(&display) || display != "研发" {
		t.Fatal("conflicting directory update changed the original group")
	}
	s.exec("DELETE FROM workspaces WHERE id=?", w.ID)
	var n int
	if s.one("SELECT 1 FROM workspace_shares WHERE workspace=?", w.ID).into(&n) {
		t.Fatal("workspace removal did not cascade to shares")
	}
}

func exerciseSlaveAssignments(t *testing.T, store *Store) {
	rec := slaveRecord{Name: "node-one", Created: now()}
	hash := digest(random(32))
	w := Workspace{ID: random(12), Org: defaultOrg, Owner: "admin", Name: "slave-box", Slave: rec.Name,
		Template: Template{Name: "alpine", CPU: 2, Memory: 4096, Region: "auto"}}
	store.write(func(q query) {
		q.exec("INSERT INTO slaves(name,token_hash,pending_hash,data) VALUES(?,'',?,?)", rec.Name, hash, encode(rec))
		q.transition(system(w.Org), &w, "starting", "test")
	})
	if allowed, pending := store.slaveAuth(rec.Name, hash); !allowed || !pending {
		t.Fatal("missing pending credential")
	}
	store.exec("UPDATE slaves SET token_hash=?,pending_hash='' WHERE name=?", hash, rec.Name)
	if allowed, pending := store.slaveAuth(rec.Name, hash); !allowed || pending {
		t.Fatal("missing current credential")
	}
	if a := store.allocations("")[rec.Name]; a != (allocation{Workspaces: 1, CPU: 2, Memory: 4096}) {
		t.Fatal("incorrect allocation", a)
	}
	if _, err := store.Exec("DELETE FROM slaves WHERE name=?", rec.Name); err == nil {
		t.Fatal("removed a bound slave")
	}
	if len(store.allocations(w.ID)) != 0 {
		t.Fatal("double counting the restarting workspace")
	}
	legacy := &App{Store: store}
	if _, ok := legacy.claim(); ok {
		t.Fatal("legacy worker claimed a slave job")
	}
	master := &App{Store: store, fleet: newFleet()}
	if job, ok := master.claim(); !ok || job.ID != w.ID {
		t.Fatal("master failed to claim a slave job")
	}
	store.write(func(q query) { q.transition(system(w.Org), &w, "stopped", "test") })
	if a := store.allocations("")[rec.Name]; a != (allocation{Workspaces: 1}) {
		t.Fatal("stop did not free reservation", a)
	}
	w.Template.CPU = 4
	store.write(func(q query) { q.transition(system(w.Org), &w, "starting", "update") })
	if a := store.allocations("")[rec.Name]; a.CPU != 4 {
		t.Fatal("rebuild quota", a)
	}
	store.exec("DELETE FROM workspaces WHERE id=?", w.ID)
	if len(store.allocations("")) != 0 {
		t.Fatal("stale foreign key")
	}
	store.exec("DELETE FROM slaves WHERE name=?", rec.Name)
}
