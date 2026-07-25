package store

import (
	"embed"
	"fmt"
	"sort"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// migration is one embedded, ordered DDL file.
type migration struct {
	name string
	body string
}

// migrations returns the embedded migrations in lexical (= applied) order.
func migrations() ([]migration, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		body, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{name: e.Name(), body: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

const migrationsTable = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	name       TEXT PRIMARY KEY,
	applied_at TEXT NOT NULL
)`

// migrate applies every embedded migration that has not run yet, in order, each
// in its own transaction. Every statement is itself idempotent
// (CREATE ... IF NOT EXISTS), so applying against a database created by the M0
// inline schema — or re-applying after a partial failure — is safe.
func (s *Store) migrate() error {
	if _, err := s.db.Exec(migrationsTable); err != nil {
		return fmt.Errorf("schema_migrations: %w", err)
	}
	applied, err := s.appliedMigrations()
	if err != nil {
		return err
	}
	done := make(map[string]bool, len(applied))
	for _, n := range applied {
		done[n] = true
	}
	all, err := migrations()
	if err != nil {
		return err
	}
	for _, m := range all {
		if done[m.name] {
			continue
		}
		if err := s.applyMigration(m); err != nil {
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
	}
	return nil
}

func (s *Store) applyMigration(m migration) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range splitStatements(s.d.ddl(m.body)) {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("%s: %w", firstLine(stmt), err)
		}
	}
	if _, err := tx.Exec(s.d.rebind(`INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`),
		m.name, ts(time.Now())); err != nil {
		return err
	}
	return tx.Commit()
}

// appliedMigrations returns the recorded migration names in applied order.
func (s *Store) appliedMigrations() ([]string, error) {
	rows, err := s.db.Query(`SELECT name FROM schema_migrations ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// splitStatements strips `--` comment lines and then splits a migration file
// into single statements (pgx speaks the extended protocol, which rejects
// multi-statement Exec). Comments go first so a semicolon inside prose cannot
// become a statement boundary. Migration SQL in this package never contains a
// semicolon inside a string literal.
func splitStatements(body string) []string {
	var out []string
	for _, raw := range strings.Split(stripComments(body), ";") {
		stmt := strings.TrimSpace(raw)
		if stmt != "" {
			out = append(out, stmt)
		}
	}
	return out
}

func stripComments(s string) string {
	var keep []string
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		keep = append(keep, line)
	}
	return strings.Join(keep, "\n")
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// tableColumn is one introspected column, used by the conformance guard that
// asserts this store has nowhere to park a provider credential.
type tableColumn struct {
	table  string
	column string
}

const sqliteColumnsQuery = `
SELECT m.name, p.name
FROM sqlite_master m
JOIN pragma_table_info(m.name) p
WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%'`

const postgresColumnsQuery = `
SELECT table_name, column_name
FROM information_schema.columns
WHERE table_schema = current_schema()`

// allColumns introspects every (table, column) in the platform schema.
func (s *Store) allColumns() ([]tableColumn, error) {
	q := sqliteColumnsQuery
	if s.d == DialectPostgres {
		q = postgresColumnsQuery
	}
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tableColumn
	for rows.Next() {
		var tc tableColumn
		if err := rows.Scan(&tc.table, &tc.column); err != nil {
			return nil, err
		}
		out = append(out, tc)
	}
	return out, rows.Err()
}
