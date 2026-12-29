package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/tolatolatop/devport/internal/database"
)

type query struct{ database.Queries }

type Store struct {
	query
	db       *database.DB
	Instance string
}

func random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func digest(t string) string     { return fmt.Sprintf("%x", sha256.Sum256([]byte(t))) }
func encode(v any) string        { b, err := json.Marshal(v); check(err); return string(b) }
func parse[T any](data string) T { var v T; check(json.Unmarshal([]byte(data), &v)); return v }
func check(err error) {
	if err != nil {
		panic(err)
	}
}
func now() int64 { return time.Now().Unix() }
func openStore(dir, dsn string) *Store {
	s := &Store{}
	db, err := database.Open(context.Background(), dir, dsn, func(tx database.Queries) error {
		q := query{tx}
		if !q.one("SELECT value FROM settings WHERE name='instance'").into(&s.Instance) {
			s.Instance = random(8)
			q.exec("INSERT INTO settings(name,value) VALUES('instance',?)", s.Instance)
			q.initOrg(newOrg(defaultOrg, "默认组织"))
		}
		if q.setting("share_index", "") != "1" {
			for _, w := range objects[Workspace](q, "SELECT data FROM workspaces") {
				q.indexShares(w)
			}
			q.put("share_index", "1")
		}
		if q.setting("slave_index", "") != "1" {
			for _, w := range objects[Workspace](q, "SELECT data FROM workspaces") {
				if w.Slave != "" {
					q.bindSlave(w)
				}
			}
			q.put("slave_index", "1")
		}
		if q.setting("directory_index", "") != "1" {
			// Before directory support a SCIM user's immutable ID was also
			// their userName. Retain IDs, OIDC links and workspace ownership.
			for _, u := range objects[User](q, "SELECT data FROM users") {
				if u.Source == "scim" {
					q.saveDirectory("Users", scimResource{ID: u.Name, Name: u.Name})
				}
			}
			q.put("directory_index", "1")
		}
		return nil
	})
	check(err)
	s.db = db
	s.query = query{db.Queries}
	return s
}

// Control-plane changes and their audit events commit or roll back together.
func (s *Store) write(f func(query)) {
	check(s.db.Write(context.Background(), func(tx database.Queries) error {
		f(query{tx})
		return nil
	}))
}

type row struct{ *sql.Row }

func (r row) into(vals ...any) bool {
	err := r.Scan(vals...)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	check(err)
	return true
}
func (q query) one(sql string, args ...any) row { return row{q.QueryRow(sql, args...)} }
func (q query) exec(sql string, args ...any) int64 {
	r, err := q.Exec(sql, args...)
	check(err)
	n, err := r.RowsAffected()
	check(err)
	return n
}
func (q query) each(sql string, args []any, fn func(*sql.Rows)) {
	rows, err := q.Query(sql, args...)
	check(err)
	defer rows.Close()
	for rows.Next() {
		fn(rows)
	}
	check(rows.Err())
}
func objects[T any](q query, sqlText string, args ...any) []T {
	out := []T{}
	q.each(sqlText, args, func(r *sql.Rows) { var raw string; check(r.Scan(&raw)); out = append(out, parse[T](raw)) })
	return out
}
func (q query) setting(key, fallback string) string {
	q.one("SELECT value FROM settings WHERE name=?", key).into(&fallback)
	return fallback
}
func (q query) put(key, val string) {
	check(q.PutSetting(key, val))
}
func (q query) user(name string) (User, bool) {
	var raw string
	if !q.one("SELECT data FROM users WHERE name=?", name).into(&raw) {
		return User{}, false
	}
	return parse[User](raw), true
}
func (q query) saveUser(u User) {
	q.exec("UPDATE users SET email=?,data=? WHERE name=?", u.Email, encode(u), u.Name)
}
func (q query) org(name string) (Organization, bool) {
	var raw string
	if !q.one("SELECT data FROM orgs WHERE name=?", name).into(&raw) {
		return Organization{}, false
	}
	return parse[Organization](raw), true
}
func (q query) initOrg(o Organization) {
	q.exec("INSERT INTO orgs(name,data) VALUES(?,?)", o.Name, encode(o))
	for _, t := range o.Templates {
		q.version(o.Name, t)
	}
}
func (q query) version(org string, t Template) {
	q.exec("INSERT INTO versions(org,name,version,data) VALUES(?,?,?,?)", org, t.Name, t.Version, encode(t))
}
func (q query) saveOrg(o Organization) {
	require(o.Policy.MaxMembers == 0 || len(o.Members) <= o.Policy.MaxMembers, 409, "组织成员数超过上限")
	q.exec("UPDATE orgs SET data=? WHERE name=?", encode(o), o.Name)
}
func (q query) ws(id string) (Workspace, bool) {
	var raw string
	if !q.one("SELECT data FROM workspaces WHERE id=?", id).into(&raw) {
		return Workspace{}, false
	}
	return parse[Workspace](raw), true
}
func (q query) save(w Workspace) {
	w.Access = ""
	w.Latest = 0
	check(q.SaveWorkspace(w.ID, w.Org, w.Owner, w.Name, w.Status, encode(w)))
}
func (q query) indexShares(w Workspace) {
	q.exec("DELETE FROM workspace_shares WHERE workspace=?", w.ID)
	for u := range w.Shares {
		q.exec("INSERT INTO workspace_shares(username,workspace) VALUES(?,?)", u, w.ID)
	}
}
func (q query) visible(i Identity) []Workspace {
	if i.can(manage) || i.can(connect) {
		return q.inOrg(i.Org.Name)
	}
	sql := "SELECT data FROM workspaces WHERE owner=? AND org=?"
	args := []any{i.Name, i.Org.Name}
	if !i.Org.Policy.NoShare {
		sql += " UNION ALL SELECT w.data FROM workspace_shares s JOIN workspaces w ON w.id=s.workspace WHERE s.username=? AND w.org=?"
		args = append(args, i.Name, i.Org.Name)
	}
	return objects[Workspace](q, sql, args...)
}
func (q query) event(i Identity, action, target, detail string) {
	q.exec("INSERT INTO events(at_time,org,actor,action,target,detail,ip) VALUES(?,?,?,?,?,?,?)", now(), i.Org.Name, i.Name, action, target, detail, i.IP)
}
func system(org string) Identity {
	return Identity{User: User{Name: "@system"}, Org: Organization{Name: org}}
}
func (q query) revoke(name string) { q.exec("DELETE FROM sessions WHERE username=?", name) }
func (q query) session(id, org, ip string) (Identity, bool) {
	var usr, o string
	i := Identity{Session: id, IP: ip}
	if !q.one(`SELECT u.data,o.data,s.expires,s.label FROM sessions s JOIN users u ON u.name=s.username JOIN orgs o ON o.name=? WHERE s.token=? AND s.expires>?`, org, id, now()).into(&usr, &o, &i.Expiry, &i.Method) {
		return i, false
	}
	allowed := i.load(usr, o)
	return i, allowed
}
func (i *Identity) load(user, org string) bool {
	i.User = parse[User](user)
	i.Org = parse[Organization](org)
	_, ok := i.Org.Members[i.Name]
	return !i.Disabled && (i.Admin || ok)
}
func (s *Store) bootstrap(dir string) {
	s.write(func(q query) {
		var n int
		q.one("SELECT count(*) FROM users").into(&n)
		if n > 0 {
			return
		}
		pass := os.Getenv("DP_ADMIN_PASSWORD")
		if pass == "" {
			pass = random(16)
			path := filepath.Join(dir, "admin_password")
			f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
			check(err)
			_, err = f.WriteString(pass + "\n")
			check(f.Close())
			check(err)
			log.Printf("已生成初始 admin 密码，保存至 %s", path)
		}
		u := User{Name: "admin", Email: "admin@dev.local", Admin: true, Source: "local", Created: now()}
		q.exec("INSERT INTO users(name,email,password,data) VALUES(?,?,?,?)", u.Name, u.Email, hashPassword(pass), encode(u))
		o, _ := q.org(defaultOrg)
		o.Members[u.Name] = Member{Role: "admin"}
		q.saveOrg(o)
		q.event(system(defaultOrg), "site.init", "admin", "")
	})
}
