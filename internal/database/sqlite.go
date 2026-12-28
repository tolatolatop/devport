//go:build cgo

package database

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/mattn/go-sqlite3"
)

func openSQLite(ctx context.Context, dir, source string) (*sql.DB, error) {
	path := filepath.Join(dir, "platform.db")
	if source != "" {
		u, err := url.Parse(source)
		if err != nil || u.User != nil || u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("expected sqlite:// or sqlite:///absolute/path")
		}
		if u.Path != "" {
			path = u.Path
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: path}).String()
	db, err := sql.Open("sqlite3", dsn+"?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=10000&_synchronous=NORMAL&_txlock=immediate&_cache_size=-4096")
	if err != nil {
		return nil, err
	}

	// Two processes enabling WAL on the same new file can get SQLITE_BUSY
	// without waiting for busy_timeout. Retry only the initial connection,
	// before any schema or application callback has run.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		err = db.PingContext(ctx)
		if err == nil {
			return db, nil
		}
		if !errors.Is(err, sqlite3.ErrBusy) && !errors.Is(err, sqlite3.ErrLocked) {
			db.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			db.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
