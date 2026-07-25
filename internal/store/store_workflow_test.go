package store

import (
	"testing"
	"time"
)

func workflowCases() []storeCase {
	return []storeCase{
		{"workflow run upsert on write", caseWorkflowRunUpsert},
		{"workflow run list filters", caseWorkflowRunList},
		{"workflow step upsert keyed by run and step", caseWorkflowStepUpsert},
		{"workflow step statuses table", caseWorkflowStepStatuses},
		{"workflow log survives reopen", caseWorkflowLogSurvivesReopen},
		{"workflow events append only", caseWorkflowEvents},
	}
}

func caseWorkflowRunUpsert(t *testing.T, f *fixture) {
	s := f.open(t)
	start := time.Date(2026, 7, 24, 8, 0, 0, 0, time.UTC)
	r := WorkflowRun{
		ID: "wr1", Workflow: "pr-review", Tenant: "acme",
		Status: WorkflowRunning, Input: `{"pr":7}`,
		StartedAt: start, UpdatedAt: start,
	}
	if err := s.UpsertWorkflowRun(r); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, ok, err := s.GetWorkflowRun("wr1")
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if got.Workflow != "pr-review" || got.Status != WorkflowRunning || got.Input != `{"pr":7}` {
		t.Fatalf("row: %+v", got)
	}
	if !got.StartedAt.Equal(start) {
		t.Fatalf("started_at: %v", got.StartedAt)
	}

	// Same id written again = update, not a second row (upsert-on-write).
	fin := start.Add(90 * time.Second)
	r.Status = WorkflowSucceeded
	r.Output = `{"verdict":"lgtm"}`
	r.UpdatedAt = fin
	r.FinishedAt = &fin
	if err := s.UpsertWorkflowRun(r); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, _, _ = s.GetWorkflowRun("wr1")
	if got.Status != WorkflowSucceeded || got.Output != `{"verdict":"lgtm"}` {
		t.Fatalf("after upsert: %+v", got)
	}
	if got.FinishedAt == nil || !got.FinishedAt.Equal(fin) {
		t.Fatalf("finished_at: %v", got.FinishedAt)
	}
	if !got.StartedAt.Equal(start) {
		t.Fatalf("upsert must not move started_at: %v", got.StartedAt)
	}
	list, err := s.ListWorkflowRuns(WorkflowRunFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("want one row, got %d", len(list))
	}
	if _, ok, err := s.GetWorkflowRun("absent"); err != nil || ok {
		t.Fatalf("absent run: ok=%v err=%v", ok, err)
	}
}

func caseWorkflowRunList(t *testing.T, f *fixture) {
	s := f.open(t)
	base := time.Date(2026, 7, 24, 8, 0, 0, 0, time.UTC)
	seed := []WorkflowRun{
		{ID: "w1", Workflow: "a", Tenant: "t1", Status: WorkflowSucceeded, StartedAt: base, UpdatedAt: base},
		{ID: "w2", Workflow: "b", Tenant: "t1", Status: WorkflowFailed, StartedAt: base.Add(time.Second), UpdatedAt: base},
		{ID: "w3", Workflow: "a", Tenant: "t2", Status: WorkflowSuspended, StartedAt: base.Add(2 * time.Second), UpdatedAt: base},
	}
	for _, r := range seed {
		if err := s.UpsertWorkflowRun(r); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		filter WorkflowRunFilter
		want   []string
	}{
		{"all newest first", WorkflowRunFilter{}, []string{"w3", "w2", "w1"}},
		{"by workflow", WorkflowRunFilter{Workflow: "a"}, []string{"w3", "w1"}},
		{"by status", WorkflowRunFilter{Status: WorkflowSuspended}, []string{"w3"}},
		{"by tenant", WorkflowRunFilter{Tenant: "t1"}, []string{"w2", "w1"}},
		{"limit", WorkflowRunFilter{Limit: 1}, []string{"w3"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.ListWorkflowRuns(tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d rows, want %d", len(got), len(tc.want))
			}
			for i, id := range tc.want {
				if got[i].ID != id {
					t.Fatalf("pos %d: got %s want %s", i, got[i].ID, id)
				}
			}
		})
	}
}

func caseWorkflowStepUpsert(t *testing.T, f *fixture) {
	s := f.open(t)
	base := time.Date(2026, 7, 24, 8, 0, 0, 0, time.UTC)
	if err := s.UpsertWorkflowRun(WorkflowRun{ID: "wr1", Workflow: "w", Status: WorkflowRunning, StartedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	// Write-ahead: running BEFORE execution.
	step := WorkflowStep{RunID: "wr1", StepID: "fetch", Kind: "tool", Status: StepRunning, Attempt: 1, Input: `{"url":"x"}`, StartedAt: base}
	if err := s.UpsertWorkflowStep(step); err != nil {
		t.Fatalf("running: %v", err)
	}
	// ... and done WITH its output snapshot after.
	fin := base.Add(3 * time.Second)
	step.Status = StepDone
	step.Output = `{"body":"ok"}`
	step.Verdict = "supported"
	step.FinishedAt = &fin
	if err := s.UpsertWorkflowStep(step); err != nil {
		t.Fatalf("done: %v", err)
	}
	steps, err := s.WorkflowSteps("wr1")
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 {
		t.Fatalf("want one row for (run, step), got %d: %+v", len(steps), steps)
	}
	got := steps[0]
	if got.Status != StepDone || got.Output != `{"body":"ok"}` || got.Verdict != "supported" || got.Attempt != 1 {
		t.Fatalf("final state: %+v", got)
	}
	if got.FinishedAt == nil || !got.FinishedAt.Equal(fin) {
		t.Fatalf("finished_at: %v", got.FinishedAt)
	}
	one, ok, err := s.GetWorkflowStep("wr1", "fetch")
	if err != nil || !ok {
		t.Fatalf("get step: %v ok=%v", err, ok)
	}
	if one.Input != `{"url":"x"}` {
		t.Fatalf("input snapshot lost: %+v", one)
	}
	if _, ok, err := s.GetWorkflowStep("wr1", "nope"); err != nil || ok {
		t.Fatalf("absent step: ok=%v err=%v", ok, err)
	}
	// A different step id in the same run is a separate row.
	if err := s.UpsertWorkflowStep(WorkflowStep{RunID: "wr1", StepID: "review", Kind: "agent", Status: StepRunning, Attempt: 1, StartedAt: fin}); err != nil {
		t.Fatal(err)
	}
	steps, _ = s.WorkflowSteps("wr1")
	if len(steps) != 2 || steps[0].StepID != "fetch" || steps[1].StepID != "review" {
		t.Fatalf("steps ordered by start: %+v", steps)
	}
}

func caseWorkflowStepStatuses(t *testing.T, f *fixture) {
	s := f.open(t)
	base := time.Date(2026, 7, 24, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		stepID string
		status string
		errMsg string
	}{
		{"a", StepDone, ""},
		{"b", StepFailed, "upstream 500"},
		{"c", StepSkipped, ""},
		{"d", StepWaiting, ""},
		{"e", StepRunning, ""},
	}
	for i, tc := range cases {
		st := WorkflowStep{RunID: "wr1", StepID: tc.stepID, Kind: "tool", Status: tc.status, Attempt: 1,
			Error: tc.errMsg, StartedAt: base.Add(time.Duration(i) * time.Second)}
		if err := s.UpsertWorkflowStep(st); err != nil {
			t.Fatalf("%s: %v", tc.stepID, err)
		}
	}
	steps, err := s.WorkflowSteps("wr1")
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != len(cases) {
		t.Fatalf("got %d steps, want %d", len(steps), len(cases))
	}
	for i, tc := range cases {
		if steps[i].Status != tc.status || steps[i].Error != tc.errMsg {
			t.Fatalf("%s: %+v", tc.stepID, steps[i])
		}
	}
}

// caseWorkflowLogSurvivesReopen is the crash-resume precondition: after a
// process dies, a new store sees exactly which steps were done.
func caseWorkflowLogSurvivesReopen(t *testing.T, f *fixture) {
	s := f.open(t)
	base := time.Date(2026, 7, 24, 8, 0, 0, 0, time.UTC)
	if err := s.UpsertWorkflowRun(WorkflowRun{ID: "wr1", Workflow: "w", Status: WorkflowRunning, StartedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	doneAt := base.Add(time.Second)
	if err := s.UpsertWorkflowStep(WorkflowStep{RunID: "wr1", StepID: "A", Kind: "tool", Status: StepDone, Attempt: 1, Output: `{"n":1}`, StartedAt: base, FinishedAt: &doneAt}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertWorkflowStep(WorkflowStep{RunID: "wr1", StepID: "B", Kind: "tool", Status: StepRunning, Attempt: 1, StartedAt: doneAt}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s2 := f.open(t)
	steps, err := s2.WorkflowSteps("wr1")
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 {
		t.Fatalf("after reopen: %+v", steps)
	}
	if steps[0].Status != StepDone || steps[0].Output != `{"n":1}` {
		t.Fatalf("completed step lost: %+v", steps[0])
	}
	if steps[1].Status != StepRunning {
		t.Fatalf("in-flight step lost: %+v", steps[1])
	}
	run, ok, err := s2.GetWorkflowRun("wr1")
	if err != nil || !ok || run.Status != WorkflowRunning {
		t.Fatalf("run after reopen: %+v ok=%v err=%v", run, ok, err)
	}
}

func caseWorkflowEvents(t *testing.T, f *fixture) {
	s := f.open(t)
	base := time.Date(2026, 7, 24, 8, 0, 0, 0, time.UTC)
	ids := make([]int64, 0, 3)
	for i, e := range []WorkflowEvent{
		{RunID: "wr1", Type: "run.started", Payload: `{}`, At: base},
		{RunID: "wr1", StepID: "A", Type: "step.done", Payload: `{"n":1}`, At: base.Add(time.Second)},
		{RunID: "wr2", Type: "run.started", Payload: `{}`, At: base.Add(2 * time.Second)},
	} {
		id, err := s.AppendWorkflowEvent(e)
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		if id == 0 {
			t.Fatalf("append %d: no id", i)
		}
		ids = append(ids, id)
	}
	if ids[1] <= ids[0] {
		t.Fatalf("event ids must increase: %v", ids)
	}
	got, err := s.WorkflowEvents("wr1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("events for wr1: %+v", got)
	}
	if got[0].Type != "run.started" || got[1].StepID != "A" || got[1].Payload != `{"n":1}` {
		t.Fatalf("event log: %+v", got)
	}
	if !got[0].At.Equal(base) {
		t.Fatalf("event time: %v", got[0].At)
	}
}
