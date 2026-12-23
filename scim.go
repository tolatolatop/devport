package main

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

const scimUserSchema = "urn:ietf:params:scim:schemas:core:2.0:User"

var scimFilter = regexp.MustCompile(`(?i)^userName eq "([^"]+)"$`)

type scimUser struct {
	Schemas []string `json:"schemas"`
	ID      string   `json:"id,omitempty"`
	Name    string   `json:"userName"`
	Active  *bool    `json:"active"`
	Emails  []struct {
		Value   string `json:"value"`
		Primary bool   `json:"primary"`
	} `json:"emails"`
}

func scimView(u User) map[string]any {
	return map[string]any{"schemas": []string{scimUserSchema}, "id": u.Name, "userName": u.Name, "active": !u.Disabled, "emails": []any{map[string]any{"value": u.Email, "primary": true}}}
}
func (a *App) scimRoutes() {
	a.mux.HandleFunc("/scim/v2/Users", a.scimUsers)
	a.mux.HandleFunc("/scim/v2/Users/{id}", a.scimUsers)
}
func (a *App) scimUsers(w http.ResponseWriter, r *http.Request) {
	require(match(a.cfg.SCIM, bearer(r)), 401, "SCIM token required")
	id := r.PathValue("id")
	i := system(defaultOrg)
	i.Name = "@scim"
	i.IP = remote(r)
	if r.Method == "GET" {
		if id != "" {
			u, ok := a.user(id)
			found(ok && u.Source == "scim")
			respond(w, 200, scimView(u))
			return
		}
		var filter string
		if raw := r.URL.Query().Get("filter"); raw != "" {
			parts := scimFilter.FindStringSubmatch(raw)
			valid(len(parts) == 2, "only userName eq is supported")
			filter = strings.ToLower(parts[1])
		}
		list := []any{}
		for _, u := range objects[User](a.query, "SELECT data FROM users ORDER BY name") {
			if u.Source == "scim" && (filter == "" || filter == u.Name) {
				list = append(list, scimView(u))
			}
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("startIndex"))
		start = min(max(start, 1), len(list)+1)
		count, err := strconv.Atoi(r.URL.Query().Get("count"))
		if err != nil {
			count = 100
		}
		count = min(max(count, 0), 1000, len(list)-start+1)
		respond(w, 200, map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:ListResponse"}, "totalResults": len(list), "itemsPerPage": count, "startIndex": start, "Resources": list[start-1 : start-1+count]})
		return
	}
	if id == "" && r.Method == "POST" {
		in := read[scimUser](r)
		name := strings.ToLower(in.Name)
		email := ""
		for _, e := range in.Emails {
			if e.Primary || email == "" {
				email = strings.ToLower(e.Value)
			}
		}
		valid(slug.MatchString(name) && validEmail(email), "userName must be a slug and email is required")
		u := User{Name: name, Email: email, Source: "scim", Created: now(), Disabled: in.Active != nil && !*in.Active}
		a.write(func(q query) {
			var existing string
			require(!q.one("SELECT name FROM users WHERE email=? OR name=?", email, name).into(&existing), 409, "account exists")
			q.exec("INSERT INTO users(name,email,password,data) VALUES(?,?,'',?)", name, email, encode(u))
			if a.oidc == nil || len(a.oidc.rules) == 0 {
				o, _ := q.org(defaultOrg)
				o.Members[name] = Member{Role: "developer"}
				q.saveOrg(o)
			}
			q.event(i, "scim.create", name, "")
		})
		respond(w, 201, scimView(u))
		return
	}
	require(id != "" && (r.Method == "PATCH" || r.Method == "DELETE"), 405, "method not supported")
	active := false
	if r.Method == "PATCH" {
		in := read[struct {
			Schemas    []string
			Operations []struct {
				Op, Path string
				Value    *bool
			}
		}](r)
		valid(len(in.Operations) == 1, "expected one operation")
		op := in.Operations[0]
		valid(strings.EqualFold(op.Op, "replace") && strings.EqualFold(op.Path, "active") && op.Value != nil, "only replace active is supported")
		active = *op.Value
	}
	var u User
	a.write(func(q query) {
		var ok bool
		u, ok = q.user(id)
		found(ok && u.Source == "scim")
		u.Disabled = !active
		q.saveUser(u)
		if !active {
			q.revoke(id)
			q.shutdownUser(id, "")
		}
		q.event(i, "scim.active", id, strconv.FormatBool(active))
	})
	if r.Method == "DELETE" {
		w.WriteHeader(204)
		return
	}
	respond(w, 200, scimView(u))
}
