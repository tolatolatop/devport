package database

import (
	"database/sql"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

func openMySQL(source string) (*sql.DB, error) {
	cfg, err := mysqlConfig(source)
	if err != nil {
		return nil, err
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("invalid MySQL connection options")
	}
	db := sql.OpenDB(connector)
	db.SetConnMaxLifetime(3 * time.Minute)
	return db, nil
}

func mysqlConfig(source string) (*mysql.Config, error) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "mysql" || u.Hostname() == "" || u.User.Username() == "" || u.Fragment != "" ||
		len(u.Path) < 2 || strings.Contains(u.Path[1:], "/") {
		return nil, errors.New("expected mysql://user:password@host[:port]/database")
	}
	port := u.Port()
	if port == "" {
		port = "3306"
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return nil, errors.New("invalid MySQL port")
	}
	// Parse driver options separately so URL-escaped credentials never pass
	// through the driver's user:password@tcp(...) syntax.
	// The driver panics on the obsolete strict option.
	options, err := url.ParseQuery(u.RawQuery)
	if err != nil || options.Has("strict") {
		return nil, errors.New("invalid MySQL connection options")
	}
	address := net.JoinHostPort(u.Hostname(), port)
	cfg, err := mysql.ParseDSN("tcp(" + address + ")/" + url.PathEscape(u.Path[1:]) + "?" + options.Encode())
	// The driver treats unknown options as SET statements. Allow driver
	// options, but don't let a URL disable autocommit or foreign key checks.
	if err != nil || len(cfg.Params) != 0 {
		return nil, errors.New("invalid MySQL connection options")
	}
	cfg.User = u.User.Username()
	cfg.Passwd, _ = u.User.Password()
	// An unchanged UPDATE must count as a match, as it does on SQLite and PostgreSQL.
	cfg.ClientFoundRows = true
	if err := cfg.Apply(mysql.Charset("utf8mb4", "utf8mb4_bin")); err != nil {
		return nil, err
	}
	return cfg, nil
}
