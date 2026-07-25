// Package storebind wires the interface-first M1 packages to the real store.
//
// internal/workflow, internal/obs, internal/gateway and internal/hub each define
// the narrow persistence contract they need and are tested against fakes. That
// keeps them independent of the database — but something has to implement those
// contracts over *store.Store, and that something must not live in either side
// (the store would otherwise depend on every consumer, and each consumer on the
// store). It lives here.
package storebind

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/store"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// WorkflowStore implements workflow.Store over the durable store.
type WorkflowStore struct {
	Store *store.Store
	// Tenant tags the runs this binding creates (multi-tenant hubs).
	Tenant string
	// Now is injectable for tests; nil ⇒ time.Now.
	Now func() time.Time
}

var _ workflow.Store = (*WorkflowStore)(nil)

func (w *WorkflowStore) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now().UTC()
}

// encodeJSON renders a snapshot for an opaque JSON column. A value that cannot
// be marshalled is an error, not silently dropped data.
func encodeJSON(v map[string]any) (string, error) {
	if len(v) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func decodeJSON(s string) (map[string]any, error) {
	if s == "" {
		return nil, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (w *WorkflowStore) CreateRun(runID, name string, input map[string]any) error {
	in, err := encodeJSON(input)
	if err != nil {
		return fmt.Errorf("encode run input: %w", err)
	}
	now := w.now()
	return w.Store.UpsertWorkflowRun(store.WorkflowRun{
		ID: runID, Workflow: name, Tenant: w.Tenant,
		Status: string(workflow.RunRunning), Input: in,
		StartedAt: now, UpdatedAt: now,
	})
}

func (w *WorkflowStore) GetRun(runID string) (string, workflow.RunStatus, map[string]any, error) {
	r, ok, err := w.Store.GetWorkflowRun(runID)
	if err != nil {
		return "", "", nil, err
	}
	if !ok {
		return "", "", nil, fmt.Errorf("no such workflow run %q", runID)
	}
	input, err := decodeJSON(r.Input)
	if err != nil {
		return "", "", nil, fmt.Errorf("decode run input: %w", err)
	}
	return r.Workflow, workflow.RunStatus(r.Status), input, nil
}

func (w *WorkflowStore) SetRunStatus(runID string, status workflow.RunStatus) error {
	r, ok, err := w.Store.GetWorkflowRun(runID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no such workflow run %q", runID)
	}
	now := w.now()
	r.Status, r.UpdatedAt = string(status), now
	// A terminal status stamps FinishedAt; suspended deliberately does NOT — a
	// suspended run is still live, waiting on a human or a webhook.
	switch status {
	case workflow.RunDone, workflow.RunFailed:
		r.FinishedAt = &now
		r.WaitingStep = ""
	case workflow.RunRunning:
		r.FinishedAt = nil
		r.WaitingStep = ""
	}
	return w.Store.UpsertWorkflowRun(r)
}

func (w *WorkflowStore) SetStep(runID, stepID string, status workflow.StepStatus, output map[string]any, meta workflow.StepMeta) error {
	out, err := encodeJSON(output)
	if err != nil {
		return fmt.Errorf("encode step output: %w", err)
	}
	in, err := encodeJSON(meta.Input)
	if err != nil {
		return fmt.Errorf("encode step input: %w", err)
	}
	now := w.now()
	st := store.WorkflowStep{
		RunID: runID, StepID: stepID, Status: string(status),
		Attempt: meta.Attempt, Input: in, Output: out,
		Error: meta.Err, Verdict: meta.Verdict, StartedAt: now,
	}
	// Preserve the original StartedAt across the running → done transition, so a
	// step's duration is readable from its own row.
	if prev, ok, err := w.Store.GetWorkflowStep(runID, stepID); err == nil && ok && !prev.StartedAt.IsZero() {
		st.StartedAt = prev.StartedAt
	}
	switch status {
	case workflow.StepDone, workflow.StepFailed, workflow.StepSkipped:
		st.FinishedAt = &now
	}
	if err := w.Store.UpsertWorkflowStep(st); err != nil {
		return err
	}
	// A run parked on a wait step records WHICH step it is parked on, so the API
	// can tell a caller what event the run is waiting for.
	if status == workflow.StepWaiting {
		if r, ok, err := w.Store.GetWorkflowRun(runID); err == nil && ok {
			r.WaitingStep, r.UpdatedAt = stepID, now
			if err := w.Store.UpsertWorkflowRun(r); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *WorkflowStore) LoadSteps(runID string) (map[string]workflow.StepState, error) {
	steps, err := w.Store.WorkflowSteps(runID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]workflow.StepState, len(steps))
	for _, st := range steps {
		output, err := decodeJSON(st.Output)
		if err != nil {
			return nil, fmt.Errorf("decode output of step %q: %w", st.StepID, err)
		}
		out[st.StepID] = workflow.StepState{
			Status:  workflow.StepStatus(st.Status),
			Output:  output,
			Verdict: st.Verdict,
			Attempt: st.Attempt,
			Err:     st.Error,
		}
	}
	return out, nil
}

// eventType namespaces resume events in the shared event log, so a workflow
// event named "done" can never be mistaken for an engine status entry.
func eventType(event string) string { return "resume:" + event }

func (w *WorkflowStore) PutEvent(runID, event string, payload map[string]any) error {
	raw, err := encodeJSON(payload)
	if err != nil {
		return fmt.Errorf("encode event payload: %w", err)
	}
	_, err = w.Store.AppendWorkflowEvent(store.WorkflowEvent{
		RunID: runID, Type: eventType(event), Payload: raw, At: w.now(),
	})
	return err
}

func (w *WorkflowStore) GetEvent(runID, event string) (map[string]any, bool, error) {
	events, err := w.Store.WorkflowEvents(runID)
	if err != nil {
		return nil, false, err
	}
	// Last delivery wins: re-sending an approval supersedes the earlier one.
	want := eventType(event)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != want {
			continue
		}
		payload, err := decodeJSON(events[i].Payload)
		if err != nil {
			return nil, false, fmt.Errorf("decode event payload: %w", err)
		}
		if payload == nil {
			payload = map[string]any{}
		}
		return payload, true, nil
	}
	return nil, false, nil
}
