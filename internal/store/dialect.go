package store

import (
	"strconv"
	"strings"
)

// Dialect names the supported drivers (ADR 0001 decision 5, M1 design D10:
// one schema, two drivers).
type Dialect string

const (
	// DialectSQLite is the zero-config default (modernc.org/sqlite, pure Go).
	DialectSQLite Dialect = "sqlite"
	// DialectPostgres backs a shared hub (pgx/v5).
	DialectPostgres Dialect = "postgres"
)

// dialectOf classifies a DSN. Anything that is not a postgres URL is a SQLite
// path, which keeps the M0 behaviour (a bare file path, or ":memory:") intact.
func dialectOf(dsn string) Dialect {
	switch {
	case strings.HasPrefix(dsn, "postgres://"), strings.HasPrefix(dsn, "postgresql://"):
		return DialectPostgres
	default:
		return DialectSQLite
	}
}

// driverName is the database/sql driver registered for the dialect.
func (d Dialect) driverName() string {
	if d == DialectPostgres {
		return "pgx"
	}
	return "sqlite"
}

// rebind turns the canonical `?` placeholders used throughout this package into
// the dialect's own form. This is the ONLY place placeholder syntax differs;
// no SQL in this package contains a literal `?` inside a string literal.
func (d Dialect) rebind(q string) string {
	if d != DialectPostgres {
		return q
	}
	var b strings.Builder
	b.Grow(len(q) + 8)
	n := 0
	for i := 0; i < len(q); i++ {
		if q[i] == '?' {
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteByte(q[i])
	}
	return b.String()
}

// ddl substitutes the type tokens used in the embedded migrations. Column types
// are the only DDL difference between the two dialects; every migration is
// otherwise written in the SQL both accept (CREATE TABLE IF NOT EXISTS,
// CREATE INDEX IF NOT EXISTS, ON CONFLICT ... DO UPDATE/NOTHING).
func (d Dialect) ddl(sql string) string {
	serial, realType := "INTEGER PRIMARY KEY AUTOINCREMENT", "REAL"
	if d == DialectPostgres {
		serial, realType = "BIGSERIAL PRIMARY KEY", "DOUBLE PRECISION"
	}
	sql = strings.ReplaceAll(sql, "{{serial}}", serial)
	sql = strings.ReplaceAll(sql, "{{real}}", realType)
	return sql
}

// boolInt is how this package stores booleans: an INTEGER 0/1 in both dialects,
// so no driver has to convert a bool and the two schemas stay identical.
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
