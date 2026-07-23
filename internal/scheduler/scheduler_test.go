package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func loadManifest(t *testing.T, yaml string) *manifest.Manifest {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSyncManifestAddAndRemove(t *testing.T) {
	st := openStore(t)
	clock := &fakeClock{now: time.Date(2026, 7, 23, 8, 0, 0, 0, time.UTC)}
	s := &Scheduler{Store: st, Clock: clock}

	m := loadManifest(t, "name: a\ndoes: x\nschedule:\n  - cron: '0 9 * * *'\n    prompt: digest\n")
	if err := s.SyncManifest(m); err != nil {
		t.Fatal(err)
	}
	list, _ := st.ListSchedules("a")
	if len(list) != 1 || list[0].Source != store.ScheduleSourceManifest {
		t.Fatalf("schedules: %+v", list)
	}
	want := time.Date(2026, 7, 23, 9, 0, 0, 0, time.UTC)
	if !list[0].NextRun.Equal(want) {
		t.Fatalf("next_run = %v, want %v", list[0].NextRun, want)
	}

	// Tool-created schedule survives a re-sync; removed manifest entry does not.
	if _, err := st.CreateSchedule(store.Schedule{Agent: "a", Cron: "* * * * *", Prompt: "tooled", Source: store.ScheduleSourceTool, NextRun: clock.Now(), CreatedAt: clock.Now()}); err != nil {
		t.Fatal(err)
	}
	m2 := loadManifest(t, "name: a\ndoes: x\n")
	if err := s.SyncManifest(m2); err != nil {
		t.Fatal(err)
	}
	list, _ = st.ListSchedules("a")
	if len(list) != 1 || list[0].Source != store.ScheduleSourceTool {
		t.Fatalf("after resync: %+v", list)
	}
}

func TestTickFiresDueScheduleOnce(t *testing.T) {
	st := openStore(t)
	clock := &fakeClock{now: time.Date(2026, 7, 23, 8, 59, 0, 0, time.UTC)}
	var mu sync.Mutex
	var fired []string
	s := &Scheduler{
		Store: st,
		Clock: clock,
		Run: func(_ context.Context, agent, prompt string) error {
			mu.Lock()
			fired = append(fired, agent+":"+prompt)
			mu.Unlock()
			return nil
		},
		Logf: func(string, ...any) {},
	}
	m := loadManifest(t, "name: a\ndoes: x\nschedule:\n  - cron: '0 9 * * *'\n    prompt: digest\n")
	if err := s.SyncManifest(m); err != nil {
		t.Fatal(err)
	}

	// Before due: nothing fires.
	if err := s.TickOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(fired) != 0 {
		t.Fatalf("fired early: %v", fired)
	}

	// At due: fires exactly once.
	clock.advance(2 * time.Minute) // 09:01
	if err := s.TickOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.TickOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(fired) != 1 || fired[0] != "a:digest" {
		t.Fatalf("fired: %v", fired)
	}
	// next_run advanced to tomorrow.
	list, _ := st.ListSchedules("a")
	want := time.Date(2026, 7, 24, 9, 0, 0, 0, time.UTC)
	if !list[0].NextRun.Equal(want) {
		t.Fatalf("next_run = %v, want %v", list[0].NextRun, want)
	}
}

func TestRestartDoesNotDoubleFire(t *testing.T) {
	st := openStore(t)
	clock := &fakeClock{now: time.Date(2026, 7, 23, 8, 59, 0, 0, time.UTC)}
	var fired int
	newScheduler := func() *Scheduler {
		return &Scheduler{
			Store: st,
			Clock: clock,
			Run: func(_ context.Context, _, _ string) error {
				fired++
				return nil
			},
			Logf: func(string, ...any) {},
		}
	}
	s1 := newScheduler()
	m := loadManifest(t, "name: a\ndoes: x\nschedule:\n  - cron: '0 9 * * *'\n    prompt: digest\n")
	if err := s1.SyncManifest(m); err != nil {
		t.Fatal(err)
	}
	clock.advance(2 * time.Minute)
	if err := s1.TickOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	// "Restart": fresh scheduler over the same store. Simulate a stale
	// next_run write race by resetting next_run to the already-fired due.
	due := time.Date(2026, 7, 23, 9, 0, 0, 0, time.UTC)
	list, _ := st.ListSchedules("a")
	if err := st.SetScheduleNextRun(list[0].ID, due); err != nil {
		t.Fatal(err)
	}
	s2 := newScheduler()
	if err := s2.TickOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fired != 1 {
		t.Fatalf("fired %d times, want 1", fired)
	}
}

func TestMissedTicksSkipped(t *testing.T) {
	st := openStore(t)
	clock := &fakeClock{now: time.Date(2026, 7, 23, 8, 59, 0, 0, time.UTC)}
	var fired int
	var logs []string
	s := &Scheduler{
		Store: st,
		Clock: clock,
		Run: func(_ context.Context, _, _ string) error {
			fired++
			return nil
		},
		Logf: func(format string, args ...any) {
			logs = append(logs, format)
		},
	}
	// Every-minute schedule; go down for an hour.
	m := loadManifest(t, "name: a\ndoes: x\nschedule:\n  - cron: '* * * * *'\n    prompt: p\n")
	if err := s.SyncManifest(m); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Hour)
	if err := s.TickOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fired != 1 {
		t.Fatalf("fired %d, want exactly 1 (missed ticks skipped)", fired)
	}
	// next_run is in the future relative to now.
	list, _ := st.ListSchedules("a")
	if !list[0].NextRun.After(clock.Now()) {
		t.Fatalf("next_run %v not in the future of %v", list[0].NextRun, clock.Now())
	}
	found := false
	for _, l := range logs {
		if strings.Contains(l, "missed ticks") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missed-tick skip not logged: %v", logs)
	}
}

func TestCronToolsTable(t *testing.T) {
	st := openStore(t)
	clock := &fakeClock{now: time.Date(2026, 7, 23, 8, 0, 0, 0, time.UTC)}
	tools := CronTools(st, "a", clock)
	byName := map[string]int{}
	for i, tl := range tools {
		byName[tl.Name] = i
	}

	// create: happy path
	res, err := tools[byName["cron_create"]].Execute(map[string]any{"cron": "0 9 * * *", "prompt": "digest"}, nil)
	if err != nil || res.IsError {
		t.Fatalf("create: %v %+v", err, res)
	}
	list, _ := st.ListSchedules("a")
	if len(list) != 1 || list[0].Source != store.ScheduleSourceTool || list[0].Agent != "a" {
		t.Fatalf("created: %+v", list)
	}

	// create: invalid cron rejected
	res, _ = tools[byName["cron_create"]].Execute(map[string]any{"cron": "not-cron", "prompt": "x"}, nil)
	if !res.IsError || !strings.Contains(res.Output, "invalid cron") {
		t.Fatalf("invalid cron: %+v", res)
	}
	if l, _ := st.ListSchedules("a"); len(l) != 1 {
		t.Fatalf("row created despite invalid cron: %+v", l)
	}

	// list
	res, _ = tools[byName["cron_list"]].Execute(nil, nil)
	if res.IsError || !strings.Contains(res.Output, "digest") {
		t.Fatalf("list: %+v", res)
	}

	// delete: other agent's schedule invisible
	otherID, _ := st.CreateSchedule(store.Schedule{Agent: "b", Cron: "* * * * *", Prompt: "x", Source: store.ScheduleSourceTool, NextRun: clock.Now(), CreatedAt: clock.Now()})
	res, _ = tools[byName["cron_delete"]].Execute(map[string]any{"id": float64(otherID)}, nil)
	if !res.IsError {
		t.Fatalf("cross-agent delete must fail: %+v", res)
	}

	// delete own
	res, _ = tools[byName["cron_delete"]].Execute(map[string]any{"id": float64(list[0].ID)}, nil)
	if res.IsError {
		t.Fatalf("delete: %+v", res)
	}
	if l, _ := st.ListSchedules("a"); len(l) != 0 {
		t.Fatalf("not deleted: %+v", l)
	}
}
