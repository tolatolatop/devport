package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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
