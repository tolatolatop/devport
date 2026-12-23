package main

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestDirectory(t *testing.T) {
	exerciseDirectory(t, setup(t))
}

func exerciseDirectory(t *testing.T, f *fixture) {
	t.Helper()
	send := func(method, path string, body any, status int) string {
		t.Helper()
		r := f.request(f.a.cfg.SCIM, "", method, "/scim/v2/"+path, body)
		if r.Code != status {
			t.Fatalf("%s %s: got %d want %d (%s)", method, path, r.Code, status, r.Body.String())
		}
		raw := r.Body.String()
		if status != 204 && r.Header().Get("Content-Type") != "application/scim+json" {
			t.Fatal("wrong SCIM response type")
		}
		if status >= 400 && !strings.Contains(raw, scimMessage+"Error") {
			t.Fatal("missing SCIM error schema")
		}
		if status == 201 && !strings.HasPrefix(r.Header().Get("Location"), f.a.cfg.URL.String()+"/scim/v2/"+path+"/") {
			t.Fatal("creation lacks absolute location")
		}
		return raw
	}
	send("GET", "ServiceProviderConfig", nil, 200)
	send("GET", "Groups", nil, 200)
	send("POST", "Users", obj{"userName": "admin", "emails": []obj{{"value": "taken@example.test"}}}, 409)
	first := parse[scimResource](send("POST", "Users", obj{"userName": "Dana@example.test", "externalId": "hr-01", "displayName": "Dana", "active": true,
		"schemas": []string{scimSchema + "User"}, "name": obj{"familyName": "Diaz", "givenName": "Dana"}}, 201))
	if first.ID == "" || first.ID == first.Name || !slug.MatchString(first.ID) {
		t.Fatal("email was not assigned a stable ID")
	}
	send("POST", "Users", obj{"userName": "dan@example.test", "externalId": "hr-01"}, 409)
	send("POST", "Users", obj{"userName": "rob", "emails": []obj{{"value": "rob@example.test", "type": "work", "primary": true}}}, 201)
	send("POST", "Users", obj{"userName": "rob", "emails": []obj{{"value": "duplicate@example.test"}}}, 409)
	send("GET", "Users?filter="+url.QueryEscape(`userName co "an"`), nil, 400)
	if !strings.Contains(send("GET", "Users?count=0", nil, 200), `"totalResults":2`) {
		t.Fatal("directory count includes local accounts")
	}
	token := f.a.issue(first.ID, 300, "OIDC")
	f.call(token, "GET", "audit", nil, 403)
	group := parse[scimResource](send("POST", "Groups", obj{"displayName": "研发中心", "externalId": "g1", "role": "admin",
		"members": []obj{{"value": first.ID}, {"value": first.ID}}}, 201))
	if group.ID == "" || len(group.Members) != 1 {
		t.Fatal("invalid group id or duplicate member")
	}
	groupPath := "Groups/" + group.ID
	f.call(token, "GET", "audit", nil, 403)
	f.call(f.admin, "PUT", "groups/"+group.ID, Group{Bonus: 3, Role: "auditor"}, 200)
	f.call(token, "GET", "audit", nil, 200)
	checkGroup := func(member bool) {
		t.Helper()
		o, _ := f.a.org(defaultOrg)
		if slices.Contains(o.Members[first.ID].Groups, group.ID) != member {
			t.Fatal("directory membership did not match")
		}
		want := o.Policy.UserBudget
		if member {
			want += 3
		}
		if o.budget(first.ID) != want {
			t.Fatal("directory quota mismatch")
		}
	}
	checkGroup(true)
	f.call(f.admin, "PUT", "members/"+first.ID, Member{Role: "developer"}, 409)
	f.call(f.admin, "PUT", "members/rob", Member{Role: "developer", Groups: []string{group.ID}}, 409)
	f.call(f.admin, "DELETE", "groups/"+group.ID, nil, 409)
	f.call(f.admin, "PUT", "groups/impostor", Group{Directory: "remote"}, 400)
	// Every operation must roll back when the final membership includes a
	// local, service or non-existent user.
	remove := obj{"op": "Remove", "path": `members[value eq "` + first.ID + `"]`}
	send("PATCH", groupPath, obj{"Operations": []obj{remove, {"op": "add", "path": "members", "value": []obj{{"value": "admin"}}}}}, 400)
	checkGroup(true)
	send("PATCH", groupPath, obj{"Operations": []obj{remove, {"op": "Add", "path": "members", "value": []obj{{"value": "rob"}}}}}, 200)
	checkGroup(false)
	f.call(token, "GET", "audit", nil, 403)
	send("PUT", groupPath, obj{"displayName": "Dev Team", "externalId": "g1", "members": []obj{{"value": first.ID}}}, 200)
	checkGroup(true)
	for _, field := range []string{`displayName eq "dev team"`, `externalId eq "g1"`} {
		if !strings.Contains(send("GET", "Groups?filter="+url.QueryEscape(field), nil, 200), group.ID) {
			t.Fatal("missing group")
		}
	}
	path := "Users/" + first.ID
	send("PATCH", path, obj{"Operations": []obj{{"op": "replace", "value": obj{"displayName": "New name", "userName": "renamed@example.test"}}}}, 200)
	if !strings.Contains(send("GET", "Users?filter="+url.QueryEscape(`userName eq "RENAMED@example.test"`), nil, 200), first.ID) {
		t.Fatal("id changed after rename")
	}
	send("PUT", path, obj{"userName": "dana", "emails": []obj{{"value": "dana@example.test"}}}, 200)
	send("PATCH", path, obj{"Operations": []obj{{"op": "replace", "value": obj{"active": false}}}}, 200)
	f.call(token, "GET", "me", nil, 401)
	send("PATCH", path, obj{"Operations": []obj{{"op": "replace", "path": "active", "value": true}}}, 200)
	f.call(token, "GET", "me", nil, 401)
	// A stale or removed directory group must never turn a restricted
	// template into a publicly available one.
	o, _ := f.a.org(defaultOrg)
	tmpl := o.Templates["alpine"]
	tmpl.Groups = []string{group.ID}
	f.call(f.admin, "PUT", "templates/alpine", tmpl, 200)
	send("DELETE", groupPath, nil, 409)
	tmpl.Version++
	tmpl.Groups = nil
	f.call(f.admin, "PUT", "templates/alpine", tmpl, 200)
	send("DELETE", groupPath, nil, 204)
	checkGroup(false)
	send("GET", groupPath, nil, 404)
	send("DELETE", path, nil, 204)
	send("GET", "Users/admin", nil, 404)
}
func TestDirectoryUpgrade(t *testing.T) {
	f := setup(t)
	f.a.exec("DELETE FROM settings WHERE name='directory_index'")
	u := User{Name: "legacy", Source: "scim", Email: "legacy@example.test"}
	f.a.exec("INSERT INTO users (name,email,password,data) VALUES(?,?,'',?)", u.Name, u.Email, encode(u))
	reopened := openStore(f.a.cfg.Dir, "")
	defer reopened.db.Close()
	items := reopened.directory("Users", "", nil, 100, 0)
	if len(items) != 1 || items[0].ID != u.Name || items[0].Name != u.Name || items[0].Emails[0].Value != u.Email {
		t.Fatal("legacy user migration")
	}
}
