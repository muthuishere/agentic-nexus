package cli

// `db migrate` / `db status` (M2 task 4.4). Migrations already apply on
// store.Open — every serve, dev, run and workflow invocation brings the schema
// up to date — so these verbs exist for operators who want to do it (or check
// it) deliberately, ahead of a deploy.
//
// WHAT status CAN ACTUALLY REPORT, and why it is built this way: internal/store
// keeps both halves of the answer private (`migrations()` and
// `appliedMigrations()` are unexported, and Store exposes no raw query), and this
// package does not own internal/store, so no method was added there. Instead:
//
//   - APPLIED comes from reading `schema_migrations` in the project database with
//     the same driver the store uses, READ-ONLY. A SQLite database that does not
//     exist yet is reported as "nothing applied" WITHOUT creating the file — the
//     fresh-project case must not be changed by asking about it.
//   - EXPECTED comes from a throwaway probe database: store.Open on a temp file
//     applies the canonical embedded set, and its `schema_migrations` table is
//     then the authoritative list of names, in order. This is derived from the
//     real migrate path rather than a list copied into this file, so it cannot
//     drift when a migration is added.
//
// PENDING is expected minus applied. The cost is one in-process SQLite file
// created and deleted per `db status` (single-digit milliseconds); the benefit is
// an honest answer with no duplicated knowledge and no edit outside this package.

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/muthuishere/agentic-nexus/internal/store"
)

// dbCmd dispatches `agentic-nexus db <migrate|status>`.
func (a *App) dbCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: agentic-nexus db <migrate|status> [--json]")
	}
	switch args[0] {
	case "migrate":
		return a.dbMigrate(args[1:])
	case "status":
		return a.dbStatus(args[1:])
	default:
		return fmt.Errorf("unknown db subcommand %q (want migrate or status)", args[0])
	}
}

// migrationStatus is the machine-readable shape of `db status`.
type migrationStatus struct {
	Database string   `json:"database"`
	Dialect  string   `json:"dialect"`
	Exists   bool     `json:"exists"`
	Applied  []string `json:"applied"`
	Pending  []string `json:"pending"`
	UpToDate bool     `json:"up_to_date"`
}

func (a *App) dbStatus(args []string) error {
	var asJSON bool
	positional, cfg, err := a.config("db status", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the migration status as JSON")
	})
	if err != nil {
		return err
	}
	if len(positional) > 0 {
		return fmt.Errorf("usage: agentic-nexus db status [--json]")
	}

	dbPath := cfg.DBPath()
	expected, err := canonicalMigrations()
	if err != nil {
		return fmt.Errorf("determine the expected migrations: %w", err)
	}
	applied, exists, err := appliedMigrations(dbPath)
	if err != nil {
		return err
	}
	done := map[string]bool{}
	for _, n := range applied {
		done[n] = true
	}
	pending := []string{}
	for _, n := range expected {
		if !done[n] {
			pending = append(pending, n)
		}
	}
	st := migrationStatus{
		Database: dbPath,
		Dialect:  dialectName(dbPath),
		Exists:   exists,
		Applied:  applied,
		Pending:  pending,
		UpToDate: len(pending) == 0,
	}
	if asJSON {
		return writeJSONTo(a.Stdout, st)
	}
	fmt.Fprintf(a.Stdout, "database %s (%s)\n", st.Database, st.Dialect)
	if !st.Exists {
		fmt.Fprintln(a.Stdout, "  not created yet — it is created, and migrated, on first use")
	}
	fmt.Fprintf(a.Stdout, "  applied: %d\n", len(st.Applied))
	for _, n := range st.Applied {
		fmt.Fprintf(a.Stdout, "    %s\n", n)
	}
	fmt.Fprintf(a.Stdout, "  pending: %d\n", len(st.Pending))
	for _, n := range st.Pending {
		fmt.Fprintf(a.Stdout, "    %s\n", n)
	}
	if st.UpToDate {
		fmt.Fprintln(a.Stdout, "  schema is up to date")
	} else {
		fmt.Fprintln(a.Stdout, "  run `agentic-nexus db migrate` (or just start the server) to apply them")
	}
	// Reporting pending migrations is the successful outcome of `status`, not a
	// failure: exit zero (cli spec, "status on a fresh project").
	return nil
}

// migrateResult is the machine-readable shape of `db migrate`.
type migrateResult struct {
	Database string   `json:"database"`
	Dialect  string   `json:"dialect"`
	Applied  []string `json:"applied"`
	Already  int      `json:"already_applied"`
	Total    int      `json:"total"`
}

func (a *App) dbMigrate(args []string) error {
	var asJSON bool
	positional, cfg, err := a.config("db migrate", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the result as JSON")
	})
	if err != nil {
		return err
	}
	if len(positional) > 0 {
		return fmt.Errorf("usage: agentic-nexus db migrate [--json]")
	}

	dbPath := cfg.DBPath()
	before, _, err := appliedMigrations(dbPath)
	if err != nil {
		return err
	}
	// store.Open IS the migrator: one code path applies migrations, whether it
	// was reached by this verb or by starting the server. That is what makes
	// re-running this harmless.
	st, err := a.openStore(cfg)
	if err != nil {
		return err
	}
	if err := st.Close(); err != nil {
		return err
	}
	after, _, err := appliedMigrations(dbPath)
	if err != nil {
		return err
	}
	had := map[string]bool{}
	for _, n := range before {
		had[n] = true
	}
	newly := []string{}
	for _, n := range after {
		if !had[n] {
			newly = append(newly, n)
		}
	}
	res := migrateResult{
		Database: dbPath, Dialect: dialectName(dbPath),
		Applied: newly, Already: len(before), Total: len(after),
	}
	if asJSON {
		return writeJSONTo(a.Stdout, res)
	}
	fmt.Fprintf(a.Stdout, "database %s (%s)\n", res.Database, res.Dialect)
	if len(newly) == 0 {
		fmt.Fprintf(a.Stdout, "  already up to date: %d migration%s applied\n", res.Total, plural(res.Total, "", "s"))
		return nil
	}
	fmt.Fprintf(a.Stdout, "  applied %d migration%s (%d total):\n", len(newly), plural(len(newly), "", "s"), res.Total)
	for _, n := range newly {
		fmt.Fprintf(a.Stdout, "    %s\n", n)
	}
	return nil
}

// dialectName mirrors internal/store's DSN sniffing (unexported there).
func dialectName(dsn string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		return "postgres"
	}
	return "sqlite"
}

func driverFor(dsn string) string {
	if dialectName(dsn) == "postgres" {
		return "pgx"
	}
	return "sqlite"
}

// appliedMigrations reads the recorded migration names from a project database
// WITHOUT migrating or creating it. exists reports whether there was a database
// to read at all (a fresh project's file is absent, and asking must not create
// it — `db status` is an observation, not a mutation).
func appliedMigrations(dsn string) (names []string, exists bool, err error) {
	if dialectName(dsn) == "sqlite" && dsn != ":memory:" {
		if _, statErr := os.Stat(dsn); statErr != nil {
			if os.IsNotExist(statErr) {
				return []string{}, false, nil
			}
			return nil, false, fmt.Errorf("stat %s: %w", dsn, statErr)
		}
	}
	db, err := sql.Open(driverFor(dsn), dsn)
	if err != nil {
		return nil, false, fmt.Errorf("open %s: %w", dsn, err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM schema_migrations ORDER BY name`)
	if err != nil {
		// No migrations table = a database that exists but has never been
		// migrated (or is not ours yet). Not an error: everything is pending.
		return []string{}, true, nil
	}
	defer rows.Close()
	names = []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, true, err
		}
		names = append(names, n)
	}
	return names, true, rows.Err()
}

// canonicalMigrations returns the names of every migration the CURRENT binary
// carries, in applied order, by letting store.Open migrate a throwaway database
// and reading back what it recorded. Derived, not duplicated: adding a migration
// to internal/store cannot leave this list stale.
func canonicalMigrations() ([]string, error) {
	dir, err := os.MkdirTemp("", "nexus-migrations-probe-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	probe := filepath.Join(dir, "probe.db")
	st, err := store.Open(probe)
	if err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	names, exists, err := appliedMigrations(probe)
	if err != nil {
		return nil, err
	}
	if !exists || len(names) == 0 {
		return nil, errors.New("probe database recorded no migrations")
	}
	return names, nil
}
