package database

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/lib/pq"
)

func openPostgres(source string) (*sql.DB, error) {
	connector, err := pq.NewConnector(source)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL connection string")
	}
	return sql.OpenDB(connector), nil
}

func postgresKeywords(s string) bool {
	key, _, ok := strings.Cut(s, "=")
	key = strings.TrimSpace(key)
	return ok && key != "" && !strings.ContainsAny(key, ":/?@ ")
}

func (q Queries) bind(statement string) string {
	if q.kind != Postgres || !strings.Contains(statement, "?") {
		return statement
	}
	var b strings.Builder
	b.Grow(len(statement) + 4)
	var quote byte
	start, n := 0, 0
	for i := 0; i < len(statement); i++ {
		c := statement[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '?':
			n++
			b.WriteString(statement[start:i])
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			start = i + 1
		}
	}
	b.WriteString(statement[start:])
	return b.String()
}
