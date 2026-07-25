package server

// Workflow API (task 7.1). The durable engine already owns execution, resume and
// suspension; this file is the HTTP projection of it:
//
//   - definitions are listable and readable;
//   - a run starts and streams on the SAME resumable SSE ring agent runs use, so
//     a client that drops reconnects with Last-Event-ID and misses nothing;
//   - a SUSPENDED run is a first-class state, not an error — the run row records
//     which step it is parked on, and the API reports what event it waits for;
//   - resuming is async (202 + run id) because the resumed run may be long,
//     may suspend again, and is observable on the run stream either way.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/store"
	"github.com/muthuishere/agentic-nexus/internal/stream"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// workflowsReady reports whether the workflow layer is wired. A partially wired
// server answers 503 — it never panics on a nil registry or engine.
func (s *Server) workflowsReady(w http.ResponseWriter) bool {
	if s.Workflows == nil || s.Engine == nil || s.Streams == nil || s.Store == nil {
		http.Error(w, "workflow engine not configured", http.StatusServiceUnavailable)
		return false
	}
	return true
}

type workflowSummary struct {
	Name  string `json:"name"`
	Steps int    `json:"steps"`
	File  string `json:"file,omitempty"`
}

func (s *Server) listWorkflows(w http.ResponseWriter, r *http.Request) {
	if s.Workflows == nil {
		http.Error(w, "workflow engine not configured", http.StatusServiceUnavailable)
		return
	}
	names := s.Workflows.Names()
	out := make([]workflowSummary, 0, len(names))
	for _, name := range names {
		g, ok := s.Workflows.Get(name)
		if !ok {
			continue
		}
		out = append(out, workflowSummary{Name: name, Steps: len(g.Flow), File: s.Workflows.File(name)})
	}
	// Files that failed to compile are reported, never silently missing — the
	// same isolation discipline a broken agent folder gets.
	errs := make([]map[string]string, 0, len(s.Workflows.Errors()))
	for _, le := range s.Workflows.Errors() {
		errs = append(errs, map[string]string{"file": le.File, "error": le.Err.Error()})
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflows": out, "errors": errs})
}

func (s *Server) getWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.Workflows == nil {
		http.Error(w, "workflow engine not configured", http.StatusServiceUnavailable)
		return
	}
	name := r.PathValue("name")
	g, ok := s.Workflows.Get(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workflow": workflowSummary{Name: name, Steps: len(g.Flow), File: s.Workflows.File(name)},
		"graph":    g,
	})
}

// decodeInput reads a run input object. An empty body is an empty input, not an
// error: a workflow may take no input at all.
func decodeInput(r *http.Request) (map[string]any, error) {
	input := map[string]any{}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	if err := dec.Decode(&input); err != nil {
		if errors.Is(err, io.EOF) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	if input == nil {
		input = map[string]any{}
	}
	return input, nil
}

func (s *Server) startWorkflowRun(w http.ResponseWriter, r *http.Request) {
	if !s.workflowsReady(w) {
		return
	}
	g, ok := s.Workflows.Get(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	input, err := decodeInput(r)
	if err != nil {
		http.Error(w, "body must be a JSON object", http.StatusBadRequest)
		return
	}

	runID := executor.NewRunID()
	run := s.Streams.Create(runID)
	// The run outlives this request: a client that hangs up must not abort a
	// durable run, it just stops watching (and can reconnect to the stream).
	ctx := context.WithoutCancel(r.Context())
	go s.driveWorkflow(ctx, g, runID, run, func() (map[string]map[string]any, error) {
		return s.Engine.Start(ctx, g, runID, input)
	})

	w.Header().Set("X-Run-ID", runID)
	s.serveSSE(w, r, run, 0)
}

// driveWorkflow runs one workflow attempt and narrates it onto the run's stream.
// Exactly one terminal `done` event closes the segment, carrying the outcome —
// including "suspended", which is an outcome, not a failure.
func (s *Server) driveWorkflow(ctx context.Context, g *workflow.Graph, runID string, run *stream.Run, exec func() (map[string]map[string]any, error)) {
	run.Publish(stream.EventStatus, "running")
	outputs, err := exec()

	outcome := map[string]any{"run_id": runID, "workflow": g.Name, "steps": outputs}
	switch {
	case errors.Is(err, workflow.ErrSuspended):
		outcome["status"] = string(workflow.RunSuspended)
		if waiting := s.waitingStep(runID); waiting != "" {
			event := waitEventFor(g, waiting)
			outcome["waiting_for"] = waiting
			outcome["waiting_event"] = event
			run.Publish(stream.EventStatus, "suspended at step "+waiting+": waiting for event "+event)
		} else {
			run.Publish(stream.EventStatus, "suspended")
		}
	case err != nil:
		outcome["status"] = string(workflow.RunFailed)
		outcome["error"] = err.Error()
		s.logf("workflow run %s: %v", runID, err)
		run.Publish(stream.EventStatus, "failed: "+err.Error())
	default:
		outcome["status"] = string(workflow.RunDone)
	}
	raw, mErr := json.Marshal(outcome)
	if mErr != nil {
		raw = []byte(fmt.Sprintf(`{"run_id":%q,"status":%q}`, runID, outcome["status"]))
	}
	run.Publish(stream.EventDone, string(raw))
}

// waitEventFor reports the EVENT name a wait step listens for. The step id and
// the event name are different things ("gate" waits for "approval"), and a
// client that resumes with the step id instead of the event name used to get a
// cheerful 202 while the run silently re-suspended. Reporting both, and
// rejecting a mismatch, is the fix.
func waitEventFor(g *workflow.Graph, stepID string) string {
	if g == nil || stepID == "" {
		return ""
	}
	for _, n := range g.Flow {
		if n.ID == stepID && n.Wait != "" {
			return n.Wait
		}
	}
	return ""
}

// waitingStep reports which step a run is parked on ("" when it is not parked).
func (s *Server) waitingStep(runID string) string {
	row, ok, err := s.Store.GetWorkflowRun(runID)
	if err != nil || !ok {
		return ""
	}
	return row.WaitingStep
}

// visibleRun loads a workflow run the caller is allowed to see. A run belonging
// to another tenant answers 404, never 403: a 403 would confirm the id exists.
func (s *Server) visibleRun(r *http.Request, runID string) (store.WorkflowRun, bool) {
	row, ok, err := s.Store.GetWorkflowRun(runID)
	if err != nil || !ok {
		return store.WorkflowRun{}, false
	}
	if caller := s.callerTenant(r); row.Tenant != "" && caller != "" && row.Tenant != caller {
		return store.WorkflowRun{}, false
	}
	return row, true
}

func (s *Server) listWorkflowRuns(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		http.Error(w, "workflow engine not configured", http.StatusServiceUnavailable)
		return
	}
	runs, err := s.Store.ListWorkflowRuns(store.WorkflowRunFilter{
		Workflow: r.URL.Query().Get("workflow"),
		Status:   r.URL.Query().Get("status"),
		Tenant:   s.callerTenant(r),
		Limit:    100,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if runs == nil {
		runs = []store.WorkflowRun{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) getWorkflowRun(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		http.Error(w, "workflow engine not configured", http.StatusServiceUnavailable)
		return
	}
	row, ok := s.visibleRun(r, r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	steps, err := s.Store.WorkflowSteps(row.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if steps == nil {
		steps = []store.WorkflowStep{}
	}
	body := map[string]any{"run": row, "steps": steps}
	// "Waiting for event X" is a state the API states outright, so a client never
	// has to infer a suspension from a missing result.
	if row.Status == string(workflow.RunSuspended) {
		body["suspended"] = true
		body["waiting_for"] = row.WaitingStep
		// The event name is what /resume matches on; a client must not have to
		// guess it from the step id.
		if g, ok := s.Workflows.Get(row.Workflow); ok {
			body["waiting_event"] = waitEventFor(g, row.WaitingStep)
		}
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) streamWorkflowRun(w http.ResponseWriter, r *http.Request) {
	if s.Streams == nil || s.Store == nil {
		http.Error(w, "workflow engine not configured", http.StatusServiceUnavailable)
		return
	}
	runID := r.PathValue("id")
	if _, ok := s.visibleRun(r, runID); !ok {
		http.NotFound(w, r)
		return
	}
	run, ok := s.Streams.Get(runID)
	if !ok {
		// The run is durable but this process holds no live stream for it (it was
		// started elsewhere, or before a restart). The run record is the answer.
		http.Error(w, "no live stream for this run: read /api/workflow-runs/"+runID, http.StatusNotFound)
		return
	}
	after, err := stream.ParseLastEventID(r.Header.Get("Last-Event-ID"))
	if err != nil {
		http.Error(w, "bad Last-Event-ID", http.StatusBadRequest)
		return
	}
	s.serveSSE(w, r, run, after)
}

type resumeRequest struct {
	Event   string         `json:"event"`
	Payload map[string]any `json:"payload"`
}

// resumeWorkflowRun delivers an event to a suspended run and continues it. The
// answer is 202 + run id: the continuation is asynchronous and observable on the
// run stream, which is also what a webhook-driven resume needs (task 7.6).
func (s *Server) resumeWorkflowRun(w http.ResponseWriter, r *http.Request) {
	if !s.workflowsReady(w) {
		return
	}
	var req resumeRequest
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, "body must be JSON with an event name", http.StatusBadRequest)
		return
	}
	if req.Event == "" {
		http.Error(w, "event is required (the wait step's event name)", http.StatusBadRequest)
		return
	}
	runID, status, reason := s.resume(r, req.Event, req.Payload, r.PathValue("id"))
	switch status {
	case http.StatusBadRequest:
		http.Error(w, reason, http.StatusBadRequest)
	case http.StatusAccepted:
		writeJSON(w, http.StatusAccepted, map[string]any{
			"run_id": runID,
			"status": "resuming",
			"stream": "/api/workflow-runs/" + runID + "/stream",
		})
	case http.StatusConflict:
		http.Error(w, "run is not suspended", http.StatusConflict)
	default:
		http.NotFound(w, r)
	}
}

// resume is the shared rail behind the resume route and webhook resume routes.
// It returns the run id and the HTTP status the caller should answer with.
func (s *Server) resume(r *http.Request, event string, payload map[string]any, runID string) (string, int, string) {
	row, ok := s.visibleRun(r, runID)
	if !ok {
		return runID, http.StatusNotFound, ""
	}
	if row.Status != string(workflow.RunSuspended) {
		return runID, http.StatusConflict, ""
	}
	g, ok := s.Workflows.Get(row.Workflow)
	if !ok {
		// The run is durable but its definition is no longer loaded; there is
		// nothing to continue, and the run id must not become an oracle.
		return runID, http.StatusNotFound, ""
	}
	// Refuse an event the parked step does not listen for. Accepting it would
	// return 202, deliver nothing, and leave the run suspended with no error
	// anywhere — the worst failure mode available.
	if want := waitEventFor(g, row.WaitingStep); want != "" && event != want {
		return runID, http.StatusBadRequest, fmt.Sprintf(
			"run %s is parked at step %q waiting for event %q, not %q", runID, row.WaitingStep, want, event)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	// A resume opens a new stream SEGMENT under the same run id: ids restart at 1
	// and Last-Event-ID resumes within the current segment. The previous segment
	// was closed by its terminal `done` event and is immutable.
	run := s.Streams.Create(runID)
	ctx := context.WithoutCancel(r.Context())
	go s.driveWorkflow(ctx, g, runID, run, func() (map[string]map[string]any, error) {
		return s.Engine.ResumeEvent(ctx, g, runID, event, payload)
	})
	return runID, http.StatusAccepted, ""
}

// callerTenant is the authenticated tenant ("" in dev mode, where there is no
// identity to scope by).
func (s *Server) callerTenant(r *http.Request) string {
	return authz.TenantFrom(r.Context())
}
