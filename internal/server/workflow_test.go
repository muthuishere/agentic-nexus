package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/steps"
	"github.com/muthuishere/agentic-nexus/internal/store"
	"github.com/muthuishere/agentic-nexus/internal/storebind"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// workflow fixtures. "helper" is the agent newTestServer discovers.
const (
	wfOK     = "name: ok\nflow:\n  - {id: a, uses: \"agent:helper\", with: {prompt: \"hi\"}}\n"
	wfHITL   = "name: hitl\nflow:\n  - {id: gate, wait: approval}\n  - {id: after, uses: \"agent:helper\", with: {prompt: \"go\"}}\n"
	wfBroken = "name: broken\nflow:\n  - {id: a, uses: \"nonsense:thing\"}\n"
)

// withWorkflows wires the workflow layer onto a test server: a workflows
// directory, the durable binding, the step runner, and the engine — exactly the
// four things the CLI wires in production.
func withWorkflows(t *testing.T, s *Server, files map[string]string) *Server {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := workflow.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	bind := &storebind.WorkflowStore{Store: s.Store, Tenant: "acme"}
	runner := &steps.Runner{Agents: s.Registry, Executor: s.Executor, Workflows: reg}
	engine := workflow.NewEngine(bind, runner.Invoke)
	runner.Engine = engine
	s.Workflows, s.Steps, s.Engine = reg, runner, engine
	return s
}

func newWorkflowServer(t *testing.T) *Server {
	t.Helper()
	return withWorkflows(t, newTestServer(t), map[string]string{
		"ok.yaml":     wfOK,
		"hitl.yaml":   wfHITL,
		"broken.yaml": wfBroken,
	})
}

// waitFor polls until cond holds, so an async 202 can be asserted without a
// sleep that is either flaky or slow.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// ---- 7.1 definitions ----

func TestWorkflowDefinitionsAPI(t *testing.T) {
	s := newWorkflowServer(t)

	body := decode(t, do(t, s, "GET", "/api/workflows", "", "t-admin"))
	list, _ := body["workflows"].([]any)
	if len(list) != 2 {
		t.Fatalf("want 2 loadable workflows, got %v", body["workflows"])
	}
	// A workflow file that does not compile is reported, not silently absent.
	errs, _ := body["errors"].([]any)
	if len(errs) != 1 || !strings.Contains(errs[0].(map[string]any)["file"].(string), "broken.yaml") {
		t.Fatalf("broken workflow not reported: %v", body["errors"])
	}

	got := decode(t, do(t, s, "GET", "/api/workflows/ok", "", "t-admin"))
	wf, _ := got["workflow"].(map[string]any)
	if wf == nil || wf["name"] != "ok" || wf["steps"].(float64) != 1 {
		t.Fatalf("definition: %v", got)
	}
	if got["graph"] == nil {
		t.Fatalf("graph not returned: %v", got)
	}

	if w := do(t, s, "GET", "/api/workflows/nope", "", "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown workflow: want 404, got %d", w.Code)
	}
}

// An unwired workflow layer degrades to 503 — never a nil-pointer panic.
func TestWorkflowRoutes503WhenUnwired(t *testing.T) {
	s := newTestServer(t) // no Workflows, no Engine
	tests := []struct{ method, path, body string }{
		{"GET", "/api/workflows", ""},
		{"GET", "/api/workflows/ok", ""},
		{"POST", "/api/workflows/ok/runs", `{}`},
		{"POST", "/api/workflow-runs/r1/resume", `{"event":"approval"}`},
	}
	for _, tc := range tests {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			if w := do(t, s, tc.method, tc.path, tc.body, "t-admin"); w.Code != http.StatusServiceUnavailable {
				t.Fatalf("want 503, got %d: %s", w.Code, w.Body.String())
			}
		})
	}
}

// ---- 7.1 start + stream + read ----

func TestStartWorkflowRunStreamsAndPersists(t *testing.T) {
	s := newWorkflowServer(t)

	w := do(t, s, "POST", "/api/workflows/ok/runs", `{"topic":"billing"}`, "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	runID := w.Header().Get("X-Run-ID")
	if runID == "" {
		t.Fatal("no X-Run-ID header")
	}
	sse := w.Body.String()
	for _, want := range []string{"event: status", "event: done", `"status":"done"`} {
		if !strings.Contains(sse, want) {
			t.Fatalf("SSE missing %q:\n%s", want, sse)
		}
	}

	got := decode(t, do(t, s, "GET", "/api/workflow-runs/"+runID, "", "t-admin"))
	run, _ := got["run"].(map[string]any)
	if run == nil || run["workflow"] != "ok" || run["status"] != string(workflow.RunDone) {
		t.Fatalf("run row: %v", got)
	}
	stepRows, _ := got["steps"].([]any)
	if len(stepRows) != 1 {
		t.Fatalf("want 1 step row, got %v", got["steps"])
	}

	runs, _ := decode(t, do(t, s, "GET", "/api/workflow-runs", "", "t-admin"))["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("want 1 run listed, got %v", runs)
	}
	runs, _ = decode(t, do(t, s, "GET", "/api/workflow-runs?workflow=other", "", "t-admin"))["runs"].([]any)
	if len(runs) != 0 {
		t.Fatalf("non-matching filter returned %d runs", len(runs))
	}
	if w := do(t, s, "GET", "/api/workflow-runs/missing", "", "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown run: want 404, got %d", w.Code)
	}
}

func TestStartWorkflowRunRejectsBadInput(t *testing.T) {
	s := newWorkflowServer(t)
	tests := []struct {
		name, path, body string
		want             int
	}{
		{"unknown workflow", "/api/workflows/nope/runs", `{}`, http.StatusNotFound},
		{"broken workflow is not loaded", "/api/workflows/broken/runs", `{}`, http.StatusNotFound},
		{"bad json", "/api/workflows/ok/runs", `{`, http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, "POST", tc.path, tc.body, "t-admin"); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
}

// ---- 7.1 suspend is a state, not an error ----

func TestWorkflowRunSuspendsAndResumesWithEvent(t *testing.T) {
	s := newWorkflowServer(t)

	w := do(t, s, "POST", "/api/workflows/hitl/runs", `{}`, "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	runID := w.Header().Get("X-Run-ID")
	sse := w.Body.String()
	if !strings.Contains(sse, `"status":"suspended"`) || !strings.Contains(sse, `"waiting_for":"gate"`) {
		t.Fatalf("suspension not reported as an outcome:\n%s", sse)
	}
	if strings.Contains(sse, "event: error") {
		t.Fatalf("a suspension must not be streamed as an error:\n%s", sse)
	}

	// The API states the waiting state outright.
	got := decode(t, do(t, s, "GET", "/api/workflow-runs/"+runID, "", "t-admin"))
	run, _ := got["run"].(map[string]any)
	if run["status"] != string(workflow.RunSuspended) || run["waiting_step"] != "gate" {
		t.Fatalf("run row: %v", got)
	}
	if got["suspended"] != true || got["waiting_for"] != "gate" {
		t.Fatalf("waiting state not first-class: %v", got)
	}

	// Resume is accepted asynchronously and the run finishes.
	w = do(t, s, "POST", "/api/workflow-runs/"+runID+"/resume", `{"event":"approval","payload":{"by":"muthu"}}`, "t-admin")
	if w.Code != http.StatusAccepted {
		t.Fatalf("resume: want 202, got %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	if body["run_id"] != runID || body["stream"] != "/api/workflow-runs/"+runID+"/stream" {
		t.Fatalf("resume body: %v", body)
	}
	waitFor(t, "the resumed run to finish", func() bool {
		row, ok, err := s.Store.GetWorkflowRun(runID)
		return err == nil && ok && row.Status == string(workflow.RunDone)
	})
	got = decode(t, do(t, s, "GET", "/api/workflow-runs/"+runID, "", "t-admin"))
	if got["suspended"] != nil {
		t.Fatalf("finished run still reported as suspended: %v", got)
	}
	stepRows, _ := got["steps"].([]any)
	if len(stepRows) != 2 {
		t.Fatalf("resumed run should have both steps: %v", got["steps"])
	}
}

func TestResumeRejectsBadRequests(t *testing.T) {
	s := newWorkflowServer(t)
	// A run that finished cannot be resumed; an unknown one is a 404.
	w := do(t, s, "POST", "/api/workflows/ok/runs", `{}`, "t-admin")
	doneRun := w.Header().Get("X-Run-ID")

	tests := []struct {
		name, path, body string
		want             int
	}{
		{"no event", "/api/workflow-runs/" + doneRun + "/resume", `{}`, http.StatusBadRequest},
		{"bad json", "/api/workflow-runs/" + doneRun + "/resume", `{`, http.StatusBadRequest},
		{"unknown run", "/api/workflow-runs/nope/resume", `{"event":"approval"}`, http.StatusNotFound},
		{"not suspended", "/api/workflow-runs/" + doneRun + "/resume", `{"event":"approval"}`, http.StatusConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, "POST", tc.path, tc.body, "t-admin"); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
}

// ---- 7.1 resumable stream ----

func TestWorkflowStreamResumesFromLastEventID(t *testing.T) {
	s := newWorkflowServer(t)
	now := time.Now().UTC()
	if err := s.Store.UpsertWorkflowRun(store.WorkflowRun{
		ID: "wr-1", Workflow: "ok", Tenant: "acme", Status: string(workflow.RunRunning),
		StartedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	run := s.Streams.Create("wr-1")
	run.Publish("status", "running")
	run.Publish("chunk", "partial")
	run.Publish("done", `{"status":"done"}`)

	full := do(t, s, "GET", "/api/workflow-runs/wr-1/stream", "", "t-admin")
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), "id: 1") {
		t.Fatalf("full replay: %d\n%s", full.Code, full.Body.String())
	}

	r := httptest.NewRequest("GET", "/api/workflow-runs/wr-1/stream", nil)
	r.Header.Set("Authorization", "Bearer t-admin")
	r.Header.Set("Last-Event-ID", "2")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	body := w.Body.String()
	if strings.Contains(body, "id: 1") || strings.Contains(body, "id: 2") {
		t.Fatalf("resume replayed acknowledged events:\n%s", body)
	}
	if !strings.Contains(body, "id: 3") || !strings.Contains(body, "event: done") {
		t.Fatalf("resume missing the unseen tail:\n%s", body)
	}

	r = httptest.NewRequest("GET", "/api/workflow-runs/wr-1/stream", nil)
	r.Header.Set("Authorization", "Bearer t-admin")
	r.Header.Set("Last-Event-ID", "abc")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad Last-Event-ID: want 400, got %d", w.Code)
	}

	if w := do(t, s, "GET", "/api/workflow-runs/nope/stream", "", "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown run stream: want 404, got %d", w.Code)
	}
}

// ---- tenancy: a stranger's run does not exist ----

func TestWorkflowRunsAreTenantScoped(t *testing.T) {
	s := newWorkflowServer(t)
	now := time.Now().UTC()
	if err := s.Store.UpsertWorkflowRun(store.WorkflowRun{
		ID: "wr-other", Workflow: "ok", Tenant: "globex", Status: string(workflow.RunSuspended),
		WaitingStep: "gate", StartedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	s.Streams.Create("wr-other")

	// 404 everywhere, never 403: a 403 would confirm the run exists.
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/workflow-runs/wr-other", ""},
		{"GET", "/api/workflow-runs/wr-other/stream", ""},
		{"POST", "/api/workflow-runs/wr-other/resume", `{"event":"approval"}`},
	} {
		if w := do(t, s, tc.method, tc.path, tc.body, "t-admin"); w.Code != http.StatusNotFound {
			t.Fatalf("%s %s: want 404, got %d", tc.method, tc.path, w.Code)
		}
	}
	// Nor does it appear in the tenant's listing.
	runs, _ := decode(t, do(t, s, "GET", "/api/workflow-runs", "", "t-admin"))["runs"].([]any)
	if len(runs) != 0 {
		t.Fatalf("cross-tenant run leaked into the listing: %v", runs)
	}
}

// ---- auth matrix on every new route ----

func TestWorkflowRoutesEnforceTokenScopes(t *testing.T) {
	s := newWorkflowServer(t)
	s.Tokens.Put(authz.Token{Token: "t-read", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})

	tests := []struct {
		name, method, path, body, token string
		want                            int
	}{
		{"no token lists", "GET", "/api/workflows", "", "", http.StatusUnauthorized},
		{"no token starts", "POST", "/api/workflows/ok/runs", `{}`, "", http.StatusUnauthorized},
		{"no token resumes", "POST", "/api/workflow-runs/x/resume", `{"event":"e"}`, "", http.StatusUnauthorized},
		{"no token reads runs", "GET", "/api/workflow-runs", "", "", http.StatusUnauthorized},
		{"no token streams", "GET", "/api/workflow-runs/x/stream", "", "", http.StatusUnauthorized},
		{"unknown token", "GET", "/api/workflows", "", "t-nope", http.StatusUnauthorized},
		{"read may list", "GET", "/api/workflows", "", "t-read", http.StatusOK},
		{"read may list runs", "GET", "/api/workflow-runs", "", "t-read", http.StatusOK},
		{"read may not start", "POST", "/api/workflows/ok/runs", `{}`, "t-read", http.StatusForbidden},
		{"read may not resume", "POST", "/api/workflow-runs/x/resume", `{"event":"e"}`, "t-read", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, tc.method, tc.path, tc.body, tc.token); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
}

func TestDevModeBypassesWorkflowAuth(t *testing.T) {
	s := newWorkflowServer(t)
	s.DevMode = true
	if w := do(t, s, "GET", "/api/workflows", "", ""); w.Code != http.StatusOK {
		t.Fatalf("dev mode should not require a token, got %d", w.Code)
	}
	if w := do(t, s, "POST", "/api/workflows/ok/runs", `{}`, ""); w.Code != http.StatusOK {
		t.Fatalf("dev mode start: %d %s", w.Code, w.Body.String())
	}
}

// The engine's own durability is tested in internal/workflow; this asserts the
// API hands it a real context that outlives the request.
func TestStartWorkflowRunSurvivesClientDisconnect(t *testing.T) {
	s := newWorkflowServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest("POST", "/api/workflows/ok/runs", strings.NewReader(`{}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer t-admin")
	w := httptest.NewRecorder()
	cancel() // the client is already gone when the handler runs
	s.Handler().ServeHTTP(w, r)

	runID := w.Header().Get("X-Run-ID")
	if runID == "" {
		t.Fatalf("no run id: %d %s", w.Code, w.Body.String())
	}
	waitFor(t, "the run to complete despite the disconnect", func() bool {
		row, ok, err := s.Store.GetWorkflowRun(runID)
		return err == nil && ok && row.Status == string(workflow.RunDone)
	})
}

// TestResumeRefusesAnEventTheRunIsNotWaitingFor is a contract defect the
// dashboard work found: `waiting_for` is the STEP id while /resume matches the
// wait node's EVENT name, so a client echoing waiting_for back got a cheerful
// 202 while nothing was delivered and the run silently re-suspended — no error
// anywhere. The API now states both names, and refuses a mismatch.
func TestResumeRefusesAnEventTheRunIsNotWaitingFor(t *testing.T) {
	s := newWorkflowServer(t)

	w := do(t, s, "POST", "/api/workflows/hitl/runs", `{}`, "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	runID := w.Header().Get("X-Run-ID")

	// Both names are published: the step it is parked at, and the event to send.
	got := decode(t, do(t, s, "GET", "/api/workflow-runs/"+runID, "", "t-admin"))
	if got["waiting_for"] != "gate" {
		t.Fatalf("waiting_for = %v, want the step id", got["waiting_for"])
	}
	if got["waiting_event"] != "approval" {
		t.Fatalf("waiting_event = %v, want the event name", got["waiting_event"])
	}

	// Resuming with the STEP id is refused, and the error names both.
	w = do(t, s, "POST", "/api/workflow-runs/"+runID+"/resume", `{"event":"gate"}`, "t-admin")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("resuming with the step id: want 400, got %d %s", w.Code, w.Body.String())
	}
	for _, want := range []string{"gate", "approval"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("error should name the step and the expected event: %q", w.Body.String())
		}
	}
	// And the run is still suspended — a refusal changes nothing.
	got = decode(t, do(t, s, "GET", "/api/workflow-runs/"+runID, "", "t-admin"))
	if got["suspended"] != true {
		t.Fatalf("a refused resume must leave the run suspended: %v", got)
	}

	// The right event is accepted and the run completes.
	if w := do(t, s, "POST", "/api/workflow-runs/"+runID+"/resume", `{"event":"approval"}`, "t-admin"); w.Code != http.StatusAccepted {
		t.Fatalf("resuming with the event name: want 202, got %d %s", w.Code, w.Body.String())
	}
	waitFor(t, "the resumed run to finish", func() bool {
		row, ok, err := s.Store.GetWorkflowRun(runID)
		return err == nil && ok && row.Status == string(workflow.RunDone)
	})
}
