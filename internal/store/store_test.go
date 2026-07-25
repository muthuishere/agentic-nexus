package store

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ---- conformance harness (task 1.6) ----
//
// Every store behaviour is a storeCase in one table, and the table runs against
// every driver. Postgres runs only when NEXUS_TEST_PG names a DSN and SKIPS
// loudly otherwise — it never silently passes.

// storeCase is one behaviour of the store, driver-independent.
type storeCase struct {
	name string
	run  func(t *testing.T, f *fixture)
}

// fixture hands one case a dedicated database it may open and reopen.
type fixture struct {
	dsn string
}

// open opens the fixture's database; calling it twice reopens the SAME database,
// which is what the durability cases assert on.
func (f *fixture) open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(f.dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

type driver struct {
	name string
	// fixture returns a fresh empty database, or t.Skip's when the driver is
	// not available in this environment.
	fixture func(t *testing.T) *fixture
}

func drivers() []driver {
	return []driver{
		{name: "sqlite", fixture: sqliteFixture},
		{name: "postgres", fixture: postgresFixture},
	}
}

func sqliteFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{dsn: filepath.Join(t.TempDir(), "nexus.db")}
}

var pgSchemaSeq int64

func postgresFixture(t *testing.T) *fixture {
	t.Helper()
	base := os.Getenv("NEXUS_TEST_PG")
	if base == "" {
		t.Skip("postgres conformance SKIPPED (not passed): set NEXUS_TEST_PG to a postgres DSN, e.g. postgres://nexus@localhost:5432/nexus_test?sslmode=disable")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatalf("NEXUS_TEST_PG open: %v", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Fatalf("NEXUS_TEST_PG unreachable: %v", err)
	}
	schema := fmt.Sprintf("nexus_test_%d_%d", os.Getpid(), atomic.AddInt64(&pgSchemaSeq, 1))
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		admin.Close()
		t.Fatalf("create schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		defer admin.Close()
		if _, err := admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); err != nil {
			t.Logf("drop schema %s: %v", schema, err)
		}
	})
	dsn, err := withSearchPath(base, schema)
	if err != nil {
		t.Fatalf("dsn: %v", err)
	}
	return &fixture{dsn: dsn}
}

func withSearchPath(dsn, schema string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// TestStoreConformance is the whole store test suite: one table of behaviours,
// executed against every driver.
func TestStoreConformance(t *testing.T) {
	cases := conformanceCases()
	for _, d := range drivers() {
		t.Run(d.name, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					c.run(t, d.fixture(t))
				})
			}
		})
	}
}

func conformanceCases() []storeCase {
	var all []storeCase
	all = append(all, coreCases()...)
	all = append(all, workflowCases()...)
	all = append(all, gatewayCases()...)
	all = append(all, fleetCases()...)
	all = append(all, costCases()...)
	all = append(all, sourcesCases()...)
	return all
}

// ---- M0 core behaviours ----

func coreCases() []storeCase {
	return []storeCase{
		{"open creates schema and reopens", caseOpenReopen},
		{"migrations are ordered and idempotent", caseMigrationsIdempotent},
		{"run lifecycle", caseRunLifecycle},
		{"list runs filters", caseListRunsFilters},
		{"score upsert and aggregate", caseScoreUpsertAndAggregate},
		{"conversations survive reopen", caseConversationsSurviveReopen},
		{"stored agents upsert", caseStoredAgentsUpsert},
		{"schedules crud and ticks", caseSchedulesCRUDAndTicks},
		{"delete manifest schedules for agent", caseDeleteManifestSchedules},
		{"no credential columns anywhere", caseNoCredentialColumns},
	}
}

func caseOpenReopen(t *testing.T, f *fixture) {
	s := f.open(t)
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	s2 := f.open(t)
	if _, err := s2.ListRuns(RunFilter{}); err != nil {
		t.Fatalf("query after reopen: %v", err)
	}
}

func caseMigrationsIdempotent(t *testing.T, f *fixture) {
	s := f.open(t)
	first, err := s.appliedMigrations()
	if err != nil {
		t.Fatalf("applied: %v", err)
	}
	if len(first) == 0 {
		t.Fatal("no migrations recorded")
	}
	for i := 1; i < len(first); i++ {
		if first[i-1] >= first[i] {
			t.Fatalf("migrations not ordered: %v", first)
		}
	}
	s.Close()

	s2 := f.open(t)
	second, err := s2.appliedMigrations()
	if err != nil {
		t.Fatalf("applied after reopen: %v", err)
	}
	if len(second) != len(first) {
		t.Fatalf("re-applied migrations: %v then %v", first, second)
	}
	// A second Open must not have disturbed data-carrying tables either.
	if _, err := s2.ListStoredAgents(); err != nil {
		t.Fatalf("query after reopen: %v", err)
	}
}

func caseRunLifecycle(t *testing.T, f *fixture) {
	s := f.open(t)
	started := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	if err := s.CreateRun(Run{ID: "r1", Agent: "a", Prompt: "hi", Status: RunRunning, StartedAt: started}); err != nil {
		t.Fatalf("create: %v", err)
	}
	r, err := s.GetRun("r1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if r.Status != RunRunning || r.Agent != "a" {
		t.Fatalf("unexpected run: %+v", r)
	}
	fin := started.Add(2 * time.Second)
	if err := s.FinishRun("r1", RunSucceeded, "answer", 42, 3, "supported", fin); err != nil {
		t.Fatalf("finish: %v", err)
	}
	r, _ = s.GetRun("r1")
	if r.Status != RunSucceeded || r.Answer != "answer" || r.Tokens != 42 || r.Turns != 3 || r.Verdict != "supported" {
		t.Fatalf("after finish: %+v", r)
	}
	if r.FinishedAt == nil || !r.FinishedAt.Equal(fin) {
		t.Fatalf("finished_at: %v", r.FinishedAt)
	}
	if err := s.FinishRun("nope", RunFailed, "", 0, 0, "", fin); err == nil {
		t.Fatal("finishing an unknown run must error")
	}
}

func caseListRunsFilters(t *testing.T, f *fixture) {
	s := f.open(t)
	base := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	seed := []Run{
		{ID: "r1", Agent: "a", Status: RunSucceeded, StartedAt: base},
		{ID: "r2", Agent: "b", Status: RunFailed, StartedAt: base.Add(time.Second)},
		{ID: "r3", Agent: "a", Status: RunRunning, StartedAt: base.Add(2 * time.Second)},
	}
	for _, r := range seed {
		if err := s.CreateRun(r); err != nil {
			t.Fatal(err)
		}
		if r.Status != RunRunning {
			fin := r.StartedAt.Add(time.Second)
			if err := s.FinishRun(r.ID, r.Status, "", 0, 0, "", fin); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name   string
		filter RunFilter
		want   []string // expected ids, newest first
	}{
		{"all", RunFilter{}, []string{"r3", "r2", "r1"}},
		{"by agent", RunFilter{Agent: "a"}, []string{"r3", "r1"}},
		{"by status", RunFilter{Status: RunFailed}, []string{"r2"}},
		{"agent+status", RunFilter{Agent: "a", Status: RunSucceeded}, []string{"r1"}},
		{"limit", RunFilter{Limit: 2}, []string{"r3", "r2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.ListRuns(tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d runs, want %d", len(got), len(tc.want))
			}
			for i, id := range tc.want {
				if got[i].ID != id {
					t.Fatalf("pos %d: got %s want %s", i, got[i].ID, id)
				}
			}
		})
	}
}

func caseScoreUpsertAndAggregate(t *testing.T, f *fixture) {
	s := f.open(t)
	now := time.Now().UTC()
	sc := Score{RunID: "r1", Agent: "a", Scorer: "grounded-gate", Value: 0.0, Verdict: "unsupported", Reason: "claim x", CreatedAt: now}
	if err := s.SaveScore(sc); err != nil {
		t.Fatal(err)
	}
	sc.Value = 1.0
	sc.Verdict = "supported"
	if err := s.SaveScore(sc); err != nil {
		t.Fatal(err)
	}
	got, err := s.ScoresByRun("r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Value != 1.0 || got[0].Verdict != "supported" {
		t.Fatalf("upsert failed: %+v", got)
	}
	if err := s.SaveScore(Score{RunID: "r2", Agent: "a", Scorer: "grounded-gate", Value: 0.0, Verdict: "unsupported", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	avg, n, err := s.AgentScoreAverage("a", "grounded-gate")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || avg != 0.5 {
		t.Fatalf("aggregate: avg=%v n=%d", avg, n)
	}
}

func caseConversationsSurviveReopen(t *testing.T, f *fixture) {
	s := f.open(t)
	cs := s.Conversations()
	msgs := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "assistant", "content": "hello"},
	}
	if err := cs.Save("c1", msgs); err != nil {
		t.Fatal(err)
	}
	// Absent id -> nil, nil.
	if got, err := cs.Get("nope"); err != nil || got != nil {
		t.Fatalf("absent: %v %v", got, err)
	}
	s.Close()

	s2 := f.open(t)
	got, err := s2.Conversations().Get("c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d messages, want 2", len(got))
	}
	m0, _ := got[0].(map[string]any)
	if m0["content"] != "hi" {
		t.Fatalf("first message: %+v", got[0])
	}
}

func caseStoredAgentsUpsert(t *testing.T, f *fixture) {
	s := f.open(t)
	now := time.Now().UTC()
	if err := s.UpsertStoredAgent(StoredAgent{Name: "a", Dir: "/x/a", ManifestHash: "h1", CompiledAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertStoredAgent(StoredAgent{Name: "a", Dir: "/x/a", ManifestHash: "h2", CompiledAt: now}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListStoredAgents()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ManifestHash != "h2" {
		t.Fatalf("upsert: %+v", got)
	}
	if err := s.DeleteStoredAgent("a"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ListStoredAgents()
	if len(got) != 0 {
		t.Fatalf("delete: %+v", got)
	}
}

func caseSchedulesCRUDAndTicks(t *testing.T, f *fixture) {
	s := f.open(t)
	now := time.Date(2026, 7, 23, 9, 0, 0, 0, time.UTC)
	id, err := s.CreateSchedule(Schedule{Agent: "a", Cron: "0 9 * * *", Prompt: "digest", Source: ScheduleSourceManifest, NextRun: now, CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("no id")
	}
	list, err := s.ListSchedules("")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Prompt != "digest" {
		t.Fatalf("list: %+v", list)
	}
	next := now.Add(24 * time.Hour)
	if err := s.SetScheduleNextRun(id, next); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListSchedules("a")
	if !list[0].NextRun.Equal(next) {
		t.Fatalf("next_run: %v", list[0].NextRun)
	}
	// Tick recording is idempotent per (schedule, due).
	first, err := s.RecordTick(id, now)
	if err != nil {
		t.Fatal(err)
	}
	if !first {
		t.Fatal("first tick should record")
	}
	second, err := s.RecordTick(id, now)
	if err != nil {
		t.Fatal(err)
	}
	if second {
		t.Fatal("duplicate tick must not record")
	}
	if err := s.DeleteSchedule(id); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListSchedules("")
	if len(list) != 0 {
		t.Fatalf("after delete: %+v", list)
	}
}

func caseDeleteManifestSchedules(t *testing.T, f *fixture) {
	s := f.open(t)
	now := time.Now().UTC()
	mustCreate := func(agent string, src ScheduleSource) int64 {
		id, err := s.CreateSchedule(Schedule{Agent: agent, Cron: "* * * * *", Prompt: "p", Source: src, NextRun: now, CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	mustCreate("a", ScheduleSourceManifest)
	toolID := mustCreate("a", ScheduleSourceTool)
	mustCreate("b", ScheduleSourceManifest)
	if err := s.DeleteManifestSchedules("a"); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListSchedules("")
	if len(list) != 2 {
		t.Fatalf("want 2 schedules left, got %+v", list)
	}
	for _, sc := range list {
		if sc.Agent == "a" && sc.ID != toolID {
			t.Fatalf("manifest schedule for a survived: %+v", sc)
		}
	}
}

// caseNoCredentialColumns is a standing guard: no table in this store may have a
// column that looks like a place to park a provider credential. The gateway is
// the package that holds keys, and it holds them in the process environment
// only — nothing here may ever persist one.
func caseNoCredentialColumns(t *testing.T, f *fixture) {
	s := f.open(t)
	cols, err := s.allColumns()
	if err != nil {
		t.Fatalf("introspect: %v", err)
	}
	if len(cols) == 0 {
		t.Fatal("no columns introspected")
	}
	// "token" alone is allowed (it names a platform token IDENTIFIER, never a
	// value); "*_hash" is allowed (a digest is not a credential).
	banned := []string{"api_key", "apikey", "secret", "password", "passwd", "bearer", "authorization", "credential", "private_key"}
	for _, c := range cols {
		if strings.HasSuffix(c.column, "_hash") {
			continue
		}
		for _, b := range banned {
			if strings.Contains(c.column, b) {
				t.Fatalf("%s.%s looks like a credential column", c.table, c.column)
			}
		}
	}
}
