package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

func (o Organization) roleExists(name string) bool {
	_, a := standard[name]
	_, b := o.Roles[name]
	return a || b
}
func (i Identity) orgAdmin() bool { return i.Admin || i.Org.Members[i.Name].Role == "admin" }
func (i Identity) mayManage(m Member) bool {
	if i.orgAdmin() {
		return true
	}
	if !i.can(members) || m.Role == "admin" {
		return false
	}
	x := Identity{User: User{Name: "#test"}, Org: Organization{Roles: i.Org.Roles, Groups: i.Org.Groups, Members: map[string]Member{"#test": m}}}
	for _, p := range permissions {
		if x.can(p) && !i.can(p) {
			return false
		}
	}
	return true
}
func (a *App) adminRoutes() {
	a.get("organization", func(i Identity, w http.ResponseWriter, r *http.Request) any {
		return a.organizationView(i)
	})
	a.mutate("PUT", "site", func(q query, i Identity, r *http.Request) any {
		must(i.Admin)
		in := read[struct{ Brand, Banner string }](r)
		valid(strings.TrimSpace(in.Brand) != "" && len(in.Brand) <= 60 && len(in.Banner) <= 1024, "请检查站点名称和公告长度")
		q.put("brand", in.Brand)
		q.put("banner", in.Banner)
		q.event(i, "site.brand", in.Brand, "")
		return true
	})
	a.mutate("POST", "organizations", func(q query, i Identity, r *http.Request) any {
		must(i.Admin)
		in := read[struct{ Name, Title string }](r)
		valid(slug.MatchString(in.Name) && len(in.Title) > 0 && len(in.Title) <= 80, "请检查组织标识和名称")
		_, exists := q.org(in.Name)
		require(!exists, 409, "组织标识已存在")
		o := newOrg(in.Name, in.Title)
		o.Members[i.Name] = Member{Role: "admin"}
		q.initOrg(o)
		q.event(i, "organization.create", o.Name, o.Title)
		return o
	})
	a.mutate("PUT", "policy", func(q query, i Identity, r *http.Request) any {
		must(i.can(policy))
		p := read[Policy](r)
		valid(p.valid(), "请检查配额、时区、静默时间和清理配置")
		if p.Zone != i.Org.Policy.Zone {
			q.reschedule(i.Org.Name, p)
		}
		i.Org.Policy = p
		q.saveOrg(i.Org)
		q.event(i, "policy.update", i.Org.Name, encode(p))
		return p
	})
	a.mutate("PUT", "members/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.can(members))
		name := r.PathValue("name")
		old := i.Org.Members[name]
		must(i.mayManage(old) && !old.Synced && name != i.Name)
		u, ok := q.user(name)
		found(ok)
		must(u.Source != "service" || i.Admin && old.Role != "")
		m := read[Member](r)
		m.Synced = false
		valid(i.Org.roleExists(m.Role) && m.Budget >= 0 && m.Budget <= 1000000 && validGroups(i.Org, m.Groups), "角色、组或配额无效")
		require(slices.Equal(i.Org.directoryGroups(old), i.Org.directoryGroups(m)), 409, "目录组的成员需通过 SCIM 修改")
		must(i.mayManage(m))
		i.Org.Members[name] = m
		q.saveOrg(i.Org)
		q.event(i, "member.update", name, encode(m))
		return m
	})
	a.mutate("DELETE", "members/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.can(members))
		name := r.PathValue("name")
		m, ok := i.Org.Members[name]
		found(ok)
		must(i.mayManage(m) && !m.Synced && name != i.Name)
		delete(i.Org.Members, name)
		q.saveOrg(i.Org)
		q.shutdownUser(name, i.Org.Name)
		q.event(i, "member.remove", name, "")
		return true
	})
	a.mutate("PUT", "groups/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.orgAdmin())
		name := r.PathValue("name")
		g := read[Group](r)
		previous := i.Org.Groups[name]
		valid(g.Directory == "" || g.Directory == previous.Directory, "目录组由 SCIM 创建")
		g.Directory = previous.Directory
		valid(slug.MatchString(name) && g.Bonus >= 0 && g.Bonus <= 1000000 && (g.Role == "" || i.Org.roleExists(g.Role) && g.Role != "admin"), "请检查组名、角色和附加配额")
		i.Org.Groups[name] = g
		q.saveOrg(i.Org)
		q.event(i, "group.update", name, encode(g))
		return g
	})
	a.mutate("DELETE", "groups/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.orgAdmin())
		name := r.PathValue("name")
		_, ok := i.Org.Groups[name]
		found(ok)
		require(i.Org.Groups[name].Directory == "", 409, "目录组需通过 SCIM 删除")
		for _, m := range i.Org.Members {
			require(!slices.Contains(m.Groups, name), 409, "组仍有成员")
		}
		for _, t := range i.Org.Templates {
			require(!slices.Contains(t.Groups, name), 409, "模板仍在使用此组")
		}
		delete(i.Org.Groups, name)
		q.saveOrg(i.Org)
		q.event(i, "group.delete", name, "")
		return true
	})
	a.mutate("PUT", "roles/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.orgAdmin())
		name := r.PathValue("name")
		_, reserved := standard[name]
		valid(slug.MatchString(name) && !reserved, "角色名无效或为内置角色")
		list := read[[]string](r)
		valid(len(list) <= len(permissions), "权限过多")
		for _, p := range list {
			valid(slices.Contains(permissions, p), "未知权限")
		}
		i.Org.Roles[name] = list
		q.saveOrg(i.Org)
		q.event(i, "role.update", name, encode(list))
		return true
	})
	a.mutate("DELETE", "roles/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.orgAdmin())
		name := r.PathValue("name")
		_, ok := i.Org.Roles[name]
		found(ok)
		for _, m := range i.Org.Members {
			require(m.Role != name, 409, "角色仍有成员")
		}
		for _, g := range i.Org.Groups {
			require(g.Role != name, 409, "角色仍绑定到组")
		}
		delete(i.Org.Roles, name)
		q.saveOrg(i.Org)
		q.event(i, "role.delete", name, "")
		return true
	})
	a.mutate("PUT", "templates/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.can(templates))
		t := read[Template](r)
		old := i.Org.Templates[t.Name]
		// A retired slave may still be referenced by old template versions.
		disableRetired := a.fleet != nil && t.Disabled && old.Version > 0 && old.Region == t.Region
		valid(t.Name == r.PathValue("name") && t.valid(i.Org) && (disableRetired || a.validRegion(q, t.Region)), "请检查模板名称、区域、端口、镜像和资源限制")
		require(t.Version == old.Version, 409, "模板已变更，请刷新后再试")
		if old.Version != 0 {
			valid(t.Kind == old.Kind && t.Region == a.regionName(old.Region), "已有模板不能修改类型或区域，请新建模板")
		}
		t.Version++
		i.Org.Templates[t.Name] = t
		q.saveOrg(i.Org)
		q.version(i.Org.Name, t)
		q.event(i, "template.publish", t.Name, fmt.Sprintf("v%d %s", t.Version, t.Image))
		return t
	})
	a.get("templates/{name}/versions", func(i Identity, w http.ResponseWriter, r *http.Request) any {
		must(i.can(templates))
		return objects[Template](a.query, "SELECT data FROM versions WHERE org=? AND name=? ORDER BY version DESC LIMIT 100", i.Org.Name, r.PathValue("name"))
	})
	a.get("audit", func(i Identity, w http.ResponseWriter, r *http.Request) any {
		must(i.can(audit))
		values := r.URL.Query()
		sqlText := "SELECT id,at_time,org,actor,action,target,detail,ip FROM events WHERE org=?"
		args := []any{i.Org.Name}
		for _, key := range []string{"actor", "action", "target"} {
			if v := values.Get(key); v != "" {
				sqlText += " AND " + key + "=?"
				args = append(args, v)
			}
		}
		if v, _ := strconv.ParseInt(values.Get("before"), 10, 64); v > 0 {
			sqlText += " AND id<?"
			args = append(args, v)
		}
		limit, _ := strconv.Atoi(values.Get("limit"))
		if limit <= 0 || limit > 1000 {
			limit = 100
		}
		return a.events(sqlText+" ORDER BY id DESC LIMIT ?", append(args, limit)...)
	})
}
func (q query) events(query string, args ...any) []Event {
	list := []Event{}
	q.each(query, args, func(row *sql.Rows) {
		var e Event
		check(row.Scan(&e.ID, &e.At, &e.Org, &e.Actor, &e.Action, &e.Target, &e.Detail, &e.IP))
		list = append(list, e)
	})
	return list
}

func (a *App) organizationView(i Identity) map[string]any {
	o := i.Org
	caps := []string{}
	for _, p := range permissions {
		if i.can(p) {
			caps = append(caps, p)
		}
	}
	if !i.can(members) && !i.orgAdmin() {
		for name := range o.Members {
			if name != i.Name {
				o.Members[name] = Member{}
			}
		}
	}
	for name, t := range o.Templates {
		t.Region = a.regionName(t.Region)
		o.Templates[name] = t
		if !i.allowed(t) || t.Disabled && !i.can(templates) {
			delete(o.Templates, name)
		}
	}
	return map[string]any{"org": o, "mode": a.cfg.Mode, "permissions": caps, "available": permissions, "roles": standard, "admin": i.orgAdmin(), "regions": a.regions(), "git": len(a.git) > 0, "budget": o.budget(i.Name)}
}
