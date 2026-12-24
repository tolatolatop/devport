package main

import (
	"database/sql"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func hashPassword(pass string) string {
	valid(len(pass) >= 12 && len(pass) <= 72, "密码需为 12 至 72 字节")
	v, err := bcrypt.GenerateFromPassword([]byte(pass), 11)
	check(err)
	return string(v)
}
func (a *App) cpuSlot() func() {
	select {
	case a.hashes <- struct{}{}:
		return func() { <-a.hashes }
	default:
		fail(429, "请稍后重试")
		return nil
	}
}
func (a *App) loginLimit(ip string, reset bool) {
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	if reset {
		delete(a.failures, ip)
		return
	}
	before := time.Now().Add(-time.Minute)
	if len(a.failures) > 4096 {
		for k, v := range a.failures {
			if v[len(v)-1].Before(before) {
				delete(a.failures, k)
			}
		}
		require(len(a.failures) <= 4096, 429, "请稍后重试")
	}
	times := a.failures[ip]
	for len(times) > 0 && times[0].Before(before) {
		times = times[1:]
	}
	require(len(times) < 10, 429, "登录尝试过多，请一分钟后重试")
	a.failures[ip] = append(times, time.Now())
}
func (q query) issue(user string, seconds int, label string) string {
	t := random(32)
	q.exec("INSERT INTO sessions(token,username,expires,created,label) VALUES(?,?,?,?,?)", digest(t), user, now()+int64(seconds), now(), label)
	return t
}
func (a *App) login(w http.ResponseWriter, r *http.Request) {
	in := read[struct {
		Login    string `json:"login"`
		Password string `json:"password"`
		CLI      bool   `json:"cli"`
	}](r)
	ip := remote(r)
	a.loginLimit(ip, false)
	release := a.cpuSlot()
	defer release()
	name := strings.ToLower(strings.TrimSpace(in.Login))
	var data, hash string
	ok := a.one("SELECT data,password FROM users WHERE name=? OR email=?", name, name).into(&data, &hash)
	if hash == "" {
		hash = "$2a$11$012345678901234567890uwlZ1SOmcUhJ1VWMqTFef0sXBHcc0FeO"
	}
	pass := bcrypt.CompareHashAndPassword([]byte(hash), []byte(in.Password)) == nil
	if !ok || !pass || len(in.Password) > 72 || parse[User](data).Disabled || parse[User](data).Source != "local" {
		if len(name) > 100 {
			name = "unknown"
		}
		a.event(Identity{IP: ip, User: User{Name: "@anonymous"}, Org: Organization{Name: defaultOrg}}, "login.denied", name, "")
		fail(401, "账号或密码错误，或账号已停用")
	}
	u := parse[User](data)
	var token string
	seconds := a.cfg.SessionHours * 3600
	a.write(func(q query) {
		var current string
		require(q.one("SELECT password FROM users WHERE name=? AND data=?", u.Name, data).into(&current) && match(current, hash), 401, "账号已变更")
		label := "Web"
		if in.CLI {
			label = "CLI"
		}
		token = q.issue(u.Name, seconds, label)
		q.event(Identity{User: u, IP: ip, Org: Organization{Name: defaultOrg}}, "login", u.Name, label)
	})
	a.loginLimit(ip, true)
	out := map[string]any{"user": u}
	if in.CLI {
		out["token"] = token
	} else {
		a.setCookie(w, sessionName, token, seconds)
	}
	respond(w, 200, out)
}
func (a *App) me(w http.ResponseWriter, r *http.Request) {
	id := sessionID(r)
	var raw string
	require(a.one("SELECT u.data FROM users u JOIN sessions s ON s.username=u.name WHERE s.token=? AND s.expires>?", id, now()).into(&raw), 401, "请先登录")
	u := parse[User](raw)
	require(!u.Disabled, 401, "账号已停用")
	orgs := []map[string]string{}
	for _, o := range objects[Organization](a.query, "SELECT data FROM orgs ORDER BY name") {
		if _, ok := o.Members[u.Name]; ok || u.Admin {
			orgs = append(orgs, map[string]string{"name": o.Name, "title": o.Title})
		}
	}
	respond(w, 200, map[string]any{"user": u, "orgs": orgs})
}
func (a *App) authRoutes() {
	a.mux.HandleFunc("POST /api/login", a.login)
	a.mux.HandleFunc("GET /api/me", a.me)
	a.mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		id := sessionID(r)
		if a.exec("DELETE FROM sessions WHERE token=?", id) > 0 {
			a.forgetModels(id)
		}
		a.setCookie(w, sessionName, "", -1)
		respond(w, 200, true)
	})
	a.get("sessions", func(i Identity, w http.ResponseWriter, r *http.Request) any {
		list := []any{}
		a.each("SELECT token,label,created,expires FROM sessions WHERE username=? AND expires>? ORDER BY created DESC", []any{i.Name, now()}, func(row *sql.Rows) {
			var token, label string
			var created, expires int64
			check(row.Scan(&token, &label, &created, &expires))
			list = append(list, map[string]any{"id": token[:20], "label": label, "created": created, "expires": expires, "current": token == i.Session})
		})
		return list
	})
	a.mutate("POST", "sessions", func(q query, i Identity, r *http.Request) any {
		in := read[struct {
			Label string `json:"label"`
			Days  int    `json:"days"`
		}](r)
		valid(len(in.Label) > 0 && len(in.Label) <= 60 && in.Days >= 1 && in.Days <= 90, "请输入名称和 1–90 天的有效期")
		must(i.Method == "Web" || i.Method == "CLI" || i.Method == "OIDC")
		t := q.issue(i.Name, in.Days*86400, "API · "+in.Label)
		q.event(i, "token.create", i.Name, in.Label)
		return map[string]string{"token": t}
	})
	a.mutate("DELETE", "sessions/{id}", func(q query, i Identity, r *http.Request) any {
		id := r.PathValue("id")
		valid(len(id) == 20, "无效会话 ID")
		found(q.exec("DELETE FROM sessions WHERE username=? AND substr(token,1,20)=?", i.Name, id) > 0)
		q.event(i, "session.revoke", i.Name, id)
		return true
	})
	a.mux.HandleFunc("POST /api/password", func(w http.ResponseWriter, r *http.Request) {
		i := a.identity(a.query, r)
		in := read[struct {
			Current  string `json:"current"`
			Password string `json:"password"`
		}](r)
		release := a.cpuSlot()
		defer release()
		var old string
		must(a.one("SELECT password FROM users WHERE name=?", i.Name).into(&old) && len(in.Current) <= 72 && bcrypt.CompareHashAndPassword([]byte(old), []byte(in.Current)) == nil)
		hash := hashPassword(in.Password)
		a.write(func(q query) {
			i = a.identity(q, r)
			must(q.exec("UPDATE users SET password=? WHERE name=? AND password=?", hash, i.Name, old) == 1)
			q.exec("DELETE FROM sessions WHERE username=? AND token<>?", i.Name, i.Session)
			q.event(i, "password.change", i.Name, "")
		})
		respond(w, 200, true)
	})
	a.get("users", func(i Identity, w http.ResponseWriter, r *http.Request) any {
		must(i.Admin)
		return objects[User](a.query, "SELECT data FROM users ORDER BY name")
	})
	a.mux.HandleFunc("POST /api/users", func(w http.ResponseWriter, r *http.Request) {
		must(a.identity(a.query, r).Admin)
		in := read[struct {
			Name, Email, Password, Role string
			Admin                       bool
		}](r)
		in.Name = strings.ToLower(in.Name)
		in.Email = strings.ToLower(in.Email)
		valid(slug.MatchString(in.Name) && validEmail(in.Email), "用户名使用小写字母、数字和连字符，请填写有效邮箱")
		release := a.cpuSlot()
		defer release()
		hash := hashPassword(in.Password)
		u := User{Name: in.Name, Email: in.Email, Admin: in.Admin, Created: now(), Source: "local"}
		a.write(func(q query) {
			i := a.identity(q, r)
			must(i.Admin)
			if in.Role == "" {
				in.Role = "developer"
			}
			valid(i.Org.roleExists(in.Role), "角色不存在")
			var tmp string
			require(!q.one("SELECT name FROM users WHERE name=? OR email=?", in.Name, in.Email).into(&tmp), 409, "用户名或邮箱已使用")
			q.exec("INSERT INTO users(name,email,password,data) VALUES(?,?,?,?)", u.Name, u.Email, hash, encode(u))
			i.Org.Members[u.Name] = Member{Role: in.Role}
			q.saveOrg(i.Org)
			q.event(i, "user.create", u.Name, in.Role)
		})
		respond(w, 201, u)
	})
	a.mutate("PATCH", "users/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.Admin)
		u, ok := q.user(r.PathValue("name"))
		found(ok)
		must(i.Name != u.Name)
		in := read[struct {
			Disabled *bool
			Admin    *bool
			Revoke   bool
		}](r)
		if in.Disabled != nil {
			u.Disabled = *in.Disabled
		}
		if in.Admin != nil {
			must(u.Source == "local")
			u.Admin = *in.Admin
		}
		q.saveUser(u)
		q.revoke(u.Name)
		if u.Disabled {
			q.shutdownUser(u.Name, "")
		}
		q.event(i, "user.update", u.Name, encode(in))
		return u
	})
}
