package main

import (
	"net/http"
	"strings"
)

// A site administrator invites one email into one organization. The capability
// is single-use and can never select a role, create a site admin or reset a user.
func (a *App) registrationRoutes() {
	a.mutate("POST", "invitations", func(q query, i Identity, r *http.Request) any {
		must(i.Admin)
		in := read[struct{ Email string }](r)
		email := strings.ToLower(strings.TrimSpace(in.Email))
		valid(validEmail(email), "请填写有效邮箱")
		var name string
		require(!q.one("SELECT name FROM users WHERE email=?", email).into(&name), 409, "邮箱已使用")
		token, expires := random(32), now()+900
		q.exec("DELETE FROM invitations WHERE org=? AND email=?", i.Org.Name, email)
		q.exec("INSERT INTO invitations(token,org,email,issuer,expires) VALUES(?,?,?,?,?)", digest(token), i.Org.Name, email, i.Name, expires)
		q.event(i, "invite.create", email, "developer")
		return map[string]any{"invite": token, "expires": expires}
	})
	a.mux.HandleFunc("POST /api/register", func(w http.ResponseWriter, r *http.Request) {
		in := read[struct{ Name, Email, Password, Invite string }](r)
		name, email := strings.ToLower(strings.TrimSpace(in.Name)), strings.ToLower(strings.TrimSpace(in.Email))
		valid(slug.MatchString(name) && validEmail(email), "请检查用户名和邮箱")
		token := digest(in.Invite)
		var org, issuer string
		require(len(in.Invite) == 64 && a.one("SELECT org,issuer FROM invitations WHERE token=? AND email=? AND expires>?", token, email, now()).into(&org, &issuer), 403, "邀请无效或过期")
		// Hash outside the transaction, then consume the invitation atomically.
		release := a.cpuSlot()
		defer release()
		hash := hashPassword(in.Password)
		u := User{Name: name, Email: email, Source: "local", Created: now()}
		a.write(func(q query) {
			require(q.exec("DELETE FROM invitations WHERE token=? AND org=? AND issuer=? AND email=? AND expires>?", token, org, issuer, email, now()) == 1, 403, "邀请无效或过期")
			admin, ok := q.user(issuer)
			must(ok && admin.Admin && !admin.Disabled)
			var existing string
			require(!q.one("SELECT name FROM users WHERE name=? OR email=?", name, email).into(&existing), 409, "用户名或邮箱已使用")
			o, ok := q.org(org)
			found(ok)
			o.Members[name] = Member{Role: "developer"}
			q.saveOrg(o)
			q.exec("INSERT INTO users(name,email,password,data) VALUES(?,?,?,?)", name, email, hash, encode(u))
			q.exec("DELETE FROM invitations WHERE email=?", email)
			q.event(Identity{User: u, Org: o, IP: remote(r)}, "user.register", u.Name, issuer)
		})
		respond(w, http.StatusCreated, map[string]any{"user": u, "org": org})
	})
}
