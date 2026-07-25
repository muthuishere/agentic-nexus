package cli

// 4.4: `db status` observes, `db migrate` applies (idempotently). The important
// properties: status on a FRESH project reports the pending set and exits ZERO
// without creating anything, and migrate twice is a no-op the second time.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDBStatusOnFreshProject(t *testing.T) {
	a, out, errBuf := newApp(t)
	dbPath := filepath.Join(a.Dir, ".nexus", "nexus.db")

	if code := a.Main(context.Background(), []string{"db", "status", "--json"}); code != 0 {
		t.Fatalf("db status exit %d (a pending schema is not a failure); stderr=%s", code, errBuf.String())
	}
	var st migrationStatus
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("db status --json is not JSON: %v (%s)", err, out.String())
	}
	if st.Exists {
		t.Fatal("a fresh project has no database yet")
	}
	if len(st.Applied) != 0 {
		t.Fatalf("nothing can be applied yet: %v", st.Applied)
	}
	if len(st.Pending) == 0 || st.UpToDate {
		t.Fatalf("every migration should be pending: %+v", st)
	}
	if st.Dialect != "sqlite" {
		t.Fatalf("dialect = %q", st.Dialect)
	}
	// Observing must not create the database.
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("db status created %s (it must be read-only)", dbPath)
	}

	out.Reset()
	if code := a.Main(context.Background(), []string{"db", "status"}); code != 0 {
		t.Fatalf("db status (human) exit %d", code)
	}
	if !strings.Contains(out.String(), "pending:") {
		t.Fatalf("human status should report pending migrations: %s", out.String())
	}
}

func TestDBMigrateIsIdempotent(t *testing.T) {
	a, out, errBuf := newApp(t)

	if code := a.Main(context.Background(), []string{"db", "migrate", "--json"}); code != 0 {
		t.Fatalf("db migrate exit %d; stderr=%s", code, errBuf.String())
	}
	var first migrateResult
	if err := json.Unmarshal(out.Bytes(), &first); err != nil {
		t.Fatalf("db migrate --json is not JSON: %v (%s)", err, out.String())
	}
	if len(first.Applied) == 0 || first.Already != 0 {
		t.Fatalf("the first migrate should apply everything: %+v", first)
	}
	if first.Total != len(first.Applied) {
		t.Fatalf("total should equal what was applied: %+v", first)
	}

	out.Reset()
	if code := a.Main(context.Background(), []string{"db", "migrate", "--json"}); code != 0 {
		t.Fatalf("second db migrate exit %d", code)
	}
	var second migrateResult
	if err := json.Unmarshal(out.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Applied) != 0 {
		t.Fatalf("re-running migrate must apply nothing: %+v", second)
	}
	if second.Total != first.Total {
		t.Fatalf("migration count changed: %d then %d", first.Total, second.Total)
	}

	// And status now reports a clean schema.
	out.Reset()
	if code := a.Main(context.Background(), []string{"db", "status", "--json"}); code != 0 {
		t.Fatalf("db status after migrate exit %d", code)
	}
	var st migrationStatus
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.UpToDate || len(st.Pending) != 0 || len(st.Applied) != first.Total {
		t.Fatalf("status after migrate: %+v", st)
	}
	if !st.Exists {
		t.Fatal("the database exists after migrate")
	}
}

func TestDBUnknownSubcommandFails(t *testing.T) {
	a, _, errBuf := newApp(t)
	if code := a.Main(context.Background(), []string{"db", "drop"}); code == 0 {
		t.Fatal("an unknown db subcommand must exit non-zero")
	}
	if !strings.Contains(errBuf.String(), "drop") {
		t.Fatalf("stderr should name it: %q", errBuf.String())
	}
	if code := a.Main(context.Background(), []string{"db"}); code == 0 {
		t.Fatal("bare `db` must exit non-zero with usage")
	}
}
