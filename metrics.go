package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"runtime"
	"time"
)

type usage struct {
	Name      string `json:"name"`
	Starts    int64  `json:"starts"`
	Seconds   int64  `json:"seconds"`
	Running   int    `json:"running"`
	Count     int    `json:"count"`
	Cost      int    `json:"cost"`
	Prebuilds int    `json:"prebuilds"`
}

func (a *App) metricsRoutes() {
	a.get("insights", func(i Identity, rw http.ResponseWriter, r *http.Request) any {
		must(i.can(insights))
		results := map[string]*usage{}
		for name := range i.Org.Templates {
			results[name] = &usage{Name: name}
		}
		a.each("SELECT name,starts,seconds FROM usage WHERE org=?", []any{i.Org.Name}, func(row *sql.Rows) {
			var u usage
			check(row.Scan(&u.Name, &u.Starts, &u.Seconds))
			results[u.Name] = &u
		})
		for _, w := range a.inOrg(i.Org.Name) {
			u := results[w.Template.Name]
			u.Count++
			if w.Status == "running" {
				u.Running++
				u.Seconds += max(now()-w.Started, 0)
			}
			if w.reserved() {
				u.Cost += w.Template.Cost
			}
			if w.Owner == "" {
				u.Prebuilds++
			}
		}
		return results
	})
	a.get("status", func(i Identity, rw http.ResponseWriter, r *http.Request) any {
		must(i.Admin)
		regions := map[string]bool{}
		for name, e := range a.engines {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			regions[name] = e.Ping(ctx) == nil
			cancel()
		}
		nodes := map[string]int64{}
		a.each("SELECT name,heartbeat FROM nodes WHERE heartbeat>?", []any{now() - 45}, func(row *sql.Rows) { var name string; var at int64; check(row.Scan(&name, &at)); nodes[name] = at })
		return map[string]any{"postgres": a.pg, "regions": regions, "nodes": nodes, "node": a.cfg.Node, "workers": a.cfg.Workers, "requests": a.requests.Load(), "goroutines": runtime.NumGoroutine()}
	})
	a.mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if !match(a.cfg.Metrics, bearer(r)) {
			must(a.identity(a.query, r).Admin)
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		fmt.Fprintf(w, "# TYPE devport_http_requests_total counter\ndevport_http_requests_total %d\n# TYPE devport_heap_bytes gauge\ndevport_heap_bytes %d\ndevport_goroutines %d\n", a.requests.Load(), m.HeapAlloc, runtime.NumGoroutine())
		a.each("SELECT org,status,count(*) FROM workspaces GROUP BY org,status", nil, func(row *sql.Rows) {
			var org, status string
			var n int
			check(row.Scan(&org, &status, &n))
			fmt.Fprintf(w, "devport_workspaces{org=%q,status=%q} %d\n", org, status, n)
		})
		a.each("SELECT org,name,starts,seconds FROM usage", nil, func(row *sql.Rows) {
			var org, name string
			var starts, seconds int64
			check(row.Scan(&org, &name, &starts, &seconds))
			fmt.Fprintf(w, "devport_starts_total{org=%q,template=%q} %d\ndevport_completed_seconds_total{org=%q,template=%q} %d\n", org, name, starts, org, name, seconds)
		})
	})
}
