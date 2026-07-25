// Package executor runs one agent turn end-to-end at the platform's Run
// boundary (design D3): per-run evidence-bound grounding tools, the toolnexus
// turn, the deterministic verifier gate, and persistence (run row + score
// row). This is where "every agent wants a verifier" becomes mechanism.
//
// The agent is recompiled per run so each run gets its OWN evidence buffer
// (concurrent runs never share evidence). The expensive part — the docs
// index — is built once at discovery and reused; recompile is file reads
// only, no model cost.
package executor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/grounding"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/notify"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// Event is one streamed progress notification.
type Event struct {
	Type string // "status" | "chunk"
	Data string
}

// Sink receives run events; nil sinks are ignored.
type Sink func(Event)

// Executor executes runs against discovered agents.
type Executor struct {
	Store *store.Store
	// LLM wiring (provider endpoint); Transport injectable for tests.
	RunConfig runtime.RunConfig
	// ExtraTools builds additional per-agent platform tools (cron tool).
	ExtraTools discovery.ToolBuilder
	// Notify, when set, is called with platform notification events. It is a
	// plain func rather than a *notify.Dispatcher so a failing notifier can
	// never be on a run's critical path — the dispatcher's own contract is
	// non-blocking, and this keeps that guarantee visible here.
	Notify func(notify.Event)
	// Tenant labels the runs this executor produces (multi-tenant hubs).
	Tenant string
}

// RunOutcome is the completed run's record.
type RunOutcome struct {
	RunID   string              `json:"run_id"`
	Agent   string              `json:"agent"`
	Status  string              `json:"status"`
	Answer  string              `json:"answer"`
	Verdict string              `json:"verdict"`
	Tokens  int                 `json:"tokens"`
	Turns   int                 `json:"turns"`
	Sources []grounding.Passage `json:"sources,omitempty"`
}

// NewRunID mints a unique run id.
func NewRunID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("run-%d", time.Now().UnixNano())
	}
	return "run-" + hex.EncodeToString(b)
}

// Execute runs prompt against entry: writes the running row, executes the
// turn with run-scoped grounding tools, applies the verifier gate, persists
// the terminal row + score, and returns the outcome. sink (optional)
// receives status/chunk events for streaming.
// Request carries a run's inputs. Evidence is passage text supplied by the
// CALLER rather than retrieved by the agent's own grounding tools — a workflow
// step that already read the material (a diff, a report, a fetched page) and is
// asking the agent to reason over it.
//
// Without this, such a run has an empty evidence buffer, so the verifier can
// only answer "no evidence captured" and annotates a perfectly good answer with
// a warning. Seeding the buffer makes the gate do the useful thing instead:
// check the answer against the material it was actually given.
type Request struct {
	Prompt   string
	Evidence []grounding.Passage
}

// Execute runs one turn with no caller-supplied evidence.
func (x *Executor) Execute(ctx context.Context, entry *discovery.Entry, runID, prompt string, sink Sink) (RunOutcome, error) {
	return x.ExecuteRequest(ctx, entry, runID, Request{Prompt: prompt}, sink)
}

// ExecuteRequest runs one turn end-to-end: per-run evidence-bound grounding
// tools, the toolnexus turn, the deterministic verifier gate, and persistence.
func (x *Executor) ExecuteRequest(ctx context.Context, entry *discovery.Entry, runID string, req Request, sink Sink) (RunOutcome, error) {
	prompt := req.Prompt
	emit := func(t, d string) {
		if sink != nil {
			sink(Event{Type: t, Data: d})
		}
	}
	m := entry.Manifest
	started := time.Now().UTC()
	if x.Store != nil {
		if err := x.Store.CreateRun(store.Run{
			ID: runID, Agent: m.Name, Prompt: prompt,
			Status: store.RunRunning, StartedAt: started,
		}); err != nil {
			return RunOutcome{}, fmt.Errorf("record run: %w", err)
		}
	}
	emit("status", "running")

	ev := grounding.NewEvidence()
	// Caller-supplied evidence counts exactly like retrieved evidence: it is what
	// the answer will be checked against, and it appears in the run's sources.
	if len(req.Evidence) > 0 {
		ev.Add(req.Evidence...)
	}
	compiled, err := x.compileForRun(ctx, entry, ev)
	if err != nil {
		return x.finish(RunOutcome{RunID: runID, Agent: m.Name, Status: store.RunFailed, Answer: err.Error()}, started, emit)
	}
	defer compiled.Close()

	res, err := compiled.Run(x.RunConfig, prompt)
	if err != nil {
		return x.finish(RunOutcome{RunID: runID, Agent: m.Name, Status: store.RunFailed, Answer: err.Error()}, started, emit)
	}

	outcome := RunOutcome{RunID: runID, Agent: m.Name, Tokens: res.Tokens, Turns: res.Turns}
	if res.IsError || res.Status != "done" {
		outcome.Status = store.RunFailed
		outcome.Answer = res.Text
		return x.finish(outcome, started, emit)
	}

	gate := grounding.Gate(m.Grounding.Verify, res.Text, ev.Texts())
	outcome.Status = store.RunSucceeded
	outcome.Answer = gate.Answer
	outcome.Verdict = gate.Verdict
	outcome.Sources = ev.Passages()

	// Persist the evidence WITH the run (M2). Without this the passages exist
	// only on the live SSE `done` event, so a verdict — an `unsupported` one above
	// all — cannot be inspected once the stream closes. The store applies the size
	// caps; nothing here decides how much text is reasonable.
	if x.Store != nil && len(outcome.Sources) > 0 {
		if err := x.Store.SaveRunSources(runID, runSources(outcome.Sources)); err != nil {
			return RunOutcome{}, fmt.Errorf("record run sources: %w", err)
		}
	}

	if x.Store != nil && m.Grounding.Verify != manifest.VerifyOff {
		if err := x.Store.SaveScore(store.Score{
			RunID: runID, Agent: m.Name, Scorer: grounding.ScorerName,
			Value: gate.Value, Verdict: gate.Verdict, Reason: gate.Reason,
			CreatedAt: time.Now().UTC(),
		}); err != nil {
			return RunOutcome{}, fmt.Errorf("record score: %w", err)
		}
	}
	emit("chunk", gate.Answer)
	return x.finish(outcome, started, emit)
}

// runSources converts captured passages into the store's persistence shape. The
// store deliberately does not import grounding (data vs retrieval), so the
// conversion lives here, at the one place both packages meet.
func runSources(ps []grounding.Passage) []store.RunSource {
	out := make([]store.RunSource, 0, len(ps))
	for _, p := range ps {
		out = append(out, store.RunSource{Source: p.Source, Text: p.Text})
	}
	return out
}

// finish persists the terminal row and emits the final status.
func (x *Executor) finish(o RunOutcome, started time.Time, emit func(t, d string)) (RunOutcome, error) {
	if o.Status == store.RunFailed && x.Notify != nil {
		x.Notify(notify.RunFailed(o.RunID, o.Agent, x.Tenant, o.Answer))
	}
	if x.Store != nil {
		if err := x.Store.FinishRun(o.RunID, o.Status, o.Answer, o.Tokens, o.Turns, o.Verdict, time.Now().UTC()); err != nil {
			return o, fmt.Errorf("finish run: %w", err)
		}
	}
	emit("status", o.Status)
	return o, nil
}

// compileForRun rebuilds the agent with run-scoped evidence-bound tools.
func (x *Executor) compileForRun(ctx context.Context, entry *discovery.Entry, ev *grounding.Evidence) (*runtime.Compiled, error) {
	m := entry.Manifest
	var tools []runtime.Tool
	if m.Grounding.Docs {
		idx := entry.DocsIndex
		if idx == nil {
			var err error
			idx, err = grounding.BuildDocsIndex(filepath.Join(m.Dir, "docs"))
			if err != nil {
				return nil, err
			}
		}
		tools = append(tools, grounding.DocsTool(idx, ev))
	}
	if m.Grounding.Code != "" {
		tools = append(tools, grounding.CodeTool(m.Grounding.Code, nil))
	}
	if x.ExtraTools != nil {
		tools = append(tools, x.ExtraTools(m)...)
	}
	return runtime.Compile(ctx, m, tools)
}
