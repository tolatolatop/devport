package main

import (
	"slices"
	"strings"
	"testing"
)

func TestInvitationRegistration(t *testing.T) {
	exerciseRegistration(t, setup(t))
}

// Exercise the same invitation transaction on SQLite and PostgreSQL.
func exerciseRegistration(t *testing.T, f *fixture) {
	t.Helper()
	const org, email, name = "signup-lab", "signup@example.test", "signup"
	f.call(f.admin, "POST", "organizations", obj{"name": org, "title": "Signup Lab"}, 200)
	f.call("", "POST", "invitations", obj{"email": email}, 401)
	f.call(f.admin, "POST", "invitations", obj{"email": "invalid"}, 400)
	f.call(f.admin, "POST", "invitations", obj{"email": "admin@dev.local"}, 409)
	issue := func() string {
		t.Helper()
		r := f.request(f.admin, org, "POST", "/api/invitations", obj{"email": " Signup@Example.Test "})
		if r.Code != 200 {
			t.Fatalf("issue invitation returned %d", r.Code)
		}
		in := parse[struct {
			Invite  string
			Expires int64
		}](r.Body.String())
		var hash string
		if len(in.Invite) != 64 || in.Expires <= now() || !f.a.one("SELECT token FROM invitations WHERE org=? AND email=?", org, email).into(&hash) || hash != digest(in.Invite) {
			t.Fatal("expected a time-limited invitation with only its digest stored")
		}
		return in.Invite
	}
	body := obj{"email": email, "name": name, "password": f.pass}
	const register = "register"
	f.call("", "POST", register, body, 403)
	body["invite"] = issue()
	f.a.exec("UPDATE invitations SET expires=? WHERE org=?", now()-1, org)
	f.call("", "POST", register, body, 403)
	body["invite"] = issue()
	token := issue()
	f.call("", "POST", register, body, 403)
	body["invite"] = token
	body["email"] = "other@example.test"
	f.call("", "POST", register, body, 403)
	body["email"] = email
	body["admin"] = true
	f.call("", "POST", register, body, 400)
	delete(body, "admin")
	body["password"] = "short"
	f.call("", "POST", register, body, 400)
	body["password"] = f.pass
	o, _ := f.a.org(org)
	o.Policy.MaxMembers = 1
	f.a.saveOrg(o)
	f.call("", "POST", register, body, 409)
	if _, ok := f.a.user(name); ok {
		t.Fatal("signup persisted a user after a quota failure")
	}
	o.Policy.MaxMembers = 2
	f.a.saveOrg(o)
	// Both HTTP requests try to use the invitation. The seat failure above
	// must not have consumed it and just one concurrent caller may succeed.
	result := make(chan int, 2)
	for range 2 {
		go func() { result <- f.request("", "", "POST", "/api/register", body).Code }()
	}
	codes := []int{<-result, <-result}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{201, 403}) {
		t.Fatalf("concurrent registration status %v", codes)
	}
	f.call("", "POST", register, body, 403)
	u, ok := f.a.user(name)
	o, _ = f.a.org(org)
	if !ok || u.Admin || u.Source != "local" || u.Email != email || o.Members[name].Role != "developer" {
		t.Fatal("wrong registered identity")
	}
	var sessions int
	f.a.one("SELECT count(*) FROM sessions WHERE username=?", name).into(&sessions)
	if sessions != 0 {
		t.Fatal("registration unexpectedly created a login session")
	}
	login := parse[struct{ Token string }](f.call("", "POST", "login", obj{"login": email, "password": f.pass, "cli": true}, 200)).Token
	f.call(login, "GET", "organization", nil, 403)
	if f.request(login, org, "GET", "/api/organization", nil).Code != 200 || f.request(login, org, "POST", "/api/invitations", obj{"email": "more@example.test"}).Code != 403 {
		t.Fatal("membership or invitation privilege escaped its scope")
	}
	audit := f.request(f.admin, org, "GET", "/api/audit", nil)
	if audit.Code != 200 || !strings.Contains(audit.Body.String(), "user.register") || strings.Contains(audit.Body.String(), token) || strings.Contains(audit.Body.String(), f.pass) {
		t.Fatal("registration audit missing or contains credentials")
	}
}

func TestInvitationIssuerRevoked(t *testing.T) {
	f := setup(t)
	f.user("issuer", "developer")
	f.call(f.admin, "PATCH", "users/issuer", obj{"admin": true}, 200)
	other := f.a.issue("issuer", 3600, "CLI")
	const email = "invited@example.test"
	in := parse[struct{ Invite string }](f.call(other, "POST", "invitations", obj{"email": email}, 200))
	f.call(f.admin, "PATCH", "users/issuer", obj{"disabled": true}, 200)
	f.call("", "POST", "register", obj{"invite": in.Invite, "email": email, "name": "invited", "password": f.pass}, 403)
}
