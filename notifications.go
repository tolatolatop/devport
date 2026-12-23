package main

import (
	"database/sql"
	"net/http"
	"strconv"
)

type Notification struct {
	ID        int64  `json:"id"`
	At        int64  `json:"at"`
	Kind      string `json:"kind"`
	Workspace string `json:"workspace"`
	Name      string `json:"name"`
	Read      bool   `json:"read"`
}

// Keep a user's inbox independent of audit permissions. Never copy commands,
// private Docker errors, account details or other audit content into it.
func (q query) notify(w Workspace, kind string) {
	if w.Owner == "" {
		return
	}
	q.exec(`INSERT INTO notifications(org,username,at_time,kind,workspace,name,build)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(workspace,build,kind) DO NOTHING`, w.Org, w.Owner, now(), kind, w.ID, w.Name, w.Build)
}

func (a *App) notificationRoutes() {
	a.get("dashboard", func(i Identity, rw http.ResponseWriter, r *http.Request) any {
		var unread int
		a.one("SELECT 1 FROM notifications WHERE org=? AND username=? AND seen=0 LIMIT 1", i.Org.Name, i.Name).into(&unread)
		items := a.workspaceList(i)
		return map[string]any{"workspaces": items, "context": a.organizationView(i), "unread": unread == 1}
	})
	a.get("notifications", func(i Identity, rw http.ResponseWriter, r *http.Request) any {
		list := []Notification{}
		args := []any{i.Org.Name, i.Name}
		sqlText := "SELECT id,at_time,kind,workspace,name,seen FROM notifications WHERE org=? AND username=?"
		if raw := r.URL.Query().Get("before"); raw != "" {
			before, err := strconv.ParseInt(raw, 10, 64)
			valid(err == nil && before > 0, "通知游标无效")
			sqlText += " AND id<?"
			args = append(args, before)
		}
		a.each(sqlText+" ORDER BY id DESC LIMIT 50", args, func(row *sql.Rows) {
			var n Notification
			check(row.Scan(&n.ID, &n.At, &n.Kind, &n.Workspace, &n.Name, &n.Read))
			list = append(list, n)
		})
		return list
	})
	a.mutate("POST", "notifications/read", func(q query, i Identity, r *http.Request) any {
		in := read[struct{ Through int64 }](r)
		var exists int
		found(q.one("SELECT 1 FROM notifications WHERE org=? AND username=? AND id=?", i.Org.Name, i.Name, in.Through).into(&exists))
		// Bound the update by the ID the client actually saw. A concurrent
		// build can finish after the inbox opens and must remain unread.
		return q.exec("UPDATE notifications SET seen=1 WHERE org=? AND username=? AND seen=0 AND id<=?", i.Org.Name, i.Name, in.Through)
	})
}
