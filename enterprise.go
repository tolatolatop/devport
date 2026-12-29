package main

import (
	"net/http"
	"strconv"
)

func (a *App) enterpriseRoutes() {
	// Validate an entire batch in the same transaction. No worker can claim a
	// partially accepted batch, even when the final request exceeds quota.
	a.mutate("POST", "workspaces/batch", func(q query, i Identity, r *http.Request) any {
		in := read[struct {
			Action string
			IDs    []string
		}](r)
		valid(in.Action == "start" || in.Action == "stop" || in.Action == "update", "只允许批量启动、停止或更新")
		valid(len(in.IDs) > 0 && len(in.IDs) <= 100, "每批 1–100 个工作区")
		result := make([]Workspace, 0, len(in.IDs))
		all := q.inOrg(i.Org.Name)
		positions := map[string]int{}
		for n, w := range all {
			positions[w.ID] = n
		}
		for _, id := range in.IDs {
			w := q.authorized(i, id)
			updated := a.change(q, i, w, in.Action, "", all)
			all[positions[id]] = updated
			result = append(result, updated)
		}
		q.event(i, "batch."+in.Action, i.Org.Name, strconv.Itoa(len(result)))
		a.signal()
		return result
	})
	a.mutate("POST", "service-accounts", func(q query, i Identity, r *http.Request) any {
		must(i.Admin)
		in := read[struct {
			Name, Role string
			Days       int
		}](r)
		valid(slug.MatchString(in.Name) && i.Org.roleExists(in.Role) && in.Role != "admin" && in.Days > 0 && in.Days <= 90, "检查服务账号、角色和令牌期限")
		u := User{Name: in.Name, Email: in.Name + "@service.invalid", Source: "service", Created: now()}
		var existing string
		require(!q.one("SELECT name FROM users WHERE name=? OR email=?", u.Name, u.Email).into(&existing), 409, "服务账号已存在")
		q.exec("INSERT INTO users(name,email,password,data) VALUES(?,?,'',?)", u.Name, u.Email, encode(u))
		i.Org.Members[u.Name] = Member{Role: in.Role}
		q.saveOrg(i.Org)
		q.event(i, "service.create", u.Name, in.Role)
		return map[string]string{"token": q.issue(u.Name, in.Days*86400, "Service")}
	})
	a.mutate("POST", "service-accounts/{name}/rotate", func(q query, i Identity, r *http.Request) any {
		must(i.Admin)
		u, exists := q.user(r.PathValue("name"))
		_, member := i.Org.Members[u.Name]
		found(exists && member && u.Source == "service")
		must(!u.Disabled)
		in := read[struct{ Days int }](r)
		valid(in.Days >= 1 && in.Days <= 90, "令牌有效期需为 1–90 天")
		q.revoke(u.Name)
		q.event(i, "service.rotate", u.Name, "")
		return map[string]string{"token": q.issue(u.Name, in.Days*86400, "Service")}
	})
}
