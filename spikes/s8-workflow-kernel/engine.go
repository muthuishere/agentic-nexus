package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

// StepFunc is a registered step implementation (simulating agent/tool/http
// step kinds for the spike).
type StepFunc func(ctx context.Context, in map[string]any) (map[string]any, error)

// Funcs is the step registry.
type Funcs map[string]StepFunc

// ErrSuspended is returned when a run parks on a wait node.
var ErrSuspended = errors.New("run suspended: waiting for event")

// Engine walks a Graph, snapshotting every step transition to the Store
// before proceeding. A fresh Engine over the same store can Resume a run.
type Engine struct {
	store *Store
	funcs Funcs

	mu  sync.Mutex
	log []string // step completion order, for tests / parity checks
}

// NewEngine builds an engine over a store and a step registry.
func NewEngine(store *Store, funcs Funcs) *Engine {
	return &Engine{store: store, funcs: funcs}
}

// ExecutionLog returns the ids of steps completed by THIS engine instance,
// in completion order.
func (e *Engine) ExecutionLog() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.log...)
}

// Start creates a run and walks the graph from the beginning.
func (e *Engine) Start(ctx context.Context, g *Graph, runID string) (map[string]map[string]any, error) {
	if err := e.store.CreateRun(runID, g.Name); err != nil {
		return nil, err
	}
	return e.walk(ctx, g, runID, map[string]map[string]any{})
}

// Resume reloads a run's snapshots and continues it: done steps are skipped
// (their stored outputs reused), everything else executes.
func (e *Engine) Resume(ctx context.Context, g *Graph, runID string) (map[string]map[string]any, error) {
	wf, _, err := e.store.GetRun(runID)
	if err != nil {
		return nil, fmt.Errorf("load run %s: %w", runID, err)
	}
	if wf != g.Name {
		return nil, fmt.Errorf("run %s belongs to workflow %q, not %q", runID, wf, g.Name)
	}
	states, err := e.store.LoadSteps(runID)
	if err != nil {
		return nil, err
	}
	outputs := map[string]map[string]any{}
	for id, st := range states {
		if st.Status == StepDone {
			outputs[id] = st.Output
		}
	}
	if err := e.store.SetRunStatus(runID, RunRunning); err != nil {
		return nil, err
	}
	return e.walk(ctx, g, runID, outputs)
}

// ResumeEvent delivers a payload for a wait node's event and continues the
// run (the HITL analogue).
func (e *Engine) ResumeEvent(ctx context.Context, g *Graph, runID, event string, payload map[string]any) (map[string]map[string]any, error) {
	if err := e.store.PutEvent(runID, event, payload); err != nil {
		return nil, err
	}
	return e.walk(ctx, g, runID, e.loadDone(runID))
}

func (e *Engine) loadDone(runID string) map[string]map[string]any {
	outputs := map[string]map[string]any{}
	states, err := e.store.LoadSteps(runID)
	if err != nil {
		return outputs
	}
	for id, st := range states {
		if st.Status == StepDone {
			outputs[id] = st.Output
		}
	}
	return outputs
}

func (e *Engine) walk(ctx context.Context, g *Graph, runID string, outputs map[string]map[string]any) (map[string]map[string]any, error) {
	for i, n := range g.Flow {
		if err := ctx.Err(); err != nil {
			return outputs, err // crash/abort: leave run status as-is for resume
		}
		var err error
		switch {
		case n.Uses != "":
			err = e.runStep(ctx, runID, n.ID, StepDef{Uses: n.Uses, With: n.With}, outputs, nil)
		case n.Wait != "":
			err = e.runWait(ctx, runID, n, outputs)
		case len(n.Parallel) > 0:
			err = e.runParallel(ctx, g, runID, n.Parallel, outputs)
		case len(n.Branch) > 0:
			err = e.runBranch(ctx, g, runID, n.Branch, outputs)
		case n.Foreach != nil:
			err = e.runForeach(ctx, g, runID, n.Foreach, outputs)
		default:
			err = fmt.Errorf("flow[%d]: empty node", i)
		}
		if err != nil {
			return outputs, err
		}
	}
	if err := e.store.SetRunStatus(runID, RunDone); err != nil {
		return outputs, err
	}
	return outputs, nil
}

// runStep executes one step with write-ahead snapshots:
// running is persisted before the func runs, done+output before the walk
// proceeds. Steps already done (present in outputs) are skipped — that is the
// idempotent-resume property.
func (e *Engine) runStep(ctx context.Context, runID, id string, def StepDef, outputs map[string]map[string]any, item any) error {
	e.mu.Lock()
	_, done := outputs[id]
	e.mu.Unlock()
	if done {
		return nil
	}
	fn, ok := e.funcs[def.Uses]
	if !ok {
		return fmt.Errorf("step %q: no registered func %q", id, def.Uses)
	}
	if err := e.store.SetStep(runID, id, StepRunning, nil); err != nil {
		return err
	}
	e.mu.Lock()
	in, err := resolveWith(def.With, outputs, item)
	e.mu.Unlock()
	if err != nil {
		return e.failStep(runID, id, err)
	}
	out, err := fn(ctx, in)
	if cerr := ctx.Err(); cerr != nil {
		// Crash/abort mid-step: do NOT mark failed — the row stays 'running',
		// exactly as a killed process would leave it, and resume re-executes.
		return cerr
	}
	if err != nil {
		return e.failStep(runID, id, fmt.Errorf("step %q: %w", id, err))
	}
	out = jsonNormalize(out)
	if err := e.store.SetStep(runID, id, StepDone, out); err != nil {
		return err
	}
	e.mu.Lock()
	outputs[id] = out
	e.log = append(e.log, id)
	e.mu.Unlock()
	return nil
}

func (e *Engine) failStep(runID, id string, err error) error {
	_ = e.store.SetStep(runID, id, StepFailed, nil)
	_ = e.store.SetRunStatus(runID, RunFailed)
	return err
}

func (e *Engine) runWait(_ context.Context, runID string, n FlowNode, outputs map[string]map[string]any) error {
	e.mu.Lock()
	_, done := outputs[n.ID]
	e.mu.Unlock()
	if done {
		return nil
	}
	payload, ok, err := e.store.GetEvent(runID, n.Wait)
	if err != nil {
		return err
	}
	if !ok {
		if err := e.store.SetStep(runID, n.ID, StepWaiting, nil); err != nil {
			return err
		}
		if err := e.store.SetRunStatus(runID, RunSuspended); err != nil {
			return err
		}
		return ErrSuspended
	}
	payload = jsonNormalize(payload)
	if err := e.store.SetStep(runID, n.ID, StepDone, payload); err != nil {
		return err
	}
	e.mu.Lock()
	outputs[n.ID] = payload
	e.log = append(e.log, n.ID)
	e.mu.Unlock()
	return nil
}

func (e *Engine) runParallel(ctx context.Context, g *Graph, runID string, ids []string, outputs map[string]map[string]any) error {
	var wg sync.WaitGroup
	errs := make([]error, len(ids))
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = e.runStep(ctx, runID, id, g.Defs[id], outputs, nil)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (e *Engine) runBranch(ctx context.Context, g *Graph, runID string, cases []BranchCase, outputs map[string]map[string]any) error {
	for _, c := range cases {
		e.mu.Lock()
		v, err := resolveValue(c.If.Ref, outputs, nil)
		e.mu.Unlock()
		if err != nil {
			return err
		}
		if fmt.Sprint(v) == c.If.Equals {
			return e.runStep(ctx, runID, c.Then, g.Defs[c.Then], outputs, nil)
		}
	}
	return nil // no arm matched: branch is a no-op
}

func (e *Engine) runForeach(ctx context.Context, g *Graph, runID string, f *Foreach, outputs map[string]map[string]any) error {
	e.mu.Lock()
	itemsV, err := resolveValue(f.Items, outputs, nil)
	e.mu.Unlock()
	if err != nil {
		return err
	}
	items, ok := itemsV.([]any)
	if !ok {
		return fmt.Errorf("foreach items %q resolved to %T, want a list", f.Items, itemsV)
	}
	for i, item := range items {
		id := fmt.Sprintf("%s[%d]", f.Step, i)
		if err := e.runStep(ctx, runID, id, g.Defs[f.Step], outputs, item); err != nil {
			return err
		}
	}
	return nil
}

// jsonNormalize round-trips a map through JSON so in-memory outputs have the
// exact same types (float64, []any, ...) as outputs reloaded from the store —
// a fresh run and a resumed run then produce identical values.
func jsonNormalize(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return m
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return m
	}
	return out
}
