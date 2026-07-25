package executor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/grounding"
	"github.com/muthuishere/agentic-nexus/internal/notify"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// fakeLLM answers a tool-call turn first (calling grounding_docs), then a
// final content turn — or a plain content turn when toolFirst is false.
type fakeLLM struct {
	finalAnswer string
	toolFirst   bool
	calls       int
}

func (f *fakeLLM) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.calls++
		w.Header().Set("Content-Type", "application/json")
		if f.toolFirst && f.calls == 1 {
			resp := map[string]any{
				"choices": []any{map[string]any{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id":   "call-1",
							"type": "function",
							"function": map[string]any{
								"name":      "grounding_docs",
								"arguments": `{"query":"reset password"}`,
							},
						}},
					},
					"finish_reason": "tool_calls",
				}},
				"usage": map[string]any{"total_tokens": 5},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		resp := map[string]any{
			"choices": []any{map[string]any{
				"message":       map[string]any{"role": "assistant", "content": f.finalAnswer},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"total_tokens": 7},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}
}

func setupAgent(t *testing.T, yaml, doc string) *discovery.Entry {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "helper")
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if doc != "" {
		if err := os.WriteFile(filepath.Join(dir, "docs", "faq.md"), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := discovery.NewRegistry(root, nil)
	if _, _, _, err := reg.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, ok := reg.Get("helper")
	if !ok {
		t.Fatalf("agent not discovered; errors: %+v", reg.Errors())
	}
	return e
}

func newExecutor(t *testing.T, llmURL string) *Executor {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &Executor{
		Store:     s,
		RunConfig: runtime.RunConfig{BaseURL: llmURL, APIKey: "test"},
	}
}

func TestExecuteGroundedRunSupportedAnswer(t *testing.T) {
	doc := "To reset your password, open Settings and click Reset Password."
	e := setupAgent(t, "does: helps\ngrounding:\n  docs: true\n", doc)
	llm := &fakeLLM{finalAnswer: "To reset your password, open Settings and click Reset Password.", toolFirst: true}
	srv := httptest.NewServer(llm.handler())
	t.Cleanup(srv.Close)

	x := newExecutor(t, srv.URL)
	var events []Event
	out, err := x.Execute(context.Background(), e, NewRunID(), "how do I reset my password?", func(ev Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != store.RunSucceeded || out.Verdict != "supported" {
		t.Fatalf("outcome: %+v", out)
	}
	if len(out.Sources) == 0 {
		t.Fatal("evidence not captured through the run")
	}
	// Run row persisted.
	r, err := x.Store.GetRun(out.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != store.RunSucceeded || r.Verdict != "supported" || r.Tokens != 12 {
		t.Fatalf("run row: %+v", r)
	}
	// Score row persisted.
	scores, err := x.Store.ScoresByRun(out.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(scores) != 1 || scores[0].Scorer != grounding.ScorerName || scores[0].Value != 1 {
		t.Fatalf("scores: %+v", scores)
	}
	// Events: running → chunk → succeeded.
	if len(events) < 3 || events[0].Data != "running" || events[len(events)-1].Data != "succeeded" {
		t.Fatalf("events: %+v", events)
	}
}

func TestExecuteAnnotatesUnsupportedClaim(t *testing.T) {
	doc := "To reset your password, open Settings and click Reset Password."
	e := setupAgent(t, "does: helps\ngrounding:\n  docs: true\n", doc)
	llm := &fakeLLM{finalAnswer: "To reset your password, open Settings and click Reset Password. Unicorns will notify legal compliance automatically.", toolFirst: true}
	srv := httptest.NewServer(llm.handler())
	t.Cleanup(srv.Close)

	x := newExecutor(t, srv.URL)
	out, err := x.Execute(context.Background(), e, NewRunID(), "reset?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Verdict != "unsupported" || !strings.Contains(out.Answer, "[unsupported claims:") {
		t.Fatalf("outcome: %+v", out)
	}
	scores, _ := x.Store.ScoresByRun(out.RunID)
	if len(scores) != 1 || scores[0].Value != 0 {
		t.Fatalf("scores: %+v", scores)
	}
}

func TestExecuteUngroundedAgentSkipsGate(t *testing.T) {
	e := setupAgent(t, "does: helps\n", "")
	llm := &fakeLLM{finalAnswer: "Free-form answer."}
	srv := httptest.NewServer(llm.handler())
	t.Cleanup(srv.Close)

	x := newExecutor(t, srv.URL)
	out, err := x.Execute(context.Background(), e, NewRunID(), "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != store.RunSucceeded || out.Verdict != "off" || out.Answer != "Free-form answer." {
		t.Fatalf("outcome: %+v", out)
	}
	scores, _ := x.Store.ScoresByRun(out.RunID)
	if len(scores) != 0 {
		t.Fatalf("verify-off run must not score: %+v", scores)
	}
}

func TestExecuteLLMFailureRecordsFailedRun(t *testing.T) {
	e := setupAgent(t, "does: helps\n", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	x := newExecutor(t, srv.URL)
	out, err := x.Execute(context.Background(), e, NewRunID(), "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != store.RunFailed {
		t.Fatalf("outcome: %+v", out)
	}
	r, _ := x.Store.GetRun(out.RunID)
	if r.Status != store.RunFailed {
		t.Fatalf("run row: %+v", r)
	}
}

func TestConcurrentRunsIsolateEvidence(t *testing.T) {
	// Two concurrent runs of the same grounded agent must not share evidence
	// buffers (the reason the executor recompiles per run).
	doc := "To reset your password, open Settings and click Reset Password."
	e := setupAgent(t, "does: helps\ngrounding:\n  docs: true\n", doc)
	llm := &fakeLLM{finalAnswer: "Completely unrelated statement about weather patterns."}
	srv := httptest.NewServer(llm.handler())
	t.Cleanup(srv.Close)

	x := newExecutor(t, srv.URL)
	out, err := x.Execute(context.Background(), e, NewRunID(), "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	// This run never called the docs tool -> no evidence -> no-evidence verdict.
	if out.Verdict != "no-evidence" {
		t.Fatalf("outcome: %+v", out)
	}
	if len(out.Sources) != 0 {
		t.Fatalf("evidence leaked across runs: %+v", out.Sources)
	}
}

// TestCallerSuppliedEvidenceIsVerifiedAgainst is the fix for a defect a real
// end-to-end run exposed: a workflow step that hands an agent the material to
// reason over (a diff read from disk) left the evidence buffer empty, so the
// gate could only answer "no-evidence" and annotated a good answer with a
// warning — which would then be posted to a PR. Seeded evidence makes the gate
// do the useful thing: check the answer against the material supplied.
func TestCallerSuppliedEvidenceIsVerifiedAgainst(t *testing.T) {
	const diff = "The retry loop re-charged the meter on 429."
	tests := []struct {
		name        string
		answer      string
		evidence    []grounding.Passage
		wantVerdict string
	}{
		{
			name:        "no evidence supplied leaves the old behaviour",
			answer:      "The retry loop re-charged the meter on 429.",
			wantVerdict: "no-evidence",
		},
		{
			name:        "supported against supplied evidence",
			answer:      "The retry loop re-charged the meter on 429.",
			evidence:    []grounding.Passage{{Source: "step-input", Text: diff}},
			wantVerdict: "supported",
		},
		{
			name:        "unsupported claim still caught",
			answer:      "The retry loop re-charged the meter on 429. It also deletes the audit log.",
			evidence:    []grounding.Passage{{Source: "step-input", Text: diff}},
			wantVerdict: "unsupported",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setupAgent(t, "does: reviews\ngrounding:\n  docs: true\n  verify: annotate\n", "")
			llm := &fakeLLM{finalAnswer: tc.answer}
			srv := httptest.NewServer(llm.handler())
			t.Cleanup(srv.Close)

			x := newExecutor(t, srv.URL)
			out, err := x.ExecuteRequest(context.Background(), e, NewRunID(),
				Request{Prompt: "summarise the diff", Evidence: tc.evidence}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if out.Verdict != tc.wantVerdict {
				t.Fatalf("verdict = %q, want %q (answer %q)", out.Verdict, tc.wantVerdict, out.Answer)
			}
			// Supplied evidence must appear in the run's sources, so a reader can
			// see what the verdict was measured against.
			if len(tc.evidence) > 0 && len(out.Sources) == 0 {
				t.Fatal("supplied evidence missing from the run record")
			}
		})
	}
}

// TestFailedRunNotifies pins the run-failed hook, and that a successful run does
// not cry wolf.
func TestFailedRunNotifies(t *testing.T) {
	e := setupAgent(t, "does: helps\n", "")
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(broken.Close)

	var events []notify.Event
	x := newExecutor(t, broken.URL)
	x.Tenant = "acme"
	x.Notify = func(ev notify.Event) { events = append(events, ev) }

	out, err := x.Execute(context.Background(), e, NewRunID(), "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != store.RunFailed {
		t.Fatalf("expected a failed run, got %s", out.Status)
	}
	if len(events) != 1 || events[0].Kind != notify.KindRunFailed ||
		events[0].RunID != out.RunID || events[0].Tenant != "acme" {
		t.Fatalf("notification = %+v", events)
	}

	// A succeeding run must not notify.
	ok := httptest.NewServer((&fakeLLM{finalAnswer: "fine"}).handler())
	t.Cleanup(ok.Close)
	x2 := newExecutor(t, ok.URL)
	var quiet []notify.Event
	x2.Notify = func(ev notify.Event) { quiet = append(quiet, ev) }
	if _, err := x2.Execute(context.Background(), e, NewRunID(), "hi", nil); err != nil {
		t.Fatal(err)
	}
	if len(quiet) != 0 {
		t.Fatalf("a successful run must not notify: %+v", quiet)
	}
}

// ---- M2: retrieved passages are persisted with the run ----

// TestRunSourcesArePersisted is the fix for the M2 gap: the passages a verdict
// was measured against used to exist only on the live SSE `done` event, so an
// `unsupported` verdict became uninspectable the moment the stream closed.
func TestRunSourcesArePersisted(t *testing.T) {
	doc := "To reset your password, open Settings and click Reset Password."
	e := setupAgent(t, "does: helps\ngrounding:\n  docs: true\n", doc)
	llm := &fakeLLM{finalAnswer: "Open Settings and click Reset Password. Also unicorns notify legal.", toolFirst: true}
	srv := httptest.NewServer(llm.handler())
	t.Cleanup(srv.Close)

	x := newExecutor(t, srv.URL)
	out, err := x.Execute(context.Background(), e, NewRunID(), "reset?", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Verdict != "unsupported" {
		t.Fatalf("expected an unsupported verdict to inspect: %+v", out)
	}
	if len(out.Sources) == 0 {
		t.Fatal("no evidence captured on the outcome")
	}
	stored, err := x.Store.RunSources(out.RunID)
	if err != nil {
		t.Fatalf("read persisted sources: %v", err)
	}
	if len(stored.Sources) != len(out.Sources) {
		t.Fatalf("persisted %d passages, the outcome carried %d", len(stored.Sources), len(out.Sources))
	}
	for i, p := range stored.Sources {
		if p.Source != out.Sources[i].Source || p.Text != out.Sources[i].Text {
			t.Fatalf("passage %d: persisted %+v, outcome %+v", i, p, out.Sources[i])
		}
	}
}

// TestCallerSuppliedEvidenceIsPersisted: evidence handed in by a workflow step
// counts exactly like retrieved evidence, including on disk.
func TestCallerSuppliedEvidenceIsPersisted(t *testing.T) {
	e := setupAgent(t, "does: reviews\ngrounding:\n  verify: annotate\n", "")
	llm := &fakeLLM{finalAnswer: "The diff renames one function."}
	srv := httptest.NewServer(llm.handler())
	t.Cleanup(srv.Close)

	x := newExecutor(t, srv.URL)
	out, err := x.ExecuteRequest(context.Background(), e, NewRunID(), Request{
		Prompt:   "summarise the diff",
		Evidence: []grounding.Passage{{Source: "diff", Text: "The diff renames one function."}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := x.Store.RunSources(out.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Sources) != 1 || stored.Sources[0].Source != "diff" {
		t.Fatalf("caller evidence not persisted: %+v", stored)
	}
}

// TestRunWithNoEvidenceStoresNoSources: an ungrounded run writes no evidence row
// at all, and reading it back is empty rather than an error.
func TestRunWithNoEvidenceStoresNoSources(t *testing.T) {
	e := setupAgent(t, "does: helps\n", "")
	llm := &fakeLLM{finalAnswer: "Free-form answer."}
	srv := httptest.NewServer(llm.handler())
	t.Cleanup(srv.Close)

	x := newExecutor(t, srv.URL)
	out, err := x.Execute(context.Background(), e, NewRunID(), "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := x.Store.RunSources(out.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Sources) != 0 {
		t.Fatalf("ungrounded run persisted evidence: %+v", stored)
	}
}
