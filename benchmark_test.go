package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// Compare the same access decision with many unrelated workspaces in one
// organization. The requester owns 4 and is a read-only guest on 2 more.
func BenchmarkWorkspaceVisibility(b *testing.B) {
	f := setup(b)
	token := f.user("reader", "developer")
	f.a.write(func(q query) {
		o, _ := q.org(defaultOrg)
		for n := range 1000 {
			w := Workspace{Org: defaultOrg, ID: random(12), Status: "running", Owner: "admin", Name: fmt.Sprintf("workspace-%04d", n), Template: o.Templates["alpine"]}
			if n < 4 {
				w.Owner = "reader"
			} else if n < 6 {
				w.Shares = map[string]string{"reader": "view"}
			}
			q.save(w)
			if len(w.Shares) > 0 {
				q.indexShares(w)
			}
		}
	})
	user, ok := f.a.session(digest(token), defaultOrg, "")
	if !ok {
		b.Fatal("session")
	}
	for _, scan := range []bool{true, false} {
		key := "indexed"
		if scan {
			key = "full-scan"
		}
		b.Run(key, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var list []Workspace
				if scan {
					list = f.a.inOrg(user.Org.Name)
				} else {
					list = f.a.visible(user)
				}
				n := 0
				for _, w := range list {
					if user.access(w) != "" {
						n++
					}
				}
				if n != 6 {
					b.Fatal("incorrect access count")
				}
			}
		})
	}
	b.Run("authenticated-handler", func(b *testing.B) {
		r := httptest.NewRequest(http.MethodGet, f.a.cfg.URL.String()+"/api/workspaces", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		b.ReportAllocs()
		for b.Loop() {
			rw := httptest.NewRecorder()
			f.a.ServeHTTP(rw, r)
			if rw.Code != 200 {
				b.Fatal(rw.Code)
			}
		}
	})
}

// Exercise an authenticated, allowed request including the policy decision.
// With DP_TEST_DATABASE_URL set, use the disposable PostgreSQL database that
// scripts/test-postgres.sh already initialized for the replica test.
func BenchmarkAppAuthorization(b *testing.B) {
	var q query
	if dsn := os.Getenv("DP_TEST_DATABASE_URL"); dsn != "" {
		s := openStore(b.TempDir(), dsn)
		b.Cleanup(func() { s.db.Close() })
		q = s.query
	} else {
		q = setup(b).a.query
	}
	o, ok := q.org(defaultOrg)
	if !ok {
		b.Fatal("expected an initialized test database")
	}
	w := Workspace{ID: random(12), Name: "bench-" + random(4), Owner: "admin", Org: o.Name,
		Template: o.Templates["dsh-test"], Status: "running", Build: 1}
	q.save(w)
	session, grant := digest(q.issue("admin", 600, "Web")), digest(random(32))
	q.exec("INSERT INTO grants(token,session_id,workspace,port,expires,kind) VALUES(?,?,?,?,?,'app')", grant, session, w.ID, 3080, now()+600)
	b.Cleanup(func() {
		q.exec("DELETE FROM sessions WHERE token=?", session)
		q.exec("DELETE FROM workspaces WHERE id=?", w.ID)
	})
	b.Run("separate", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var sid, org string
			if !q.one("SELECT g.session_id,w.org FROM grants g JOIN workspaces w ON w.id=g.workspace WHERE g.token=? AND g.workspace=? AND g.port=? AND g.kind='app' AND g.expires>?", grant, w.ID, 3080, now()).into(&sid, &org) {
				b.Fatal("grant")
			}
			i, ok := q.session(sid, org, "")
			current, exists := q.ws(w.ID)
			if !ok || !exists || !canUse(i, current) || i.Org.Policy.BrowserOnly && !i.browser() || current.Template.Port != 3080 && !i.Org.Policy.extraPorts() {
				b.Fatal("authorization")
			}
		}
	})
	b.Run("joined", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, ok := q.appIdentity(grant, w.ID, 3080, ""); !ok {
				b.Fatal("authorization")
			}
		}
	})
}
