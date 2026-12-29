package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"runtime"
	"time"

	"github.com/tolatolatop/devport/internal/database"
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
		check(a.EachUsage(i.Org.Name, func(_, name string, starts, seconds int64) {
			results[name] = &usage{Name: name, Starts: starts, Seconds: seconds}
		}))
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
		if a.fleet != nil {
			for _, rec := range a.slaveRecords() {
				n, _ := a.fleet.get(rec.Name)
				regions[rec.Name] = n.online() && n.resources.Docker
			}
		}
		nodes := map[string]int64{}
		a.each("SELECT name,heartbeat FROM nodes WHERE heartbeat>?", []any{now() - 45}, func(row *sql.Rows) { var name string; var at int64; check(row.Scan(&name, &at)); nodes[name] = at })
		kind := a.db.Kind()
		return map[string]any{"mode": a.cfg.Mode, "database": kind, "postgres": kind == database.Postgres, "regions": regions, "nodes": nodes, "node": a.cfg.Node, "workers": a.cfg.Workers, "requests": a.requests.Load(), "goroutines": runtime.NumGoroutine()}
	})
	a.mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if !match(a.cfg.Metrics, bearer(r)) {
			must(a.identity(a.query, r).Admin)
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		if a.fleet != nil {
			for _, rec := range a.slaveRecords() {
				n, _ := a.fleet.get(rec.Name)
				fmt.Fprintf(w, "devport_slave_up{name=%q} %d\ndevport_slave_docker_up{name=%q} %d\ndevport_slave_last_seen_seconds{name=%q} %d\n", rec.Name, boolGauge(n.online()), rec.Name, boolGauge(n.online() && n.resources.Docker), rec.Name, n.seen)
			}
		}
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		fmt.Fprintf(w, "# TYPE devport_http_requests_total counter\ndevport_http_requests_total %d\n# TYPE devport_heap_bytes gauge\ndevport_heap_bytes %d\ndevport_goroutines %d\n", a.requests.Load(), m.HeapAlloc, runtime.NumGoroutine())
		a.each("SELECT org,status,count(*) FROM workspaces GROUP BY org,status", nil, func(row *sql.Rows) {
			var org, status string
			var n int
			check(row.Scan(&org, &status, &n))
			fmt.Fprintf(w, "devport_workspaces{org=%q,status=%q} %d\n", org, status, n)
		})
		check(a.EachUsage("", func(org, name string, starts, seconds int64) {
			fmt.Fprintf(w, "devport_starts_total{org=%q,template=%q} %d\ndevport_completed_seconds_total{org=%q,template=%q} %d\n", org, name, starts, org, name, seconds)
		}))
	})
}

func boolGauge(ok bool) int {
	if ok {
		return 1
	}
	return 0
}
