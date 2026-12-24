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
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// All control-plane changes (including the audit event) share a short transaction.
// Docker calls and password hashing always happen outside it.
type executor interface {
	Exec(string, ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}
type query struct {
	executor
	pg bool
}
type Store struct {
	query
	db       *sql.DB
	Instance string
}

const schema = `
CREATE TABLE IF NOT EXISTS settings (name TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS users (name TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password TEXT NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS directory (kind TEXT NOT NULL, id TEXT NOT NULL, label TEXT NOT NULL, normalized TEXT NOT NULL, external_id TEXT, display_name TEXT NOT NULL, PRIMARY KEY(kind,id), UNIQUE(kind,normalized), UNIQUE(kind,external_id));
CREATE TABLE IF NOT EXISTS git_links (username TEXT NOT NULL REFERENCES users(name),provider TEXT NOT NULL,payload TEXT NOT NULL,PRIMARY KEY(username,provider));
CREATE TABLE IF NOT EXISTS subjects (subject TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE REFERENCES users(name));
CREATE TABLE IF NOT EXISTS sessions (token TEXT PRIMARY KEY, username TEXT NOT NULL REFERENCES users(name), expires BIGINT NOT NULL, created BIGINT NOT NULL, label TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS sessions_user ON sessions(username);
CREATE INDEX IF NOT EXISTS sessions_expiry ON sessions(expires);
CREATE TABLE IF NOT EXISTS grants (token TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(token) ON DELETE CASCADE, workspace TEXT NOT NULL, port INTEGER NOT NULL, expires BIGINT NOT NULL, kind TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS grants_session ON grants(session_id);
CREATE INDEX IF NOT EXISTS grants_expiry ON grants(expires);
CREATE TABLE IF NOT EXISTS orgs (name TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS invitations (token TEXT PRIMARY KEY, org TEXT NOT NULL REFERENCES orgs(name), email TEXT NOT NULL, issuer TEXT NOT NULL REFERENCES users(name), expires BIGINT NOT NULL);
CREATE INDEX IF NOT EXISTS invitations_expiry ON invitations(expires);
CREATE TABLE IF NOT EXISTS versions (org TEXT NOT NULL, name TEXT NOT NULL, version INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(org,name,version));
CREATE TABLE IF NOT EXISTS workspaces (id TEXT PRIMARY KEY, org TEXT NOT NULL REFERENCES orgs(name), owner TEXT NOT NULL, name TEXT NOT NULL, status TEXT NOT NULL, lease BIGINT NOT NULL DEFAULT 0, data TEXT NOT NULL, UNIQUE(org,owner,name));
CREATE INDEX IF NOT EXISTS workspaces_state ON workspaces(status,lease);
CREATE INDEX IF NOT EXISTS workspaces_owner ON workspaces(owner,org);
CREATE TABLE IF NOT EXISTS workspace_shares (username TEXT NOT NULL, workspace TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,PRIMARY KEY(username,workspace));
CREATE INDEX IF NOT EXISTS shares_workspace ON workspace_shares(workspace);
CREATE TABLE IF NOT EXISTS events (id INTEGER PRIMARY KEY, at_time BIGINT NOT NULL, org TEXT NOT NULL, actor TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL, detail TEXT NOT NULL, ip TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS events_org ON events(org,id);
CREATE INDEX IF NOT EXISTS events_target ON events(org,target,id);
CREATE INDEX IF NOT EXISTS events_action ON events(org,action,id);
CREATE TABLE IF NOT EXISTS notifications (id INTEGER PRIMARY KEY, org TEXT NOT NULL, username TEXT NOT NULL, at_time BIGINT NOT NULL, kind TEXT NOT NULL, workspace TEXT NOT NULL, name TEXT NOT NULL, build INTEGER NOT NULL, seen INTEGER NOT NULL DEFAULT 0, UNIQUE(workspace,build,kind));
CREATE INDEX IF NOT EXISTS notifications_inbox ON notifications(org,username,id);
CREATE INDEX IF NOT EXISTS notifications_unread ON notifications(org,username) WHERE seen=0;
CREATE INDEX IF NOT EXISTS notifications_expiry ON notifications(at_time);
CREATE TABLE IF NOT EXISTS usage (org TEXT NOT NULL, name TEXT NOT NULL, starts BIGINT NOT NULL, seconds BIGINT NOT NULL, PRIMARY KEY(org,name));
CREATE TABLE IF NOT EXISTS nodes (name TEXT PRIMARY KEY, heartbeat BIGINT NOT NULL);
CREATE TABLE IF NOT EXISTS oidc_states (id TEXT PRIMARY KEY, expires BIGINT NOT NULL, data TEXT NOT NULL);
`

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
	pg := dsn != ""
	driver := "postgres"
	if !pg {
		driver = "sqlite3"
		path, err := filepath.Abs(filepath.Join(dir, "platform.db"))
		check(err)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		check(err)
		check(f.Close())
		dsn = (&url.URL{Scheme: "file", Path: path}).String() + "?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=10000&_synchronous=NORMAL&_txlock=immediate&_cache_size=-4096"
	}
	db, err := sql.Open(driver, dsn)
	check(err)
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(6)
	s := &Store{query: query{db, pg}, db: db}
	s.write(func(q query) {
		ddl := schema
		if pg {
			ddl = strings.ReplaceAll(ddl, "id INTEGER PRIMARY KEY", "id BIGSERIAL PRIMARY KEY")
		}
		for _, line := range strings.Split(ddl, ";") {
			if strings.TrimSpace(line) != "" {
				q.exec(line)
			}
		}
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
	})
	return s
}
func (s *Store) write(f func(query)) {
	tx, err := s.db.BeginTx(context.Background(), nil)
	check(err)
	defer tx.Rollback()
	q := query{tx, s.pg}
	if s.pg {
		q.exec("SELECT pg_advisory_xact_lock(7411092373)")
	}
	f(q)
	check(tx.Commit())
}
func (q query) bind(sql string) string {
	if !q.pg {
		return sql
	}
	var b strings.Builder
	n := 0
	for _, c := range sql {
		if c == '?' {
			n++
			fmt.Fprintf(&b, "$%d", n)
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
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
func (q query) one(sql string, args ...any) row { return row{q.QueryRow(q.bind(sql), args...)} }
func (q query) exec(sql string, args ...any) int64 {
	r, err := q.Exec(q.bind(sql), args...)
	check(err)
	n, err := r.RowsAffected()
	check(err)
	return n
}
func (q query) each(sql string, args []any, fn func(*sql.Rows)) {
	rows, err := q.Query(q.bind(sql), args...)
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
	q.exec("INSERT INTO settings(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value", key, val)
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
	q.exec(`INSERT INTO workspaces(id,org,owner,name,status,data) VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,name=excluded.name,status=excluded.status,data=excluded.data`, w.ID, w.Org, w.Owner, w.Name, w.Status, encode(w))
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
