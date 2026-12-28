//go:build !cgo

package database

import (
	"context"
	"database/sql"
	"errors"
)

func openSQLite(context.Context, string, string) (*sql.DB, error) {
	return nil, errors.New("SQLite requires a build with CGO enabled")
}
