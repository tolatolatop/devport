package database

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConnectionSelection(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   Kind
	}{
		{"", SQLite},
		{"sqlite://", SQLite},
		{"sqlite3://", SQLite},
		{"postgres://dev@localhost/devport?sslmode=disable", Postgres},
		{"postgresql://localhost/devport", Postgres},
		{"host=/var/run/postgresql dbname=devport user=dev", Postgres},
		{"mysql://dev:password@localhost/devport", MySQL},
	} {
		db, kind, err := connect(t.Context(), t.TempDir(), tc.source)
		if err != nil {
			t.Fatal(err)
		}
		db.Close()
		if kind != tc.want {
			t.Errorf("got %s, want %s", kind, tc.want)
		}
	}
}

func TestInvalidConnections(t *testing.T) {
	for _, source := range []string{
		"unknown://user:secret@host/db?x=y", "bad connection",
		"sqlite://host/path", "sqlite:///tmp/secret?_foreign_keys=off",
		"postgres://user:secret%xx@host/db",
		"mysql://user:secret@host", "mysql://user:secret@/db", "mysql://host/db",
		"mysql://user:secret@host:70000/db", "mysql://user:secret@host:bad/db",
		"mysql://user:secret@host/db/extra", "mysql://user:secret@host/db#fragment",
		"mysql://user:secret%zz@host/db", "mysql://user:secret@host/db?timeout=invalid",
		"mysql://user:secret@host/db?strict=true",
		"mysql://user:secret@host/db?autocommit=0", "mysql://user:secret@host/db?foreign_key_checks=0",
	} {
		dir := t.TempDir()
		db, _, err := connect(t.Context(), dir, source)
		if err == nil {
			db.Close()
			t.Errorf("unexpectedly accepted %q", source)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("connection error exposed credentials")
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Error("invalid configuration must not initialize a local database")
		}
	}
}

func TestMySQLURL(t *testing.T) {
	cfg, err := mysqlConfig("mysql://user%3Aname:p%40ss%2F%3A%3F%23%25%2B@[::1]:3307/dev%20port?tls=true&timeout=3s&clientFoundRows=false")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != "[::1]:3307" || cfg.DBName != "dev port" || cfg.User != "user:name" || cfg.Passwd != "p@ss/:?#%+" {
		t.Fatal("incorrect decoding of MySQL URL")
	}
	if cfg.Timeout != 3*time.Second || cfg.TLS == nil || cfg.TLS.ServerName != "::1" || !cfg.ClientFoundRows || cfg.Collation != "utf8mb4_bin" {
		t.Fatal("missing MySQL connection options")
	}
	cfg, err = mysqlConfig("mysql://dev@db.example.test/devport")
	if err != nil || cfg.Addr != "db.example.test:3306" {
		t.Fatal("expected default MySQL port")
	}
}

func TestBind(t *testing.T) {
	const statement = `SELECT '?', 'it''s ?', "?", ?, ?, ?, ?, ?, ?, ?, ?, ?, ?`
	const numbered = `SELECT '?', 'it''s ?', "?", $1, $2, $3, $4, $5, $6, $7, $8, $9, $10`
	for _, kind := range []Kind{SQLite, MySQL, Postgres} {
		want := statement
		if kind == Postgres {
			want = numbered
		}
		if got := (Queries{kind: kind}).bind(statement); got != want {
			t.Errorf("%s got %q", kind, got)
		}
	}
}

func TestSQLiteFileAndTransactions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "测试 #1?.db")
	source := (&url.URL{Scheme: "sqlite", Path: path}).String()
	stop := errors.New("stop before commit")
	_, err := Open(t.Context(), dir, source, func(q Queries) error {
		if err := q.PutSetting("attempt", "partial"); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal("initialization did not return callback error", err)
	}
	db, err := Open(t.Context(), dir, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("incorrect SQLite file or permissions")
	}
	for pragma, want := range map[string]string{"journal_mode": "wal", "foreign_keys": "1", "busy_timeout": "10000"} {
		var got string
		if err := db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Errorf("PRAGMA %s = %q, want %q (%v)", pragma, got, want, err)
		}
	}
	func() {
		defer func() {
			if recover() != stop {
				t.Fatal("write lost the panic")
			}
		}()
		_ = db.Write(t.Context(), func(q Queries) error {
			if err := q.PutSetting("panic", "partial"); err != nil {
				return err
			}
			panic(stop)
		})
	}()
	if err := db.Write(t.Context(), func(q Queries) error {
		return q.PutSetting("complete", "ok")
	}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM settings").Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed writes persisted: %d rows (%v)", count, err)
	}
}
