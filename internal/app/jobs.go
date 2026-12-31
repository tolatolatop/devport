package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/tolatolatop/devport/internal/engine"
	"github.com/tolatolatop/devport/internal/slave"
)

func (a *App) claim() (w Workspace, ok bool) {
	// A legacy worker must never consume a job that requires a live slave,
	// even if operators accidentally point both deployments at one database.
	const pending = "SELECT data FROM workspaces WHERE status IN ('starting','stopping','deleting') AND lease<?"
	const order = " ORDER BY lease,id LIMIT 1"
	filter := " AND NOT EXISTS (SELECT 1 FROM slave_assignments a WHERE a.workspace=workspaces.id)"
	if a.fleet != nil {
		filter = " AND EXISTS (SELECT 1 FROM slave_assignments a WHERE a.workspace=workspaces.id)"
	}
	pendingJobs := pending + filter + order
	var raw string
	if !a.one(pendingJobs, now()).into(&raw) {
		return
	}
	a.write(func(q query) {
		if !q.one(pendingJobs, now()).into(&raw) {
			return
		}
		w = parse[Workspace](raw)
		q.exec("UPDATE workspaces SET lease=? WHERE id=?", now()+120, w.ID)
		ok = true
	})
	return
}
func (a *App) startWorkers(ctx context.Context, wg *sync.WaitGroup) {
	for n := 0; n < a.cfg.Workers; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tick := time.NewTicker(3 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-a.ready:
				case <-tick.C:
				}
				a.background("provisioner", func() {
					for ctx.Err() == nil {
						w, ok := a.claim()
						if !ok {
							return
						}
						a.signal()
						a.build(ctx, w)
					}
				})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			a.background("scheduler", func() { a.maintain(ctx) })
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	a.signal()
}
func (a *App) build(parent context.Context, w Workspace) {
	ctx, cancel := context.WithTimeout(parent, 80*time.Second)
	defer cancel()
	start := time.Now()
	a.diagnose("info", "工作区", "%s/%s · %s · %s · 构建 #%d 开始", w.Org, w.Name, w.Slave, w.Status, w.Build)
	e := a.backend(w)
	a.drop(w.ID)
	var err error
	switch {
	case e == nil && w.Slave != "" && a.fleet != nil:
		err = slave.ErrOffline
	case e == nil:
		err = errors.New("未配置工作区所在区域")
	case w.Status == "starting":
		t := w.Template
		var build int
		if w.Slave != "" {
			build = w.Build
		}
		err = e.Start(ctx, engine.Spec{ID: w.ID, Build: build, Name: w.Name, Image: t.Image, Kind: t.Kind, Command: t.Command, CPU: t.CPU, Memory: t.Memory, Network: t.Network, Version: t.Version, ModelAPI: t.ModelAPI})
		if err == nil {
			err = a.awaitReady(ctx, e, w)
		}
	default:
		err = e.Stop(ctx, w.ID, w.Status == "deleting")
	}
	level, result := "info", "完成"
	if err != nil {
		level, result = "error", "操作失败"
		for _, known := range []error{slave.ErrOffline, engine.ErrMissingImage, engine.ErrNotFound, engine.ErrForeign, context.DeadlineExceeded, context.Canceled} {
			if errors.Is(err, known) {
				result = known.Error()
				break
			}
		}
	}
	a.diagnose(level, "工作区", "%s/%s · %s · %s · 构建 #%d %s · %d ms", w.Org, w.Name, w.Slave, w.Status, w.Build, result, time.Since(start).Milliseconds())
	if err != nil || a.cfg.Mode == "worker" {
		a.drop(w.ID)
	}
	a.write(func(q query) {
		current, ok := q.ws(w.ID)
		if !ok || current.Build != w.Build || current.Status != w.Status {
			return
		}
		q.exec("UPDATE workspaces SET lease=0 WHERE id=?", w.ID)
		if parent.Err() != nil {
			return
		} // a different replica can retry the idempotent job
		if w.Slave != "" && errors.Is(err, slave.ErrOffline) {
			// Keep the durable intent and the original volume location. A
			// delayed lease prevents an offline VM from starving other jobs.
			current.Problem = "计算节点或 Docker 暂时不可用，恢复后自动重试"
			q.save(current)
			q.exec("UPDATE workspaces SET lease=? WHERE id=?", now()+5, w.ID)
			return
		}
		i := system(w.Org)
		current.Problem = ""
		current.Changed = now()
		switch {
		case err != nil:
			current.Status = "error"
			current.Problem = err.Error()
			if len(current.Problem) > 300 {
				current.Problem = "Docker 操作失败"
			}
		case w.Status == "deleting":
			q.exec("DELETE FROM workspaces WHERE id=?", w.ID)
			q.exec("DELETE FROM grants WHERE workspace=?", w.ID)
			q.event(i, "workspace.deleted", w.ID, w.Name)
			q.notify(current, "deleted")
			return
		case w.Status == "starting":
			current.Status = "running"
			current.Started = now()
			current.Active = now()
			check(q.RecordStart(w.Org, w.Template.Name))
			if current.Owner != "" {
				u, found := q.user(current.Owner)
				o, _ := q.org(w.Org)
				_, member := o.Members[current.Owner]
				if !found || u.Disabled || !member && !u.Admin {
					q.transition(i, &current, "stopping", "access removed")
					a.signal()
					return
				}
			}
		default:
			current.Status = "stopped"
			current.Started = 0
		}
		q.save(current)
		q.event(i, "workspace."+current.Status, w.ID, current.Problem)
		q.notify(current, current.Status)
	})
}
func (a *App) awaitReady(ctx context.Context, e engine.Runtime, w Workspace) error {
	if w.Template.Port == 0 {
		ok, err := e.Running(ctx, w.ID)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("容器已退出")
		}
		return nil
	}
	g := a.gatewayFor(w, e)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return errors.New("应用启动超时，请检查镜像、命令和端口")
		case <-tick.C:
		}
		if n%5 == 0 {
			ok, err := e.Running(ctx, w.ID)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("容器已退出，请检查镜像和启动命令")
			}
		}
		if w.Template.Kind == "dsh" {
			if _, err := g.cookie(ctx, e, w.ID); err == nil {
				return nil
			}
		} else {
			if conn, err := g.tunnel.Dial(ctx, w.Template.Port); err == nil {
				conn.Close()
				return nil
			}
		}
	}
}
func stopReason(p Policy, t Template, w Workspace, ts int64) string {
	if t.StopSchedule != "" {
		next, err := nextTime(t.StopSchedule, p, time.Unix(w.Started, 0))
		if err == nil && next > 0 && next <= ts {
			return "template schedule"
		}
	}
	if t.MaxRuntime > 0 && (p.MaxRuntime == 0 || t.MaxRuntime < p.MaxRuntime) {
		p.MaxRuntime = t.MaxRuntime
	}
	if t.Idle > 0 && (p.Idle == 0 || t.Idle < p.Idle) {
		p.Idle = t.Idle
	}
	if p.MaxRuntime > 0 && ts-w.Started >= int64(p.MaxRuntime)*60 {
		return "max runtime"
	}
	if w.TTL > 0 && ts-w.Started >= int64(w.TTL)*60 {
		return "ttl"
	}
	if p.Idle > 0 && ts-w.Active >= int64(p.Idle)*60 {
		return "idle"
	}
	return ""
}

// The scheduler elects one scan per period inside the same short transaction used
// for quota reservations. A stopped replica leaves no persistent leader lock.
func (a *App) maintain(ctx context.Context) {
	a.gateways.Range(func(k, v any) bool {
		if v.(*gateway).touched.Load() < now()-180 {
			a.drop(k.(string))
		}
		return true
	})
	var running []Workspace
	a.write(func(q query) {
		ts := now()
		check(q.Heartbeat(a.cfg.Node, ts))
		if a.cfg.Mode == "api" || a.cfg.Mode == "proxy" {
			return
		}
		var last int64
		fmt.Sscan(q.setting("last_scan", "0"), &last)
		if ts-last < 14 {
			return
		}
		q.put("last_scan", fmt.Sprint(ts))
		q.exec("DELETE FROM nodes WHERE heartbeat<?", ts-90)
		q.exec("DELETE FROM grants WHERE expires<=?", ts)
		q.exec("DELETE FROM sessions WHERE expires<=?", ts)
		q.exec("DELETE FROM oidc_states WHERE expires<=?", ts)
		q.exec("DELETE FROM invitations WHERE expires<=?", ts)
		q.exec("DELETE FROM notifications WHERE at_time<?", ts-30*86400)
		for _, o := range objects[Organization](q, "SELECT data FROM orgs") {
			running = append(running, a.schedule(q, o, time.Unix(ts, 0))...)
		}
	})
	a.signal()
	// Take one filtered view per Docker region. A transport failure must not
	// mark healthy workspaces stopped or remove any container.
	byEngine := map[engine.Runtime][]Workspace{}
	for _, w := range running {
		if e := a.backend(w); e != nil {
			byEngine[e] = append(byEngine[e], w)
		}
	}
	var scans sync.WaitGroup
	slots := make(chan struct{}, 32)
	for e, workspaces := range byEngine {
		slots <- struct{}{}
		scans.Go(func() {
			defer func() { <-slots }()
			a.background("docker scan", func() { a.reconcile(ctx, e, workspaces) })
		})
	}
	scans.Wait()
}

func (a *App) reconcile(ctx context.Context, e engine.Runtime, workspaces []Workspace) {
	inspect, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	active, err := e.Active(inspect)
	if err != nil {
		return
	}
	for _, w := range workspaces {
		if active[w.ID] {
			continue
		}
		a.write(func(q query) {
			cur, exists := q.ws(w.ID)
			if !exists || cur.Build != w.Build || cur.Status != "running" || a.backend(cur) != e {
				return
			}
			q.transition(system(w.Org), &cur, "stopping", "container exited")
		})
		a.signal()
	}
}
func (a *App) schedule(q query, o Organization, clock time.Time) []Workspace {
	ts := clock.Unix()
	p := o.Policy
	i := system(o.Name)
	list := q.inOrg(o.Name)
	pool := map[string]int{}
	running := []Workspace{}
	for n := range list {
		w := &list[n]
		if (w.Slave != "") != (a.fleet != nil) {
			continue
		}
		t := o.Templates[w.Template.Name]
		if w.Owner == "" {
			draining := false
			if w.Slave != "" {
				rec, _ := q.slaveRecord(w.Slave)
				draining = rec.Draining
			}
			if draining || t.Disabled || w.Template.Version != t.Version || pool[t.Name] >= t.Warm {
				if !w.busy() {
					q.transition(i, w, "deleting", "pool")
				}
			} else {
				pool[t.Name]++
				if w.Status == "error" && ts-w.Changed > 300 {
					q.transition(i, w, "deleting", "pool error")
				}
				if w.Status == "running" {
					running = append(running, *w)
				}
				if w.Status == "stopped" {
					q.transition(i, w, "deleting", "pool stopped")
				}
			}
			continue
		}
		due := w.NextStart > 0 && w.NextStart <= ts
		if due {
			w.NextStart, _ = nextTime(w.Schedule, p, clock)
			q.save(*w)
		}
		switch w.Status {
		case "running":
			if reason := stopReason(p, t, *w, ts); reason != "" {
				q.transition(i, w, "stopping", reason)
			} else {
				running = append(running, *w)
			}
		case "stopped":
			if p.Dormant > 0 && ts-w.Changed >= int64(p.Dormant)*86400 {
				q.transition(i, w, "dormant", "unused")
				q.notify(*w, "dormant")
				continue
			}
			day := p.local(clock).Weekday()
			if !due || p.quiet(clock) || t.Disabled || t.NoAutostart || t.Weekdays && (day == time.Saturday || day == time.Sunday) {
				continue
			}
			user, exists := q.user(w.Owner)
			id := Identity{User: user, Org: o}
			if !exists || user.Disabled || !id.can(create) || !id.allowed(t) {
				continue
			}
			if p.RequireLatest || t.RequireLatest {
				w.Template = t
			}
			if msg := quota(o, list, *w, false); msg != "" {
				q.event(i, "schedule.denied", w.ID, msg)
				q.notify(*w, "quota")
				continue
			}
			if msg := a.place(q, w, false); msg != "" {
				q.event(i, "schedule.denied", w.ID, msg)
				continue
			}
			q.transition(i, w, "starting", "schedule")
		case "dormant":
			if p.DeleteAfter > 0 && ts-w.Changed >= int64(p.DeleteAfter)*86400 {
				q.transition(i, w, "deleting", "retention")
			}
		}
	}
	for _, t := range o.Templates {
		if t.Disabled || p.quiet(clock) {
			continue
		}
		for n := pool[t.Name]; n < t.Warm; n++ {
			id := random(12)
			w := Workspace{ID: id, Org: o.Name, Name: "warm-" + id[:12], Created: ts, Template: t, Shares: map[string]string{}}
			if quota(o, list, w, true) != "" || a.place(q, &w, true) != "" {
				break
			}
			q.transition(i, &w, "starting", "prebuild")
			list = append(list, w)
		}
	}
	return running
}
