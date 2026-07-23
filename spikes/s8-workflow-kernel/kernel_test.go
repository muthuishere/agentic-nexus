package kernel

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// ---------- shared test fixtures ----------

// counter counts step-func invocations, keyed by func name.
type counter struct {
	mu sync.Mutex
	n  map[string]int
}

func newCounter() *counter { return &counter{n: map[string]int{}} }

func (c *counter) bump(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n[name]++
}

func (c *counter) get(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[name]
}

// testFuncs is a registry exercising every ref/output shape the spike needs.
func testFuncs(c *counter) Funcs {
	return Funcs{
		"fetch": func(_ context.Context, in map[string]any) (map[string]any, error) {
			c.bump("fetch")
			return map[string]any{
				"body":  "hello world",
				"items": []any{"alpha", "beta"},
				"url":   in["url"],
			}, nil
		},
		"classify": func(_ context.Context, in map[string]any) (map[string]any, error) {
			c.bump("classify")
			text, _ := in["text"].(string)
			kind := "small"
			if len(text) > 5 {
				kind = "big"
			}
			return map[string]any{"kind": kind}, nil
		},
		"upper": func(_ context.Context, in map[string]any) (map[string]any, error) {
			c.bump("upper")
			return map[string]any{"text": strings.ToUpper(in["text"].(string))}, nil
		},
		"count": func(_ context.Context, in map[string]any) (map[string]any, error) {
			c.bump("count")
			return map[string]any{"n": len(in["text"].(string))}, nil
		},
		"notify": func(_ context.Context, in map[string]any) (map[string]any, error) {
			c.bump("notify")
			return map[string]any{"sent": in["msg"]}, nil
		},
		"proc": func(_ context.Context, in map[string]any) (map[string]any, error) {
			c.bump("proc")
			return map[string]any{"v": fmt.Sprint(in["v"]) + "!"}, nil
		},
		"finalize": func(_ context.Context, in map[string]any) (map[string]any, error) {
			c.bump("finalize")
			return map[string]any{"summary": fmt.Sprintf("%v/%v", in["n"], in["kind"])}, nil
		},
	}
}

const fullYAML = `
name: review
defs:
  upper:
    uses: upper
    with:
      text: ${steps.fetch.output.body}
  count:
    uses: count
    with:
      text: ${steps.fetch.output.body}
  notify:
    uses: notify
    with:
      msg: big one
  proc:
    uses: proc
    with:
      v: ${item}
flow:
  - id: fetch
    uses: fetch
    with:
      url: https://example.test/doc
  - id: classify
    uses: classify
    with:
      text: ${steps.fetch.output.body}
  - parallel: [upper, count]
  - branch:
      - if:
          ref: ${steps.classify.output.kind}
          equals: big
        then: notify
  - foreach:
      items: ${steps.fetch.output.items}
      step: proc
  - id: final
    uses: finalize
    with:
      n: ${steps.count.output.n}
      kind: ${steps.classify.output.kind}
`

func openTestStore(t *testing.T, name string) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), name+".db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// ---------- compiler ----------

func TestCompileYAML(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{name: "full workflow compiles", yaml: fullYAML},
		{
			name:    "missing name",
			yaml:    "flow:\n  - id: a\n    uses: f\n",
			wantErr: "name is required",
		},
		{
			name:    "empty flow",
			yaml:    "name: x\n",
			wantErr: "has no flow",
		},
		{
			name:    "step without id",
			yaml:    "name: x\nflow:\n  - uses: f\n",
			wantErr: "needs an id",
		},
		{
			name:    "duplicate step id",
			yaml:    "name: x\nflow:\n  - id: a\n    uses: f\n  - id: a\n    uses: f\n",
			wantErr: "duplicate step id",
		},
		{
			name:    "parallel references undefined step",
			yaml:    "name: x\nflow:\n  - parallel: [ghost]\n",
			wantErr: `undefined step "ghost"`,
		},
		{
			name:    "branch references undefined step",
			yaml:    "name: x\nflow:\n  - branch:\n      - if: {ref: r, equals: v}\n        then: ghost\n",
			wantErr: `undefined step "ghost"`,
		},
		{
			name:    "foreach references undefined step",
			yaml:    "name: x\nflow:\n  - foreach: {items: r, step: ghost}\n",
			wantErr: `undefined step "ghost"`,
		},
		{
			name:    "node with two kinds",
			yaml:    "name: x\ndefs:\n  a: {uses: f}\nflow:\n  - id: s\n    uses: f\n    parallel: [a]\n",
			wantErr: "exactly one of",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, err := CompileYAML([]byte(tt.yaml))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if g.Name == "" || len(g.Flow) == 0 {
					t.Fatalf("compiled graph incomplete: %+v", g)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

// ---------- ref resolution ----------

func TestResolveValue(t *testing.T) {
	outputs := map[string]map[string]any{
		"fetch": {"body": "hi", "n": float64(7), "items": []any{"a", "b"}},
	}
	tests := []struct {
		name    string
		in      any
		item    any
		want    any
		wantErr string
	}{
		{name: "whole-string ref keeps raw type", in: "${steps.fetch.output.n}", want: float64(7)},
		{name: "whole-string ref to list", in: "${steps.fetch.output.items}", want: []any{"a", "b"}},
		{name: "interpolation", in: "body=${steps.fetch.output.body}!", want: "body=hi!"},
		{name: "plain string passes through", in: "plain", want: "plain"},
		{name: "non-string passes through", in: 42, want: 42},
		{name: "item ref", in: "${item}", item: "x", want: "x"},
		{name: "item field ref", in: "${item.k}", item: map[string]any{"k": "v"}, want: "v"},
		{name: "nested map resolves", in: map[string]any{"a": "${steps.fetch.output.body}"}, want: map[string]any{"a": "hi"}},
		{name: "unknown step", in: "${steps.ghost.output.x}", wantErr: "no recorded output"},
		{name: "unknown field", in: "${steps.fetch.output.ghost}", wantErr: "no field"},
		{name: "item outside foreach", in: "${item}", wantErr: "outside foreach"},
		{name: "bad ref shape", in: "${nope.x}", wantErr: "unsupported ref"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveValue(tt.in, outputs, tt.item)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}

// ---------- happy path: then / parallel / branch / foreach ----------

func TestRunFullWorkflow(t *testing.T) {
	g, err := CompileYAML([]byte(fullYAML))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	store := openTestStore(t, "full")
	c := newCounter()
	eng := NewEngine(store, testFuncs(c))

	outputs, err := eng.Start(context.Background(), g, "run-1")
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	wantOutputs := map[string]map[string]any{
		"fetch":    {"body": "hello world", "items": []any{"alpha", "beta"}, "url": "https://example.test/doc"},
		"classify": {"kind": "big"},
		"upper":    {"text": "HELLO WORLD"},
		"count":    {"n": float64(11)},
		"notify":   {"sent": "big one"},
		"proc[0]":  {"v": "alpha!"},
		"proc[1]":  {"v": "beta!"},
		"final":    {"summary": "11/big"},
	}
	if !reflect.DeepEqual(outputs, wantOutputs) {
		t.Fatalf("outputs mismatch:\ngot  %#v\nwant %#v", outputs, wantOutputs)
	}

	// every step executed exactly once
	for name, want := range map[string]int{
		"fetch": 1, "classify": 1, "upper": 1, "count": 1, "notify": 1, "proc": 2, "finalize": 1,
	} {
		if got := c.get(name); got != want {
			t.Errorf("func %q ran %d times, want %d", name, got, want)
		}
	}

	// snapshots: run done, every step row done
	_, status, err := store.GetRun("run-1")
	if err != nil || status != RunDone {
		t.Fatalf("run status = %q, %v; want done", status, err)
	}
	states, err := store.LoadSteps("run-1")
	if err != nil {
		t.Fatalf("load steps: %v", err)
	}
	if len(states) != len(wantOutputs) {
		t.Fatalf("got %d step rows, want %d", len(states), len(wantOutputs))
	}
	for id, st := range states {
		if st.Status != StepDone {
			t.Errorf("step %q status %q, want done", id, st.Status)
		}
		if !reflect.DeepEqual(st.Output, wantOutputs[id]) {
			t.Errorf("step %q stored output %#v, want %#v", id, st.Output, wantOutputs[id])
		}
	}
}

func TestBranchNotTaken(t *testing.T) {
	yamlSrc := `
name: b
defs:
  notify:
    uses: notify
    with: {msg: hi}
flow:
  - id: classify
    uses: classify
    with: {text: tiny}
  - branch:
      - if:
          ref: ${steps.classify.output.kind}
          equals: big
        then: notify
`
	g, err := CompileYAML([]byte(yamlSrc))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	store := openTestStore(t, "branch")
	c := newCounter()
	eng := NewEngine(store, testFuncs(c))
	outputs, err := eng.Start(context.Background(), g, "run-b")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if c.get("notify") != 0 {
		t.Errorf("notify ran %d times, want 0 (branch not taken)", c.get("notify"))
	}
	if _, ok := outputs["notify"]; ok {
		t.Error("notify output present though branch not taken")
	}
}

func TestStepFailureMarksRunFailed(t *testing.T) {
	g, err := CompileYAML([]byte("name: f\nflow:\n  - id: boom\n    uses: boom\n"))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	store := openTestStore(t, "fail")
	eng := NewEngine(store, Funcs{
		"boom": func(context.Context, map[string]any) (map[string]any, error) {
			return nil, errors.New("kaput")
		},
	})
	if _, err := eng.Start(context.Background(), g, "run-f"); err == nil {
		t.Fatal("want error from failing step")
	}
	_, status, _ := store.GetRun("run-f")
	if status != RunFailed {
		t.Fatalf("run status %q, want failed", status)
	}
	states, _ := store.LoadSteps("run-f")
	if states["boom"].Status != StepFailed {
		t.Fatalf("step status %q, want failed", states["boom"].Status)
	}
}

// ---------- the durability proof: crash mid-run, resume with a NEW engine ----------

func TestCrashResume(t *testing.T) {
	crashYAML := `
name: durable
flow:
  - id: fetch
    uses: fetch
    with: {url: u}
  - id: classify
    uses: classify
    with: {text: "${steps.fetch.output.body}"}
  - id: summarize
    uses: summarize
    with: {kind: "${steps.classify.output.kind}"}
  - id: final
    uses: finalize
    with: {n: "0", kind: "${steps.summarize.output.echo}"}
`
	g, err := CompileYAML([]byte(crashYAML))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "durable.db")
	c := newCounter()

	// "summarize" simulates a process crash on its first attempt: it blocks,
	// the test aborts the run (context cancel), and the engine returns without
	// writing any further snapshot — as a killed process would.
	reached := make(chan struct{})
	firstAttempt := true
	funcs := testFuncs(c)
	funcs["summarize"] = func(ctx context.Context, in map[string]any) (map[string]any, error) {
		if firstAttempt {
			firstAttempt = false
			close(reached)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		c.bump("summarize")
		return map[string]any{"echo": in["kind"]}, nil
	}

	// --- run 1: crashes after steps 1-2 completed ---
	store1, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	eng1 := NewEngine(store1, funcs)
	done := make(chan error, 1)
	go func() {
		_, err := eng1.Start(ctx, g, "run-d")
		done <- err
	}()
	<-reached // steps 1-2 are snapshotted done; step 3 is mid-flight
	cancel()  // the "crash"
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run 1 ended with %v, want context.Canceled", err)
	}
	store1.Close()

	// crash-time snapshot state: run still 'running', 1-2 done, summarize stuck 'running'
	store2, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer store2.Close()
	_, status, err := store2.GetRun("run-d")
	if err != nil || status != RunRunning {
		t.Fatalf("post-crash run status = %q, %v; want running", status, err)
	}
	states, err := store2.LoadSteps("run-d")
	if err != nil {
		t.Fatalf("load steps: %v", err)
	}
	for id, want := range map[string]string{"fetch": StepDone, "classify": StepDone, "summarize": StepRunning} {
		if states[id].Status != want {
			t.Fatalf("post-crash step %q status %q, want %q", id, states[id].Status, want)
		}
	}
	if _, ok := states["final"]; ok {
		t.Fatal("step 'final' has a snapshot before the crash point — write-ahead order broken")
	}

	// --- run 2: a NEW engine over the same DB resumes and completes ---
	eng2 := NewEngine(store2, funcs)
	outputs, err := eng2.Resume(context.Background(), g, "run-d")
	if err != nil {
		t.Fatalf("resume: %v", err)
	}

	// idempotent resume: steps 1-2 executed exactly once across BOTH runs
	if got := c.get("fetch"); got != 1 {
		t.Errorf("fetch executed %d times total, want exactly 1", got)
	}
	if got := c.get("classify"); got != 1 {
		t.Errorf("classify executed %d times total, want exactly 1", got)
	}
	if got := c.get("summarize"); got != 1 {
		t.Errorf("summarize completed %d times, want 1", got)
	}
	if got := c.get("finalize"); got != 1 {
		t.Errorf("finalize executed %d times, want 1", got)
	}
	// resumed engine only ran the remaining steps
	if log := eng2.ExecutionLog(); !reflect.DeepEqual(log, []string{"summarize", "final"}) {
		t.Errorf("resume executed %v, want [summarize final]", log)
	}

	// final outputs correct, including values flowing across the crash boundary
	if want := (map[string]any{"echo": "big"}); !reflect.DeepEqual(outputs["summarize"], want) {
		t.Errorf("summarize output %#v, want %#v", outputs["summarize"], want)
	}
	if want := (map[string]any{"summary": "0/big"}); !reflect.DeepEqual(outputs["final"], want) {
		t.Errorf("final output %#v, want %#v", outputs["final"], want)
	}
	_, status, _ = store2.GetRun("run-d")
	if status != RunDone {
		t.Fatalf("final run status %q, want done", status)
	}
}

// ---------- wait: event suspension + ResumeEvent (HITL analogue) ----------

func TestWaitEventSuspendResume(t *testing.T) {
	waitYAML := `
name: hitl
flow:
  - id: fetch
    uses: fetch
    with: {url: u}
  - id: gate
    wait: approval
  - id: final
    uses: finalize
    with:
      n: ${steps.gate.output.decision}
      kind: ${steps.fetch.output.body}
`
	g, err := CompileYAML([]byte(waitYAML))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	store := openTestStore(t, "wait")
	c := newCounter()
	eng := NewEngine(store, testFuncs(c))

	outputs, err := eng.Start(context.Background(), g, "run-w")
	if !errors.Is(err, ErrSuspended) {
		t.Fatalf("want ErrSuspended, got %v", err)
	}
	if _, ok := outputs["final"]; ok {
		t.Fatal("final ran before the event arrived")
	}
	_, status, _ := store.GetRun("run-w")
	if status != RunSuspended {
		t.Fatalf("run status %q, want suspended", status)
	}
	states, _ := store.LoadSteps("run-w")
	if states["gate"].Status != StepWaiting {
		t.Fatalf("gate status %q, want waiting", states["gate"].Status)
	}

	outputs, err = eng.ResumeEvent(context.Background(), g, "run-w", "approval",
		map[string]any{"decision": "approved"})
	if err != nil {
		t.Fatalf("resume event: %v", err)
	}
	if want := (map[string]any{"summary": "approved/hello world"}); !reflect.DeepEqual(outputs["final"], want) {
		t.Fatalf("final output %#v, want %#v", outputs["final"], want)
	}
	if got := c.get("fetch"); got != 1 {
		t.Errorf("fetch executed %d times, want 1 (no re-execution across suspend)", got)
	}
	_, status, _ = store.GetRun("run-w")
	if status != RunDone {
		t.Fatalf("run status %q, want done", status)
	}
}
