package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type rule struct {
	Claim  string   `json:"claim"`
	Value  string   `json:"value"`
	Org    string   `json:"org"`
	Role   string   `json:"role"`
	Groups []string `json:"groups"`
}
type SSO struct {
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	rules    []rule
	auto     bool
}
type loginState struct{ Verifier, Nonce string }

func (a *App) initSSO(ctx context.Context) {
	issuer := os.Getenv("DP_OIDC_ISSUER")
	if issuer == "" {
		return
	}
	if !strings.HasPrefix(issuer, "https://") && !strings.HasPrefix(issuer, "http://127.0.0.1:") {
		panic("OIDC issuer requires HTTPS")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	provider, err := oidc.NewProvider(ctx, issuer)
	check(err)
	id := os.Getenv("DP_OIDC_CLIENT_ID")
	if id == "" {
		panic("missing DP_OIDC_CLIENT_ID")
	}
	s := &SSO{verifier: provider.Verifier(&oidc.Config{ClientID: id}), auto: os.Getenv("DP_OIDC_SIGNUP") == "true"}
	s.oauth = oauth2.Config{ClientID: id, ClientSecret: os.Getenv("DP_OIDC_CLIENT_SECRET"), Endpoint: provider.Endpoint(), RedirectURL: a.cfg.URL.String() + "/auth/callback", Scopes: strings.Fields(env("DP_OIDC_SCOPES", "openid profile email"))}
	check(json.Unmarshal([]byte(env("DP_OIDC_RULES", "[]")), &s.rules))
	for _, v := range s.rules {
		if !slug.MatchString(v.Org) || v.Claim == "" || v.Value == "" || !slug.MatchString(v.Role) {
			panic("invalid DP_OIDC_RULES")
		}
	}
	a.oidc = s
}
func (a *App) identityRoutes() {
	if a.cfg.SCIM != "" {
		a.scimRoutes()
	}
	if a.oidc == nil {
		return
	}
	a.mux.HandleFunc("GET /auth/oidc", func(w http.ResponseWriter, r *http.Request) {
		state := random(32)
		s := loginState{Verifier: oauth2.GenerateVerifier(), Nonce: random(24)}
		a.exec("INSERT INTO oidc_states(id,expires,data) VALUES(?,?,?)", digest(state), now()+300, encode(s))
		a.setCookie(w, "dp_oidc", state, 300)
		http.Redirect(w, r, a.oidc.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(s.Verifier), oidc.Nonce(s.Nonce)), http.StatusFound)
	})
	a.mux.HandleFunc("GET /auth/callback", a.callback)
}
func (a *App) callback(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	must(match(state, cookieValue(r, "dp_oidc")))
	a.setCookie(w, "dp_oidc", "", -1)
	var raw string
	a.write(func(q query) {
		must(q.one("SELECT data FROM oidc_states WHERE id=? AND expires>?", digest(state), now()).into(&raw))
		q.exec("DELETE FROM oidc_states WHERE id=?", digest(state))
	})
	s := parse[loginState](raw)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	token, err := a.oidc.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(s.Verifier))
	require(err == nil, 401, "OIDC 令牌交换失败")
	rawID, _ := token.Extra("id_token").(string)
	id, err := a.oidc.verifier.Verify(ctx, rawID)
	require(err == nil && match(id.Nonce, s.Nonce) && id.Subject != "", 401, "OIDC 身份验证失败")
	var claims map[string]any
	must(id.Claims(&claims) == nil)
	var session string
	a.write(func(q query) {
		u := a.oidc.sync(q, id.Issuer+"\n"+id.Subject, claims)
		session = q.issue(u.Name, a.cfg.SessionHours*3600, "OIDC")
		q.event(Identity{User: u, IP: remote(r), Org: Organization{Name: defaultOrg}}, "login", u.Name, "OIDC")
	})
	a.setCookie(w, sessionName, session, a.cfg.SessionHours*3600)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
func claimMatches(v any, want string) bool {
	if s, ok := v.(string); ok {
		return s == want
	}
	arr, _ := v.([]any)
	for _, x := range arr {
		if s, ok := x.(string); ok && s == want {
			return true
		}
	}
	return false
}

// The first matching rule selects the role for an org. Additional matching
// rules contribute group membership, but never grant site administration.
func (s *SSO) sync(q query, subject string, claims map[string]any) User {
	email, _ := claims["email"].(string)
	email = strings.ToLower(email)
	verified, _ := claims["email_verified"].(bool)
	require(verified && validEmail(email), 403, "身份提供方必须验证邮箱")
	var username string
	linked := q.one("SELECT username FROM subjects WHERE subject=?", subject).into(&username)
	if !linked {
		var existing string
		if q.one("SELECT data FROM users WHERE email=?", email).into(&existing) {
			u := parse[User](existing)
			// Only SCIM pre-provisioned accounts may be linked by verified email.
			var other string
			must(u.Source == "scim" && !q.one("SELECT subject FROM subjects WHERE username=?", u.Name).into(&other))
			username = u.Name
		} else {
			must(s.auto)
			preferred, _ := claims["preferred_username"].(string)
			username = strings.ToLower(preferred)
			if _, ok := q.user(username); ok || !slug.MatchString(username) {
				username = "u-" + digest(subject)[:12]
			}
			u := User{Name: username, Email: email, Source: "oidc", Created: now()}
			q.exec("INSERT INTO users(name,email,password,data) VALUES(?,?,'',?)", username, email, encode(u))
		}
		q.exec("INSERT INTO subjects(subject,username) VALUES(?,?)", subject, username)
	}
	u, ok := q.user(username)
	must(ok && !u.Disabled)
	matches := map[string]Member{}
	for _, v := range s.rules {
		if !claimMatches(claims[v.Claim], v.Value) {
			continue
		}
		m := matches[v.Org]
		if m.Role == "" {
			m.Role = v.Role
			m.Synced = true
		}
		for _, g := range v.Groups {
			if !slices.Contains(m.Groups, g) {
				m.Groups = append(m.Groups, g)
			}
		}
		matches[v.Org] = m
	}
	if len(s.rules) == 0 && u.Source == "oidc" {
		matches[defaultOrg] = Member{Role: "developer", Synced: true}
	}
	for _, o := range objects[Organization](q, "SELECT data FROM orgs") {
		old := o.Members[u.Name]
		if m, ok := matches[o.Name]; ok {
			must(o.roleExists(m.Role) && validGroups(o, m.Groups))
			must(len(o.directoryGroups(m)) == 0)
			m.Groups = append(m.Groups, o.directoryGroups(old)...)
			if encode(old) != encode(m) {
				o.Members[u.Name] = m
				q.saveOrg(o)
				q.event(system(o.Name), "oidc.sync", u.Name, encode(m))
			}
		} else if old.Synced {
			delete(o.Members, u.Name)
			q.saveOrg(o)
			q.shutdownUser(u.Name, o.Name)
			q.event(system(o.Name), "oidc.remove", u.Name, "")
		}
	}
	return u
}
