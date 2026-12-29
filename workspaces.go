package main

import (
	"fmt"
	"net/http"
	"time"
)

func (q query) inOrg(org string) []Workspace {
	return objects[Workspace](q, "SELECT data FROM workspaces WHERE org=? ORDER BY owner,name", org)
}
func (q query) authorized(i Identity, id string) Workspace {
	w, ok := q.ws(id)
	found(ok)
	w.Access = i.access(w)
	found(w.Access != "")
	w.Latest = i.Org.Templates[w.Template.Name].Version
	return w
}
func canUse(i Identity, w Workspace) bool {
	if w.Status != "running" || (i.Org.Policy.RequireLatest || i.Org.Templates[w.Template.Name].RequireLatest) && w.Template.Version != i.Org.Templates[w.Template.Name].Version {
		return false
	}
	return i.access(w) == "connect" || i.access(w) == "owner"
}
func (q query) reschedule(org string, p Policy) {
	for _, w := range q.inOrg(org) {
		if w.Schedule != "" {
			w.NextStart, _ = nextTime(w.Schedule, p, time.Now())
			q.save(w)
		}
	}
}
func (q query) shutdownUser(name, org string) {
	for _, w := range objects[Workspace](q, "SELECT data FROM workspaces WHERE owner=?", name) {
		if org != "" && w.Org != org {
			continue
		}
		w.Schedule = ""
		w.NextStart = 0
		if w.Status == "running" || w.Status == "error" {
			q.transition(system(w.Org), &w, "stopping", "account")
		} else {
			q.save(w)
		}
	}
}
func (q query) transition(i Identity, w *Workspace, status, reason string) {
	if w.Status == "running" && w.Started > 0 {
		check(q.AddSeconds(w.Org, w.Template.Name, max(now()-w.Started, 0)))
	}
	w.Build++
	w.Status = status
	w.Changed = now()
	w.Problem = ""
	if status != "starting" {
		q.exec("DELETE FROM grants WHERE workspace=?", w.ID)
	}
	q.save(*w)
	if status == "starting" && w.Slave != "" {
		q.bindSlave(*w)
	}
	q.exec("UPDATE workspaces SET lease=0 WHERE id=?", w.ID)
	q.event(i, "workspace."+status, w.ID, fmt.Sprintf("%s/%s · #%d · %s", w.Owner, w.Name, w.Build, reason))
}
func (a *App) signal() {
	select {
	case a.ready <- struct{}{}:
	default:
	}
}
func quota(o Organization, all []Workspace, w Workspace, isNew bool) string {
	var total, personal, count int
	for _, v := range all {
		if v.ID == w.ID {
			continue
		}
		if v.Owner == w.Owner {
			count++
		}
		if !v.reserved() {
			continue
		}
		total += v.Template.Cost
		if v.Owner == w.Owner {
			personal += v.Template.Cost
		}
	}
	if w.Owner != "" {
		if isNew && o.Policy.MaxWorkspaces > 0 && count >= o.Policy.MaxWorkspaces {
			return "已达到个人工作区数量上限"
		}
		if n := o.budget(w.Owner); n > 0 && personal+w.Template.Cost > n {
			return "个人运行配额不足"
		}
	}
	if n := o.Policy.Budget; n > 0 && total+w.Template.Cost > n {
		return "组织运行配额不足"
	}
	return ""
}
func (a *App) workspaceRoutes() {
	a.get("workspaces", func(i Identity, rw http.ResponseWriter, r *http.Request) any {
		return a.workspaceList(i)
	})
	a.get("workspaces/{id}", func(i Identity, rw http.ResponseWriter, r *http.Request) any {
		w := a.authorized(i, r.PathValue("id"))
		if w.Access != "owner" && w.Access != "manage" {
			w.Shares = nil
		}
		return w
	})
	a.get("workspaces/{id}/history", func(i Identity, rw http.ResponseWriter, r *http.Request) any {
		w := a.authorized(i, r.PathValue("id"))
		return a.events("SELECT id,at_time,org,actor,action,target,detail,'' FROM events WHERE org=? AND target=? AND action LIKE 'workspace.%' ORDER BY id DESC LIMIT 50", w.Org, w.ID)
	})
	a.mutate("POST", "workspaces", func(q query, i Identity, r *http.Request) any {
		must(i.can(create))
		in := read[struct {
			Name, Template, Schedule, Slave string
			TTL                             int `json:"ttl_minutes"`
		}](r)
		t, ok := i.Org.Templates[in.Template]
		found(ok && !t.Disabled && i.allowed(t))
		if in.Slave != "" {
			valid(a.fleet != nil && a.regionName(t.Region) == "auto" && a.validRegion(q, in.Slave), "该模板不支持指定此节点")
			if in.Slave == "auto" {
				in.Slave = ""
			}
		}
		valid(slug.MatchString(in.Name), "名称需以小写字母开头，最多 40 个字符，可用数字和连字符")
		valid(in.TTL >= 0 && in.TTL <= 525600, "停止时间无效")
		valid(in.Schedule == "" || !t.NoAutostart, "此模板已禁用自动启动")
		next, err := nextTime(in.Schedule, i.Org.Policy, time.Now())
		if err != nil {
			fail(400, err.Error())
		}
		w := Workspace{ID: random(12), Org: i.Org.Name, Name: in.Name, Owner: i.Name, Template: t, Slave: in.Slave, Created: now(), Active: now(), TTL: in.TTL, Schedule: in.Schedule, NextStart: next, Shares: map[string]string{}}
		all := q.inOrg(w.Org)
		var warm Workspace
		for _, v := range all {
			require(v.Owner != w.Owner || v.Name != w.Name, 409, "已有同名工作区")
			if v.Owner == "" && v.Template.Name == t.Name && v.Template.Version == t.Version && v.Status == "running" && (in.Slave == "" || in.Slave == v.Slave) {
				if a.fleet != nil {
					n, busy := a.fleet.get(v.Slave)
					rec, ok := q.slaveRecord(v.Slave)
					if busy || !ok || rec.Draining || !n.online() || !n.resources.Docker {
						continue
					}
				} else if v.Slave != "" {
					continue
				}
				warm = v
			}
		}
		if warm.ID != "" {
			w.ID, w.Slave = warm.ID, warm.Slave
		}
		if msg := quota(i.Org, all, w, true); msg != "" {
			fail(409, msg)
		}
		if msg := a.place(q, &w, true); msg != "" {
			fail(503, msg)
		}
		if warm.ID != "" {
			w.Build = warm.Build
			w.Started = now()
			w.Status = "running"
			w.Changed = now()
			q.save(w)
			q.event(i, "workspace.claim", w.ID, w.Name)
			q.notify(w, "running")
		} else {
			q.transition(i, &w, "starting", "create")
		}
		a.signal()
		return w
	})
	a.mutate("POST", "workspaces/{id}/{verb}", func(q query, i Identity, r *http.Request) any {
		w := q.authorized(i, r.PathValue("id"))
		verb := r.PathValue("verb")
		if verb == "touch" {
			must(canUse(i, w))
			w.Active = now()
			q.save(w)
			return true
		}
		confirm := ""
		if verb == "delete" {
			confirm = read[struct{ Confirm string }](r).Confirm
		}
		w = a.change(q, i, w, verb, confirm, nil)
		a.signal()
		return w
	})
	a.mutate("PATCH", "workspaces/{id}", func(q query, i Identity, r *http.Request) any {
		w := q.authorized(i, r.PathValue("id"))
		must(w.Access == "owner")
		in := read[struct {
			TTL      *int `json:"ttl_minutes"`
			Schedule *string
			Shares   map[string]string
			Favorite *bool
		}](r)
		if in.TTL != nil {
			valid(*in.TTL >= 0 && *in.TTL <= 525600, "停止时间无效")
			w.TTL = *in.TTL
		}
		if in.Schedule != nil {
			valid(*in.Schedule == "" || !i.Org.Templates[w.Template.Name].NoAutostart, "此模板已禁用自动启动")
			n, err := nextTime(*in.Schedule, i.Org.Policy, time.Now())
			if err != nil {
				fail(400, err.Error())
			}
			w.Schedule = *in.Schedule
			w.NextStart = n
		}
		if in.Favorite != nil {
			w.Favorite = *in.Favorite
		}
		if in.Shares != nil {
			must(!i.Org.Policy.NoShare || len(in.Shares) == 0)
			for u, role := range in.Shares {
				_, ok := i.Org.Members[u]
				valid(ok && u != w.Owner && (role == "view" || role == "connect"), "共享对象或权限无效")
			}
			w.Shares = in.Shares
			q.indexShares(w)
			q.exec("DELETE FROM grants WHERE workspace=?", w.ID)
		}
		q.save(w)
		q.event(i, "workspace.settings", w.ID, encode(in))
		return w
	})
}

func (a *App) change(q query, i Identity, w Workspace, verb, confirmation string, all []Workspace) Workspace {
	must(w.Access == "owner" || w.Access == "manage")
	require(!w.busy(), 409, "工作区正忙，请稍候")
	require((w.Slave != "") == (a.fleet != nil), 409, "请使用创建该工作区的部署模式管理它")
	switch verb {
	case "start", "update":
		require(w.Status == "stopped" || w.Status == "dormant" || w.Status == "error", 409, "请先停止工作区")
		owner, ok := q.user(w.Owner)
		must(ok && !owner.Disabled)
		asOwner := Identity{User: owner, Org: i.Org}
		t, ok := i.Org.Templates[w.Template.Name]
		must(ok && !t.Disabled && asOwner.allowed(t) && asOwner.can(create))
		if verb == "update" || i.Org.Policy.RequireLatest || t.RequireLatest {
			w.Template = t
		}
		if all == nil {
			all = q.inOrg(w.Org)
		}
		if msg := quota(i.Org, all, w, false); msg != "" {
			fail(409, msg)
		}
		if msg := a.place(q, &w, false); msg != "" {
			fail(503, msg)
		}
		q.transition(i, &w, "starting", verb)
	case "stop":
		require(w.Status == "running" || w.Status == "error", 409, "工作区未运行")
		q.transition(i, &w, "stopping", "manual")
	case "delete":

		valid(confirmation == w.Name, "请准确输入工作区名称")
		q.transition(i, &w, "deleting", "manual")
	default:
		fail(404, "操作不存在")
	}

	return w
}

func (a *App) workspaceList(i Identity) []Workspace {
	list := []Workspace{}
	for _, w := range a.visible(i) {
		w.Access = i.access(w)
		if w.Access == "" {
			continue
		}
		w.Latest = i.Org.Templates[w.Template.Name].Version
		if w.Access != "owner" && w.Access != "manage" {
			w.Shares = nil
		}
		list = append(list, w)
	}
	return list
}
