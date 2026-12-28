// Package database owns DevPort's SQL drivers, schemas and write serialization.
// Queries use ? parameters on every backend, including inside transactions.
package database

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
)

//go:embed schema.sql
var schema string

//go:embed mysql.sql
var mysqlSchema string

type Kind string

const (
	SQLite   Kind = "sqlite"
	Postgres Kind = "postgres"
	MySQL    Kind = "mysql"
)

type DB struct {
	pool *sql.DB
	Queries
}

type executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	Exec(string, ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

// Queries runs against either the pool or a single write transaction.
type Queries struct {
	executor executor
	kind     Kind
}

// Keep the original empty (local SQLite) and lib/pq keyword DSNs working.
// Never echo a malformed connection string: it may contain a password.
func connect(ctx context.Context, dir, source string) (*sql.DB, Kind, error) {
	switch {
	case source == "", strings.HasPrefix(source, "sqlite://"), strings.HasPrefix(source, "sqlite3://"):
		db, err := openSQLite(ctx, dir, source)
		return db, SQLite, err
	case strings.HasPrefix(source, "mysql://"):
		db, err := openMySQL(source)
		return db, MySQL, err
	case strings.HasPrefix(source, "postgres://"), strings.HasPrefix(source, "postgresql://"), postgresKeywords(source):
		db, err := openPostgres(source)
		return db, Postgres, err
	default:
		return nil, "", errors.New("unsupported DP_DATABASE_URL (expected sqlite://, postgres:// or mysql://)")
	}
}

// Open installs the schema and serializes application initialization across
// replicas. A failed or panicking initializer rolls back and closes the pool.
func Open(ctx context.Context, dir, source string, initialize func(Queries) error) (*DB, error) {
	pool, kind, err := connect(ctx, dir, source)
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			pool.Close()
		}
	}()
	pool.SetMaxOpenConns(12)
	pool.SetMaxIdleConns(6)
	db := &DB{pool: pool, Queries: Queries{executor: pool, kind: kind}}

	// MySQL implicitly commits DDL. Use only restartable, independent CREATEs
	// there and acquire the row lock after the schema is in place.
	if kind == MySQL {
		if err := install(ctx, pool, mysqlSchema); err != nil {
			return nil, err
		}
	}
	err = db.Write(ctx, func(q Queries) error {
		if kind != MySQL {
			id := "INTEGER"
			if kind == Postgres {
				id = "BIGSERIAL"
			}
			if err := install(ctx, q.executor, strings.ReplaceAll(schema, "{{auto_id}}", id)); err != nil {
				return err
			}
		}
		if initialize != nil {
			return initialize(q)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	ready = true
	return db, nil
}

func install(ctx context.Context, db executor, ddl string) error {
	for statement := range strings.SplitSeq(ddl, ";") {
		if statement = strings.TrimSpace(statement); statement == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize database schema: %w", err)
		}
	}
	return nil
}

func (db *DB) Close() error                          { return db.pool.Close() }
func (db *DB) PingContext(ctx context.Context) error { return db.pool.PingContext(ctx) }
func (db *DB) Kind() Kind                            { return db.kind }

// Write takes a database-wide transaction lock before the first application
// read. Quota checks, job leases and audit records share the same transaction.
// SQLite already acquires its write lock with BEGIN IMMEDIATE.
func (db *DB) Write(ctx context.Context, fn func(Queries) error) error {
	tx, err := db.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	switch db.kind {
	case Postgres:
		_, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(7411092373)")
	case MySQL:
		var locked int
		err = tx.QueryRowContext(ctx, "SELECT 1 FROM settings WHERE name='write_lock' FOR UPDATE").Scan(&locked)
	}
	if err != nil {
		return fmt.Errorf("lock database for writing: %w", err)
	}
	if err := fn(Queries{executor: tx, kind: db.kind}); err != nil {
		return err
	}
	return tx.Commit()
}

func (q Queries) Exec(statement string, args ...any) (sql.Result, error) {
	return q.executor.Exec(q.bind(statement), args...)
}

func (q Queries) Query(statement string, args ...any) (*sql.Rows, error) {
	return q.executor.Query(q.bind(statement), args...)
}

func (q Queries) QueryRow(statement string, args ...any) *sql.Row {
	return q.executor.QueryRow(q.bind(statement), args...)
}
