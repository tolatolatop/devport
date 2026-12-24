package main

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// This integration test must use a disposable empty database. The script in
// scripts/ creates an isolated PostgreSQL container and tears it down on exit.
func TestPostgresReplicas(t *testing.T) {
	dsn := os.Getenv("DP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use make postgres-test")
	}
	primary := openStore(t.TempDir(), dsn)
	defer primary.db.Close()
	var n int
	primary.one("SELECT count(*) FROM users").into(&n)
	if n != 0 {
		t.Fatal("expected empty test database")
	}
	pass := random(18)
	t.Setenv("DP_ADMIN_PASSWORD", pass)
	primary.bootstrap(t.TempDir())
	replica := openStore(t.TempDir(), dsn)
	defer replica.db.Close()
	if primary.Instance != replica.Instance {
		t.Fatal("inconsistent deployment identity")
	}
	token := primary.issue("admin", 600, "Web")
	if _, ok := replica.session(digest(token), defaultOrg, ""); !ok {
		t.Fatal("replica rejected session")
	}
	first := &App{Store: primary}
	second := &App{Store: replica}
	var group sync.WaitGroup
	for n := range 30 {
		group.Add(1)
		go func() {
			defer group.Done()
			target := []*App{first, second}[n%2]
			target.write(func(q query) {
				o, _ := q.org(defaultOrg)
				w := Workspace{ID: random(12), Name: fmt.Sprintf("pg-%d", n), Owner: "admin", Org: o.Name, Template: o.Templates["alpine"]}
				if quota(o, q.inOrg(o.Name), w, true) == "" {
					q.transition(system(o.Name), &w, "starting", "test")
				}
			})
		}()
	}
	group.Wait()
	if len(primary.inOrg(defaultOrg)) != 8 {
		t.Fatal("replica quota race")
	}
	seen := sync.Map{}
	for n := range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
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
		}()
	}
	group.Wait()
	primary.one("SELECT count(*) FROM workspaces WHERE lease>?", time.Now().Unix()).into(&n)
	if n != 8 {
		t.Fatalf("leases %d", n)
	}
	primary.exec("UPDATE workspaces SET lease=1 WHERE name=(SELECT min(name) FROM workspaces)")
	if _, ok := second.claim(); !ok {
		t.Fatal("failed to recover expired lease")
	}
	primary.db.Close()
	if _, ok := replica.session(digest(token), defaultOrg, ""); !ok {
		t.Fatal("session lost on failover")
	}
	replica.revoke("admin")
	if _, ok := replica.session(digest(token), defaultOrg, ""); ok {
		t.Fatal("revoked session accepted")
	}
	t.Run("directory", func(t *testing.T) { exerciseDirectory(t, setupAt(t, dsn)) })
	t.Run("inbox", func(t *testing.T) { exerciseInbox(t, setupAt(t, dsn)) })
	t.Run("registration", func(t *testing.T) { exerciseRegistration(t, setupAt(t, dsn)) })
}
