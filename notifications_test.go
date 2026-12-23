package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestInbox(t *testing.T) {
	exerciseInbox(t, setup(t))
}

func exerciseInbox(t *testing.T, f *fixture) {
	t.Helper()
	token := f.user("inbox", "developer")
	w := Workspace{ID: random(12), Name: "inbox-test", Org: defaultOrg, Owner: "inbox", Status: "error", Build: 1, Problem: "sensitive build output"}
	f.a.notify(w, "error")
	f.a.notify(w, "error")
	raw := f.call(token, "GET", "notifications", nil, 200)
	items := parse[[]Notification](raw)
	if len(items) != 1 || items[0].Read || items[0].Kind != "error" || strings.Contains(raw, w.Problem) {
		t.Fatal("notifications repeated, marked or leaked details")
	}
	if f.call(f.admin, "GET", "notifications", nil, 200) != "[]\n" {
		t.Fatal("other user's inbox visible")
	}
	f.call(f.admin, "POST", "notifications/read", obj{"through": items[0].ID}, 404)
	other := w
	other.ID = random(12)
	other.Org = "outside"
	f.a.notify(other, "running")
	w.Build++
	f.a.notify(w, "running")
	f.call(token, "POST", "notifications/read", obj{"through": items[0].ID}, 200)
	list := parse[[]Notification](f.call(token, "GET", "notifications", nil, 200))
	if len(list) != 2 || list[0].Read || !list[1].Read {
		t.Fatal("marking read crossed a user, organization or time boundary")
	}
	if !strings.Contains(f.call(token, "GET", "dashboard", nil, 200), `"unread":true`) {
		t.Fatal("missing indicator")
	}
	page := parse[[]Notification](f.call(token, "GET", fmt.Sprintf("notifications?before=%d", list[0].ID), nil, 200))
	if len(page) != 1 || page[0].ID != items[0].ID {
		t.Fatal("wrong inbox cursor")
	}
	f.call(token, "POST", "notifications/read", obj{"through": list[0].ID}, 200)
	if !strings.Contains(f.call(token, "GET", "dashboard", nil, 200), `"unread":false`) {
		t.Fatal("stale unread indicator")
	}
}
