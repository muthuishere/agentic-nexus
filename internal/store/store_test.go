package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenCreatesSchemaAndReopens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nexus.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if _, err := s2.ListRuns(RunFilter{}); err != nil {
		t.Fatalf("query after reopen: %v", err)
	}
}

func TestRunLifecycle(t *testing.T) {
	s := openTemp(t)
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
}

func TestListRunsFilters(t *testing.T) {
	s := openTemp(t)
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

func TestScoreUpsertAndAggregate(t *testing.T) {
	s := openTemp(t)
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

func TestConversationStoreSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nexus.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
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

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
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

func TestStoredAgentsUpsert(t *testing.T) {
	s := openTemp(t)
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

func TestSchedulesCRUDAndTicks(t *testing.T) {
	s := openTemp(t)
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

func TestDeleteManifestSchedulesForAgent(t *testing.T) {
	s := openTemp(t)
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
