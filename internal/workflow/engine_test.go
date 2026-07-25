package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/notify"
)

// memStore is the in-memory stand-in for internal/store's durable
// implementation. It is deliberately dumb: the durability guarantees under test
// come from the ENGINE's write ordering, not from the store.
type memStore struct {
	mu     sync.Mutex
	runs   map[string]*memRun
	writes []string // "stepID:status", in write order — proves write-ahead
}

type memRun struct {
	workflow string
	status   RunStatus
	input    map[string]any
	steps    map[string]StepState
	inputs   map[string]map[string]any
	events   map[string]map[string]any
}

func newMemStore() *memStore { return &memStore{runs: map[string]*memRun{}} }

func (m *memStore) CreateRun(runID, workflow string, input map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs[runID] = &memRun{
		workflow: workflow, status: RunRunning, input: input,
		steps: map[string]StepState{}, inputs: map[string]map[string]any{},
		events: map[string]map[string]any{},
	}
	return nil
}

func (m *memStore) GetRun(runID string) (string, RunStatus, map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return "", "", nil, fmt.Errorf("no such run %q", runID)
	}
	return r.workflow, r.status, r.input, nil
}

func (m *memStore) SetRunStatus(runID string, status RunStatus) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return fmt.Errorf("no such run %q", runID)
	}
	r.status = status
	return nil
}

func (m *memStore) SetStep(runID, stepID string, status StepStatus, output map[string]any, meta StepMeta) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return fmt.Errorf("no such run %q", runID)
	}
	r.steps[stepID] = StepState{Status: status, Output: output, Verdict: meta.Verdict, Attempt: meta.Attempt, Err: meta.Err}
	r.inputs[stepID] = meta.Input
	m.writes = append(m.writes, stepID+":"+string(status))
	return nil
}

func (m *memStore) LoadSteps(runID string) (map[string]StepState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return nil, fmt.Errorf("no such run %q", runID)
	}
	out := make(map[string]StepState, len(r.steps))
	for k, v := range r.steps {
		out[k] = v
	}
	return out, nil
}

func (m *memStore) PutEvent(runID, event string, payload map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return fmt.Errorf("no such run %q", runID)
	}
	r.events[event] = payload
	return nil
}

func (m *memStore) GetEvent(runID, event string) (map[string]any, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return nil, false, fmt.Errorf("no such run %q", runID)
	}
	p, ok := r.events[event]
	return p, ok, nil
}

func (m *memStore) step(runID, id string) StepState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runs[runID].steps[id]
}

func (m *memStore) status(runID string) RunStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runs[runID].status
}

func (m *memStore) writeOrder() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.writes...)
}

// recordingInvoker returns an Invoke that echoes its input and records calls.
type recorder struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]int // target → how many times to fail before succeeding
	out   map[string]map[string]any
}

func newRecorder() *recorder {
	return &recorder{fail: map[string]int{}, out: map[string]map[string]any{}}
}

func (r *recorder) invoke(ctx context.Context, kind StepKind, target string, in map[string]any) (map[string]any, error) {
	r.mu.Lock()
	r.calls = append(r.calls, string(kind)+":"+target)
	remaining := r.fail[target]
	if remaining > 0 {
		r.fail[target] = remaining - 1
	}
	out := r.out[target]
	r.mu.Unlock()

	if remaining > 0 {
		return nil, fmt.Errorf("upstream unavailable")
	}
	if out != nil {
		return out, nil
	}
	echo := map[string]any{"kind": string(kind), "target": target}
	for k, v := range in {
		echo[k] = v
	}
	return echo, nil
}

func (r *recorder) callCount(target string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.HasSuffix(c, ":"+target) {
			n++
		}
	}
	return n
}

func compile(t *testing.T, src string) *Graph {
	t.Helper()
	g, err := CompileYAML([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// ---- 2.4 execution + write-ahead ----

func TestEngineRunsSequentialStepsWriteAhead(t *testing.T) {
	g := compile(t, `
name: seq
flow:
  - {id: one, uses: "tool:alpha", with: {x: 1}}
  - {id: two, uses: "tool:beta", with: {from: "${steps.one.output.x}"}}
`)
	st, rec := newMemStore(), newRecorder()
	e := NewEngine(st, rec.invoke)

	out, err := e.Start(context.Background(), g, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out["two"]["from"] != float64(1) {
		t.Fatalf("step two did not receive step one's output: %#v", out["two"])
	}
	if st.status("run-1") != RunDone {
		t.Fatalf("run status = %s", st.status("run-1"))
	}
	// Every step is written running BEFORE done — the resume guarantee.
	want := []string{"one:running", "one:done", "two:running", "two:done"}
	if got := st.writeOrder(); !reflect.DeepEqual(got, want) {
		t.Fatalf("write order = %v, want %v", got, want)
	}
	if got := e.ExecutionLog(); !reflect.DeepEqual(got, []string{"one", "two"}) {
		t.Fatalf("execution log = %v", got)
	}
}

func TestEngineParallelBranchForeach(t *testing.T) {
	g := compile(t, `
name: shapes
defs:
  a: {uses: "tool:a"}
  b: {uses: "tool:b"}
  proc: {uses: "tool:proc", with: {item: "${item}"}}
flow:
  - {id: seed, uses: "tool:seed"}
  - {parallel: [a, b]}
  - {branch: [{if: {ref: "steps.seed.output.kind", equals: big}, then: a}, {if: {ref: "steps.seed.output.kind", equals: small}, then: b}]}
  - {foreach: {items: "steps.seed.output.items", step: proc}}
`)
	st, rec := newMemStore(), newRecorder()
	rec.out["seed"] = map[string]any{"kind": "small", "items": []any{"x", "y", "z"}}
	e := NewEngine(st, rec.invoke)

	if _, err := e.Start(context.Background(), g, "run-2", nil); err != nil {
		t.Fatal(err)
	}
	// parallel ran both defs exactly once each; the branch matched `small` → b,
	// which is already done from the parallel node, so it is not re-run.
	if rec.callCount("a") != 1 || rec.callCount("b") != 1 {
		t.Fatalf("parallel/branch call counts: a=%d b=%d", rec.callCount("a"), rec.callCount("b"))
	}
	if rec.callCount("proc") != 3 {
		t.Fatalf("foreach ran %d times, want 3", rec.callCount("proc"))
	}
	for i, want := range []string{"x", "y", "z"} {
		id := fmt.Sprintf("proc[%d]", i)
		got := st.step("run-2", id)
		if got.Status != StepDone || got.Output["item"] != want {
			t.Fatalf("%s = %+v", id, got)
		}
	}
}

func TestBranchRecordsUntakenArmsAsSkipped(t *testing.T) {
	g := compile(t, `
name: br
defs:
  yes_arm: {uses: "tool:yes"}
  no_arm: {uses: "tool:no"}
flow:
  - {id: seed, uses: "tool:seed"}
  - {branch: [{if: {ref: "steps.seed.output.kind", equals: bug}, then: yes_arm}, {if: {ref: "steps.seed.output.kind", equals: other}, then: no_arm}]}
`)
	st, rec := newMemStore(), newRecorder()
	rec.out["seed"] = map[string]any{"kind": "bug"}
	if _, err := NewEngine(st, rec.invoke).Start(context.Background(), g, "run-3", nil); err != nil {
		t.Fatal(err)
	}
	if got := st.step("run-3", "yes_arm").Status; got != StepDone {
		t.Fatalf("taken arm = %s", got)
	}
	if got := st.step("run-3", "no_arm").Status; got != StepSkipped {
		t.Fatalf("untaken arm = %s, want skipped", got)
	}
	if rec.callCount("no") != 0 {
		t.Fatal("untaken arm must not execute")
	}
}

// ---- 2.5 crash-resume ----

func TestResumeSkipsCompletedSteps(t *testing.T) {
	g := compile(t, `
name: resumable
flow:
  - {id: one, uses: "tool:alpha"}
  - {id: two, uses: "tool:beta"}
  - {id: three, uses: "tool:gamma"}
`)
	st := newMemStore()
	rec := newRecorder()

	// First engine: cancel the context once step one is done, mid-run.
	ctx, cancel := context.WithCancel(context.Background())
	first := &Engine{Store: st, Invoke: func(c context.Context, kind StepKind, target string, in map[string]any) (map[string]any, error) {
		out, err := rec.invoke(c, kind, target, in)
		if target == "beta" {
			cancel() // the crash: process dies while step two is in flight
		}
		return out, err
	}}
	if _, err := first.Start(ctx, g, "run-4", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if got := st.step("run-4", "one").Status; got != StepDone {
		t.Fatalf("completed step must be durable: %s", got)
	}
	// The interrupted step stays `running`, exactly as a killed process leaves
	// it — that row is what tells resume to re-enter it.
	if got := st.step("run-4", "two").Status; got != StepRunning {
		t.Fatalf("interrupted step = %s, want running", got)
	}

	// Second engine over the same store resumes.
	second := NewEngine(st, rec.invoke)
	if _, err := second.Resume(context.Background(), g, "run-4"); err != nil {
		t.Fatal(err)
	}
	if got := second.ExecutionLog(); !reflect.DeepEqual(got, []string{"two", "three"}) {
		t.Fatalf("resume re-executed work: %v", got)
	}
	if rec.callCount("alpha") != 1 {
		t.Fatalf("completed step ran %d times, want 1", rec.callCount("alpha"))
	}
	// Step semantics are at-least-once: the step that was in flight when the
	// process died runs again. Steps must therefore be idempotent, and the spec
	// says so rather than pretending otherwise.
	if rec.callCount("beta") != 2 {
		t.Fatalf("interrupted step ran %d times, want 2 (at-least-once)", rec.callCount("beta"))
	}
	if st.status("run-4") != RunDone {
		t.Fatalf("resumed run status = %s", st.status("run-4"))
	}
}

func TestResumeRejectsAWrongWorkflow(t *testing.T) {
	st, rec := newMemStore(), newRecorder()
	g := compile(t, "name: a\nflow:\n  - {id: s, uses: \"tool:x\"}\n")
	other := compile(t, "name: b\nflow:\n  - {id: s, uses: \"tool:x\"}\n")
	e := NewEngine(st, rec.invoke)
	if _, err := e.Start(context.Background(), g, "run-5", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Resume(context.Background(), other, "run-5"); err == nil {
		t.Fatal("resuming a run under a different workflow must fail")
	}
	if _, err := e.Resume(context.Background(), g, "no-such-run"); err == nil {
		t.Fatal("resuming an unknown run must fail")
	}
}

// ---- 2.6 suspend / resume by event ----

func TestWaitSuspendsAndResumesWithEvent(t *testing.T) {
	g := compile(t, `
name: hitl
flow:
  - {id: draft, uses: "tool:draft"}
  - {id: gate, wait: approval}
  - {id: publish, uses: "tool:publish", with: {approved_by: "${steps.gate.output.by}"}}
`)
	st, rec := newMemStore(), newRecorder()
	e := NewEngine(st, rec.invoke)

	if _, err := e.Start(context.Background(), g, "run-6", nil); !errors.Is(err, ErrSuspended) {
		t.Fatalf("want ErrSuspended, got %v", err)
	}
	if st.status("run-6") != RunSuspended || st.step("run-6", "gate").Status != StepWaiting {
		t.Fatalf("suspension not durable: %s / %+v", st.status("run-6"), st.step("run-6", "gate"))
	}
	if rec.callCount("publish") != 0 {
		t.Fatal("steps after the gate must not run while suspended")
	}

	out, err := e.ResumeEvent(context.Background(), g, "run-6", "approval", map[string]any{"by": "muthu"})
	if err != nil {
		t.Fatal(err)
	}
	if out["publish"]["approved_by"] != "muthu" {
		t.Fatalf("event payload did not reach the next step: %#v", out["publish"])
	}
	if st.status("run-6") != RunDone {
		t.Fatalf("resumed run status = %s", st.status("run-6"))
	}
	if rec.callCount("draft") != 1 {
		t.Fatalf("pre-gate step re-ran %d times", rec.callCount("draft"))
	}
}

// ---- 2.7 failure policies + step kinds ----

func TestFailurePolicies(t *testing.T) {
	tests := []struct {
		name       string
		src        string
		failTimes  int
		wantErr    bool
		wantCalls  int
		wantStatus RunStatus
		wantNext   int // times the following step ran
	}{
		{
			name:       "default fails the run",
			src:        `{id: flaky, uses: "tool:flaky"}`,
			failTimes:  1,
			wantErr:    true,
			wantCalls:  1,
			wantStatus: RunFailed,
			wantNext:   0,
		},
		{
			name:       "continue records the failure and proceeds",
			src:        `{id: flaky, uses: "tool:flaky", on_error: continue}`,
			failTimes:  1,
			wantErr:    false,
			wantCalls:  1,
			wantStatus: RunDone,
			wantNext:   1,
		},
		{
			name:       "retry succeeds on the second attempt",
			src:        `{id: flaky, uses: "tool:flaky", on_error: retry, retries: 3}`,
			failTimes:  1,
			wantErr:    false,
			wantCalls:  2,
			wantStatus: RunDone,
			wantNext:   1,
		},
		{
			name:       "retry exhausted fails the run",
			src:        `{id: flaky, uses: "tool:flaky", on_error: retry, retries: 2}`,
			failTimes:  5,
			wantErr:    true,
			wantCalls:  2,
			wantStatus: RunFailed,
			wantNext:   0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := compile(t, "name: pol\nflow:\n  - "+tc.src+"\n  - {id: after, uses: \"tool:after\"}\n")
			st, rec := newMemStore(), newRecorder()
			rec.fail["flaky"] = tc.failTimes
			_, err := NewEngine(st, rec.invoke).Start(context.Background(), g, "r", nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got := rec.callCount("flaky"); got != tc.wantCalls {
				t.Fatalf("flaky called %d times, want %d", got, tc.wantCalls)
			}
			if got := rec.callCount("after"); got != tc.wantNext {
				t.Fatalf("following step ran %d times, want %d", got, tc.wantNext)
			}
			if got := st.status("r"); got != tc.wantStatus {
				t.Fatalf("run status = %s, want %s", got, tc.wantStatus)
			}
		})
	}
}

func TestStepKindsReachTheInvoker(t *testing.T) {
	g := compile(t, `
name: kinds
flow:
  - {id: a, uses: "agent:support"}
  - {id: t, uses: "tool:cron_list"}
  - {id: h, uses: http, with: {url: "https://example.invalid"}}
  - {id: w, uses: "workflow:other"}
`)
	st, rec := newMemStore(), newRecorder()
	if _, err := NewEngine(st, rec.invoke).Start(context.Background(), g, "run-7", nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"agent:support", "tool:cron_list", "http:", "workflow:other"}
	if !reflect.DeepEqual(rec.calls, want) {
		t.Fatalf("invoker saw %v, want %v", rec.calls, want)
	}
}

func TestUnresolvableRefFailsTheStepWithoutRetrying(t *testing.T) {
	g := compile(t, `
name: badref
flow:
  - {id: s, uses: "tool:x", with: {v: "${steps.nope.output.x}"}, on_error: retry, retries: 3}
`)
	st, rec := newMemStore(), newRecorder()
	_, err := NewEngine(st, rec.invoke).Start(context.Background(), g, "run-8", nil)
	if err == nil || !strings.Contains(err.Error(), "has no recorded output") {
		t.Fatalf("err = %v", err)
	}
	if rec.callCount("x") != 0 {
		t.Fatal("a definition error must not call the step at all")
	}
	if st.status("run-8") != RunFailed {
		t.Fatalf("run status = %s", st.status("run-8"))
	}
}

// ---- 2.8 per-step verification ----

func TestPerStepVerifyPersistsVerdict(t *testing.T) {
	tests := []struct {
		name        string
		mode        string
		answer      string
		wantVerdict string
		wantErr     bool
	}{
		{
			name:        "supported",
			mode:        "annotate",
			answer:      "Reset your password in Settings.",
			wantVerdict: "supported",
		},
		{
			name:        "unsupported is annotated, run continues",
			mode:        "annotate",
			answer:      "Reset your password in Settings. Unicorns approve every refund automatically.",
			wantVerdict: "unsupported",
		},
		{
			name:        "irrelevant answer records no-evidence",
			mode:        "annotate",
			answer:      "Completely unrelated invention about quarterly tooling.",
			wantVerdict: "no-evidence",
		},
		{
			name:        "no verify key means no verdict",
			mode:        "",
			answer:      "Whatever the model said.",
			wantVerdict: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			verify := ""
			if tc.mode != "" {
				verify = ", verify: " + tc.mode
			}
			g := compile(t, "name: ver\nflow:\n  - {id: ask, uses: \"agent:support\""+verify+"}\n")
			st, rec := newMemStore(), newRecorder()
			rec.out["support"] = map[string]any{
				"answer":  tc.answer,
				"sources": []any{map[string]any{"text": "Reset your password in Settings."}},
			}
			_, err := NewEngine(st, rec.invoke).Start(context.Background(), g, "run-9", nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if got := st.step("run-9", "ask").Verdict; got != tc.wantVerdict {
				t.Fatalf("verdict = %q, want %q", got, tc.wantVerdict)
			}
		})
	}
}

func TestVerifyRefuseFailsTheStep(t *testing.T) {
	g := compile(t, "name: ver\nflow:\n  - {id: ask, uses: \"agent:support\", verify: refuse}\n")
	st, rec := newMemStore(), newRecorder()
	rec.out["support"] = map[string]any{"answer": "Completely unrelated invention.", "sources": []any{}}
	_, err := NewEngine(st, rec.invoke).Start(context.Background(), g, "run-10", nil)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("refuse mode should fail the step, got %v", err)
	}
	if st.status("run-10") != RunFailed {
		t.Fatalf("run status = %s", st.status("run-10"))
	}
}

func TestVerifyOffOnNonTextualOutput(t *testing.T) {
	g := compile(t, "name: ver\nflow:\n  - {id: h, uses: http, verify: annotate}\n")
	st, rec := newMemStore(), newRecorder()
	// The http step echoes its input: no "answer" field, so nothing to verify.
	if _, err := NewEngine(st, rec.invoke).Start(context.Background(), g, "run-11", nil); err != nil {
		t.Fatal(err)
	}
	if got := st.step("run-11", "h").Verdict; got != "off" {
		t.Fatalf("a step with no answer text should record verdict off, got %q", got)
	}
}

// TestEnvValuesAreRedactedInTheDurableLog is the secret-safety guarantee: an
// env-sourced input may reach the step, but must never be persisted.
func TestEnvValuesAreRedactedInTheDurableLog(t *testing.T) {
	g := compile(t, `
name: sec
flow:
  - {id: call, uses: http, with: {auth: "Bearer ${env.NEXUS_TEST_FAKE_TOKEN}", url: "https://example.invalid"}}
`)
	st, rec := newMemStore(), newRecorder()
	const fake = "not-a-real-token-value"
	e := &Engine{Store: st, Invoke: rec.invoke, Getenv: func(name string) string {
		if name == "NEXUS_TEST_FAKE_TOKEN" {
			return fake
		}
		return ""
	}}
	if _, err := e.Start(context.Background(), g, "run-12", nil); err != nil {
		t.Fatal(err)
	}
	// The step itself received the real value...
	if rec.callCount("") != 1 {
		t.Fatalf("http step did not run: %v", rec.calls)
	}
	// ...but nothing persisted contains it.
	st.mu.Lock()
	persisted := fmt.Sprintf("%#v %#v", st.runs["run-12"].steps["call"], st.runs["run-12"].inputs["call"])
	st.mu.Unlock()
	if strings.Contains(persisted, fake) {
		t.Fatalf("env value leaked into the durable step log: %s", persisted)
	}
	if !strings.Contains(persisted, "[redacted: env]") {
		t.Fatalf("expected a redaction marker in the snapshot: %s", persisted)
	}
}

func TestVerifyModeConstantsMatchTheManifest(t *testing.T) {
	// The engine reuses the agent-level verify vocabulary; a drift here would
	// mean two different meanings of "annotate" in one product.
	for _, m := range []manifest.VerifyMode{manifest.VerifyOff, manifest.VerifyAnnotate, manifest.VerifyRefuse} {
		if err := validVerify(m); err != nil {
			t.Fatalf("manifest mode %q rejected by the workflow validator: %v", m, err)
		}
	}
}

// TestSuspensionNotifiesWithWhatIsNeededToResume: a workflow that parks on a
// human cannot ask for one itself, so the notification has to carry everything
// needed to unblock it — the run id and the exact event name ResumeEvent wants.
func TestSuspensionNotifiesWithWhatIsNeededToResume(t *testing.T) {
	g := compile(t, `
name: hitl
flow:
  - {id: draft, uses: "tool:draft"}
  - {id: gate, wait: approval}
`)
	st, rec := newMemStore(), newRecorder()
	var events []notify.Event
	e := &Engine{Store: st, Invoke: rec.invoke, Tenant: "acme",
		Notify: func(ev notify.Event) { events = append(events, ev) }}

	if _, err := e.Start(context.Background(), g, "run-n1", nil); !errors.Is(err, ErrSuspended) {
		t.Fatalf("want ErrSuspended, got %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("want one notification, got %d: %+v", len(events), events)
	}
	got := events[0]
	if got.Kind != notify.KindWorkflowAwaitingApproval || got.RunID != "run-n1" ||
		got.Workflow != "hitl" || got.Step != "gate" || got.ResumeEvent != "approval" || got.Tenant != "acme" {
		t.Fatalf("notification = %+v", got)
	}

	// Resuming must not notify again — a delivered approval is not a new request.
	events = nil
	if _, err := e.ResumeEvent(context.Background(), g, "run-n1", "approval", map[string]any{"by": "x"}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("resume should not re-notify: %+v", events)
	}
}

func TestNoNotifierIsNotAPanic(t *testing.T) {
	g := compile(t, "name: hitl\nflow:\n  - {id: gate, wait: approval}\n")
	st, rec := newMemStore(), newRecorder()
	if _, err := NewEngine(st, rec.invoke).Start(context.Background(), g, "run-n2", nil); !errors.Is(err, ErrSuspended) {
		t.Fatalf("err = %v", err)
	}
}
