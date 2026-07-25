package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/muthuishere/agentic-nexus/internal/grounding"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/notify"
)

// RunStatus is the lifecycle of a whole workflow run.
type RunStatus string

const (
	RunRunning   RunStatus = "running"
	RunDone      RunStatus = "done"
	RunFailed    RunStatus = "failed"
	RunSuspended RunStatus = "suspended"
)

// StepStatus is the lifecycle of one step. `running` is written BEFORE the step
// executes, which is what makes resume safe: a process killed mid-step leaves
// `running` behind, exactly as a crash would, and resume re-executes it.
type StepStatus string

const (
	StepRunning StepStatus = "running"
	StepDone    StepStatus = "done"
	StepFailed  StepStatus = "failed"
	StepWaiting StepStatus = "waiting"
	StepSkipped StepStatus = "skipped"
)

// StepMeta is everything about a step transition that is not its output.
type StepMeta struct {
	// Input is the RESOLVED input, safe to persist: values that came from
	// ${env.NAME} refs are replaced with a redaction marker so a secret can
	// never land in the durable log.
	Input map[string]any
	// Verdict is the grounding verifier's verdict for this step ("" when the
	// step declares no verify).
	Verdict string
	// Attempt is 1-based; > 1 means a retry policy was exercised.
	Attempt int
	// Err is the failure text when Status is failed.
	Err string
}

// StepState is a step as recorded in the durable log.
type StepState struct {
	Status  StepStatus
	Output  map[string]any
	Verdict string
	Attempt int
	Err     string
}

// Store is the narrow durability contract the engine needs (design D2: a
// write-ahead step log, not a workflow framework). internal/store implements it;
// tests use an in-memory fake.
type Store interface {
	CreateRun(runID, workflow string, input map[string]any) error
	GetRun(runID string) (workflow string, status RunStatus, input map[string]any, err error)
	SetRunStatus(runID string, status RunStatus) error
	SetStep(runID, stepID string, status StepStatus, output map[string]any, meta StepMeta) error
	LoadSteps(runID string) (map[string]StepState, error)
	PutEvent(runID, event string, payload map[string]any) error
	GetEvent(runID, event string) (payload map[string]any, ok bool, err error)
}

// Invoke executes one step kind. The engine never knows how an agent, tool,
// HTTP call, or sub-workflow is actually run — that is injected, which keeps the
// engine testable without a provider, a server, or a network.
type Invoke func(ctx context.Context, kind StepKind, target string, in map[string]any) (map[string]any, error)

// ErrSuspended is returned when a run parks on a wait node. It is not a failure:
// the run is durable and continues on ResumeEvent.
var ErrSuspended = errors.New("run suspended: waiting for event")

// Engine walks a Graph, snapshotting every step transition before proceeding.
// A fresh Engine over the same Store can resume any run.
type Engine struct {
	Store  Store
	Invoke Invoke
	// Getenv is injectable for ${env.NAME} refs (nil ⇒ os.Getenv).
	Getenv func(string) string
	// Notify, when set, is called when a run suspends awaiting an event — the
	// one moment a workflow needs a human and cannot ask for one itself.
	Notify func(notify.Event)
	// Name labels notifications with the workflow; set by the caller that owns
	// the graph. Tenant labels them for multi-tenant hubs.
	Tenant string

	mu  sync.Mutex
	log []string
}

// NewEngine builds an engine over a store and a step invoker.
func NewEngine(store Store, invoke Invoke) *Engine {
	return &Engine{Store: store, Invoke: invoke}
}

// ExecutionLog returns the step ids completed by THIS engine instance, in
// completion order — the property resume tests assert on.
func (e *Engine) ExecutionLog() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.log...)
}

// Start creates a run and walks the graph from the beginning.
func (e *Engine) Start(ctx context.Context, g *Graph, runID string, input map[string]any) (map[string]map[string]any, error) {
	if err := e.Store.CreateRun(runID, g.Name, input); err != nil {
		return nil, err
	}
	return e.walk(ctx, g, runID, input, map[string]map[string]any{})
}

// Resume reloads a run's snapshots and continues it: completed steps are skipped
// and their stored outputs reused; everything else executes.
func (e *Engine) Resume(ctx context.Context, g *Graph, runID string) (map[string]map[string]any, error) {
	name, _, input, err := e.Store.GetRun(runID)
	if err != nil {
		return nil, fmt.Errorf("load run %s: %w", runID, err)
	}
	if name != g.Name {
		return nil, fmt.Errorf("run %s belongs to workflow %q, not %q", runID, name, g.Name)
	}
	outputs, err := e.doneOutputs(runID)
	if err != nil {
		return nil, err
	}
	if err := e.Store.SetRunStatus(runID, RunRunning); err != nil {
		return nil, err
	}
	return e.walk(ctx, g, runID, input, outputs)
}

// ResumeEvent delivers a wait node's event payload and continues the run — the
// one rail HITL approvals and inbound webhooks both ride.
func (e *Engine) ResumeEvent(ctx context.Context, g *Graph, runID, event string, payload map[string]any) (map[string]map[string]any, error) {
	name, _, input, err := e.Store.GetRun(runID)
	if err != nil {
		return nil, fmt.Errorf("load run %s: %w", runID, err)
	}
	if name != g.Name {
		return nil, fmt.Errorf("run %s belongs to workflow %q, not %q", runID, name, g.Name)
	}
	if err := e.Store.PutEvent(runID, event, payload); err != nil {
		return nil, err
	}
	outputs, err := e.doneOutputs(runID)
	if err != nil {
		return nil, err
	}
	return e.walk(ctx, g, runID, input, outputs)
}

func (e *Engine) doneOutputs(runID string) (map[string]map[string]any, error) {
	states, err := e.Store.LoadSteps(runID)
	if err != nil {
		return nil, err
	}
	outputs := map[string]map[string]any{}
	for id, st := range states {
		if st.Status == StepDone {
			outputs[id] = st.Output
		}
	}
	return outputs, nil
}

func (e *Engine) walk(ctx context.Context, g *Graph, runID string, input map[string]any, outputs map[string]map[string]any) (map[string]map[string]any, error) {
	for i, n := range g.Flow {
		if err := ctx.Err(); err != nil {
			// Crash/abort: leave the run status alone so resume can pick it up.
			return outputs, err
		}
		var err error
		switch {
		case n.Uses != "":
			err = e.runStep(ctx, runID, n.ID, n.Step(), input, outputs, nil, false)
		case n.Wait != "":
			err = e.runWait(runID, g.Name, n, outputs)
		case len(n.Parallel) > 0:
			err = e.runParallel(ctx, g, runID, n.Parallel, input, outputs)
		case len(n.Branch) > 0:
			err = e.runBranch(ctx, g, runID, n.Branch, input, outputs)
		case n.Foreach != nil:
			err = e.runForeach(ctx, g, runID, n.Foreach, input, outputs)
		default:
			err = fmt.Errorf("flow[%d]: empty node", i)
		}
		if err != nil {
			return outputs, err
		}
	}
	if err := e.Store.SetRunStatus(runID, RunDone); err != nil {
		return outputs, err
	}
	return outputs, nil
}

// scopeFor builds a ref scope over the current run state.
func (e *Engine) scopeFor(input map[string]any, outputs map[string]map[string]any, item any, hasItem bool) *Scope {
	return &Scope{Outputs: outputs, Input: input, Item: item, HasItem: hasItem, Getenv: e.Getenv}
}

// runStep executes one step with write-ahead snapshots and its failure policy.
// A step already present in outputs is skipped — that is the idempotent-resume
// property that makes crash recovery cheap.
func (e *Engine) runStep(ctx context.Context, runID, id string, def StepDef, input map[string]any, outputs map[string]map[string]any, item any, hasItem bool) error {
	e.mu.Lock()
	_, done := outputs[id]
	e.mu.Unlock()
	if done {
		return nil
	}

	kind, target := def.Kind()
	attempts := 1
	if def.OnError == PolicyRetry {
		attempts = def.Retries
	}

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := e.Store.SetStep(runID, id, StepRunning, nil, StepMeta{Attempt: attempt}); err != nil {
			return err
		}

		e.mu.Lock()
		scope := e.scopeFor(input, outputs, item, hasItem)
		in, err := scope.ResolveWith(def.With)
		e.mu.Unlock()
		if err != nil {
			// A bad reference is a definition error: retrying cannot fix it.
			return e.failStep(runID, id, attempt, nil, fmt.Errorf("step %q: %w", id, err), PolicyFail)
		}
		secrets := envSecrets(scope)
		persistIn := redactValue(in, secrets).(map[string]any)

		out, err := e.Invoke(ctx, kind, target, in)
		if cerr := ctx.Err(); cerr != nil {
			// Killed mid-step: the row stays `running` and resume re-executes it.
			return cerr
		}
		if err != nil {
			lastErr = fmt.Errorf("step %q: %w", id, err)
			if attempt < attempts {
				continue
			}
			return e.failStep(runID, id, attempt, persistIn, lastErr, def.OnError)
		}

		out = jsonNormalize(out)
		verdict, out := e.verifyStep(def.Verify, out)
		if verdict == "refused" {
			return e.failStep(runID, id, attempt, persistIn, fmt.Errorf("step %q refused: answer had no supporting evidence", id), def.OnError)
		}
		// The snapshot is persisted redacted: a step that echoes its input (an
		// HTTP call returning its own headers, say) must not turn the durable log
		// into a credential store. Consequence, by design: an env-sourced value
		// does not survive a resume — a step that needs it re-references
		// ${env.NAME}, which resolves again from the environment.
		snapshot := redactValue(out, secrets).(map[string]any)
		if err := e.Store.SetStep(runID, id, StepDone, snapshot, StepMeta{Input: persistIn, Verdict: verdict, Attempt: attempt}); err != nil {
			return err
		}
		e.mu.Lock()
		outputs[id] = out
		e.log = append(e.log, id)
		e.mu.Unlock()
		return nil
	}
	return lastErr
}

// verifyStep applies the deterministic grounding gate to a step's textual
// output, reusing the M0 verifier — the same gate agents get, at step
// granularity. Steps with no answer text are not verifiable and record "off".
func (e *Engine) verifyStep(mode manifest.VerifyMode, out map[string]any) (string, map[string]any) {
	if mode == "" || mode == manifest.VerifyOff {
		return "", out
	}
	answer, ok := out["answer"].(string)
	if !ok || answer == "" {
		return "off", out
	}
	gated := grounding.Gate(mode, answer, evidenceOf(out))
	out["answer"] = gated.Answer
	return gated.Verdict, out
}

// evidenceOf pulls passage texts out of a step output's `sources` field.
func evidenceOf(out map[string]any) []string {
	raw, ok := out["sources"].([]any)
	if !ok {
		return nil
	}
	var evidence []string
	for _, s := range raw {
		switch t := s.(type) {
		case string:
			evidence = append(evidence, t)
		case map[string]any:
			if text, ok := t["text"].(string); ok {
				evidence = append(evidence, text)
			}
		}
	}
	return evidence
}

// failStep records the failure and decides whether the run continues.
func (e *Engine) failStep(runID, id string, attempt int, in map[string]any, err error, policy FailurePolicy) error {
	_ = e.Store.SetStep(runID, id, StepFailed, nil, StepMeta{Input: in, Attempt: attempt, Err: err.Error()})
	if policy == PolicyContinue {
		return nil
	}
	_ = e.Store.SetRunStatus(runID, RunFailed)
	return err
}

func (e *Engine) runWait(runID, workflowName string, n FlowNode, outputs map[string]map[string]any) error {
	e.mu.Lock()
	_, done := outputs[n.ID]
	e.mu.Unlock()
	if done {
		return nil
	}
	payload, ok, err := e.Store.GetEvent(runID, n.Wait)
	if err != nil {
		return err
	}
	if !ok {
		if err := e.Store.SetStep(runID, n.ID, StepWaiting, nil, StepMeta{}); err != nil {
			return err
		}
		if err := e.Store.SetRunStatus(runID, RunSuspended); err != nil {
			return err
		}
		if e.Notify != nil {
			// n.Wait is exactly the event name ResumeEvent expects, so the
			// notification tells a human how to unblock the run.
			e.Notify(notify.WorkflowAwaitingApproval(workflowName, runID, n.ID, n.Wait, e.Tenant))
		}
		return ErrSuspended
	}
	payload = jsonNormalize(payload)
	if err := e.Store.SetStep(runID, n.ID, StepDone, payload, StepMeta{}); err != nil {
		return err
	}
	e.mu.Lock()
	outputs[n.ID] = payload
	e.log = append(e.log, n.ID)
	e.mu.Unlock()
	return nil
}

func (e *Engine) runParallel(ctx context.Context, g *Graph, runID string, ids []string, input map[string]any, outputs map[string]map[string]any) error {
	var wg sync.WaitGroup
	errs := make([]error, len(ids))
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			errs[i] = e.runStep(ctx, runID, id, g.Defs[id], input, outputs, nil, false)
		}(i, id)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (e *Engine) runBranch(ctx context.Context, g *Graph, runID string, cases []BranchCase, input map[string]any, outputs map[string]map[string]any) error {
	for i, c := range cases {
		e.mu.Lock()
		v, err := e.scopeFor(input, outputs, nil, false).ResolveRef(c.If.Ref)
		e.mu.Unlock()
		if err != nil {
			return err
		}
		if fmt.Sprint(v) == c.If.Equals {
			// Arms not taken are recorded, so the log shows what did NOT run.
			for j, other := range cases {
				if j != i {
					_ = e.Store.SetStep(runID, other.Then, StepSkipped, nil, StepMeta{})
				}
			}
			return e.runStep(ctx, runID, c.Then, g.Defs[c.Then], input, outputs, nil, false)
		}
	}
	for _, c := range cases {
		_ = e.Store.SetStep(runID, c.Then, StepSkipped, nil, StepMeta{})
	}
	return nil // no arm matched: the branch is a no-op
}

func (e *Engine) runForeach(ctx context.Context, g *Graph, runID string, f *Foreach, input map[string]any, outputs map[string]map[string]any) error {
	e.mu.Lock()
	itemsV, err := e.scopeFor(input, outputs, nil, false).ResolveRef(f.Items)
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
		if err := e.runStep(ctx, runID, id, g.Defs[f.Step], input, outputs, item, true); err != nil {
			return err
		}
	}
	return nil
}

// envSecrets collects the VALUES this step resolved out of the environment, so
// they can be scrubbed from everything the engine persists. The durable step log
// is for humans and for resume — never a place a credential can come to rest.
func envSecrets(scope *Scope) map[string]bool {
	if !scope.Redacted() {
		return nil
	}
	values := map[string]bool{}
	for _, name := range scope.EnvUsed {
		if v, _ := scope.getenv(name); v != "" {
			values[v] = true
		}
	}
	return values
}

func redactValue(v any, secrets map[string]bool) any {
	if len(secrets) == 0 {
		return v
	}
	switch t := v.(type) {
	case string:
		for secret := range secrets {
			if secret != "" && strings.Contains(t, secret) {
				return "[redacted: env]"
			}
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, mv := range t {
			out[k] = redactValue(mv, secrets)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, lv := range t {
			out[i] = redactValue(lv, secrets)
		}
		return out
	default:
		return v
	}
}

// jsonNormalize round-trips a map through JSON so in-memory outputs have the
// same types (float64, []any, …) as outputs reloaded from the store — a fresh
// run and a resumed run then produce identical values.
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
