package storebind

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/store"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

func newBinding(t *testing.T) (*WorkflowStore, *store.Store) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &WorkflowStore{Store: s, Tenant: "acme"}, s
}

// TestWorkflowStoreRoundTrip exercises the contract the engine actually calls.
func TestWorkflowStoreRoundTrip(t *testing.T) {
	b, _ := newBinding(t)

	if err := b.CreateRun("wr-1", "review", map[string]any{"pr": 42}); err != nil {
		t.Fatal(err)
	}
	name, status, input, err := b.GetRun("wr-1")
	if err != nil {
		t.Fatal(err)
	}
	if name != "review" || status != workflow.RunRunning || input["pr"] != float64(42) {
		t.Fatalf("run = %q/%s/%#v", name, status, input)
	}

	if err := b.SetStep("wr-1", "fetch", workflow.StepRunning, nil, workflow.StepMeta{Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := b.SetStep("wr-1", "fetch", workflow.StepDone,
		map[string]any{"body": "hello"},
		workflow.StepMeta{Attempt: 1, Verdict: "supported", Input: map[string]any{"url": "x"}}); err != nil {
		t.Fatal(err)
	}
	steps, err := b.LoadSteps("wr-1")
	if err != nil {
		t.Fatal(err)
	}
	got := steps["fetch"]
	if got.Status != workflow.StepDone || got.Output["body"] != "hello" || got.Verdict != "supported" || got.Attempt != 1 {
		t.Fatalf("step = %+v", got)
	}

	if err := b.SetRunStatus("wr-1", workflow.RunDone); err != nil {
		t.Fatal(err)
	}
	if _, status, _, _ = b.GetRun("wr-1"); status != workflow.RunDone {
		t.Fatalf("status = %s", status)
	}

	if _, _, _, err := b.GetRun("nope"); err == nil {
		t.Fatal("unknown run must error")
	}
}

func TestWorkflowStoreEvents(t *testing.T) {
	b, _ := newBinding(t)
	if err := b.CreateRun("wr-2", "hitl", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := b.GetEvent("wr-2", "approval"); err != nil || ok {
		t.Fatalf("undelivered event should be absent: ok=%v err=%v", ok, err)
	}
	if err := b.PutEvent("wr-2", "approval", map[string]any{"by": "a"}); err != nil {
		t.Fatal(err)
	}
	if err := b.PutEvent("wr-2", "approval", map[string]any{"by": "b"}); err != nil {
		t.Fatal(err)
	}
	payload, ok, err := b.GetEvent("wr-2", "approval")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if payload["by"] != "b" {
		t.Fatalf("last delivery should win, got %#v", payload)
	}
	// A different event name must not match.
	if _, ok, _ := b.GetEvent("wr-2", "rejection"); ok {
		t.Fatal("event names must not collide")
	}
}

func TestWaitingStepIsRecordedOnTheRun(t *testing.T) {
	b, s := newBinding(t)
	if err := b.CreateRun("wr-3", "hitl", nil); err != nil {
		t.Fatal(err)
	}
	if err := b.SetStep("wr-3", "gate", workflow.StepWaiting, nil, workflow.StepMeta{}); err != nil {
		t.Fatal(err)
	}
	if err := b.SetRunStatus("wr-3", workflow.RunSuspended); err != nil {
		t.Fatal(err)
	}
	r, ok, err := s.GetWorkflowRun("wr-3")
	if err != nil || !ok {
		t.Fatal(err)
	}
	if r.WaitingStep != "gate" {
		t.Fatalf("waiting step = %q, want gate", r.WaitingStep)
	}
	// A suspended run is still live: no finish stamp.
	if r.FinishedAt != nil {
		t.Fatal("a suspended run must not be stamped finished")
	}
}

// TestEngineRunsDurablyAgainstTheRealStore is the point of this package: the
// engine's crash-resume guarantee must hold against SQLite, not just the fake.
func TestEngineRunsDurablyAgainstTheRealStore(t *testing.T) {
	b, _ := newBinding(t)
	g, err := workflow.CompileYAML([]byte(`
name: real
flow:
  - {id: one, uses: "tool:alpha"}
  - {id: two, uses: "tool:beta"}
  - {id: three, uses: "tool:gamma"}
`))
	if err != nil {
		t.Fatal(err)
	}

	calls := map[string]int{}
	ctx, cancel := context.WithCancel(context.Background())
	invoke := func(c context.Context, kind workflow.StepKind, target string, in map[string]any) (map[string]any, error) {
		calls[target]++
		if target == "beta" {
			cancel() // crash while step two is in flight
		}
		return map[string]any{"target": target}, nil
	}

	first := &workflow.Engine{Store: b, Invoke: invoke}
	if _, err := first.Start(ctx, g, "wr-4", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}

	second := &workflow.Engine{Store: b, Invoke: func(c context.Context, kind workflow.StepKind, target string, in map[string]any) (map[string]any, error) {
		calls[target]++
		return map[string]any{"target": target}, nil
	}}
	if _, err := second.Resume(context.Background(), g, "wr-4"); err != nil {
		t.Fatal(err)
	}
	if calls["alpha"] != 1 {
		t.Fatalf("completed step re-ran: alpha called %d times", calls["alpha"])
	}
	if calls["gamma"] != 1 {
		t.Fatalf("resume did not finish the run: gamma called %d times", calls["gamma"])
	}
	if _, status, _, _ := b.GetRun("wr-4"); status != workflow.RunDone {
		t.Fatalf("resumed run status = %s", status)
	}
}
