// Package server is the platform HTTP layer (ADR 0001 decision 3): stdlib
// net/http REST+SSE over the discovered agents, runs history, schedules, and
// an A2A/MCP passthrough that WRAPS toolnexus Toolkit.Serve (reverse proxy to
// a loopback-bound toolnexus server — never a reimplementation).
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/gateway"
	"github.com/muthuishere/agentic-nexus/internal/hub"
	"github.com/muthuishere/agentic-nexus/internal/obs"
	"github.com/muthuishere/agentic-nexus/internal/selfext"
	"github.com/muthuishere/agentic-nexus/internal/steps"
	"github.com/muthuishere/agentic-nexus/internal/store"
	"github.com/muthuishere/agentic-nexus/internal/stream"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// Server wires the platform API.
//
// Every field beyond the M0 core is optional: a zero value means the feature it
// enables is simply not mounted or answers 503. That is deliberate — the CLI
// wires these in stages, and a half-wired server must degrade, never panic.
type Server struct {
	Registry *discovery.Registry
	Executor *executor.Executor
	Store    *store.Store
	Streams  *stream.Registry
	Tokens   *authz.Store
	// DevMode disables auth (loopback dev only — serve mode requires tokens).
	DevMode bool
	// Passthrough is the base URL of the loopback toolnexus Serve instance
	// ("" ⇒ passthrough routes 503).
	Passthrough string

	// ---- M1 ----

	// Workflows is the compiled workflow set (nil ⇒ workflow routes 503).
	Workflows *workflow.Registry
	// Engine executes workflow graphs durably (nil ⇒ workflow routes 503).
	Engine *workflow.Engine
	// Steps is the step invoker the engine runs on. The server does not call it
	// directly; it is held here so one place owns the whole workflow wiring.
	Steps *steps.Runner

	// Hub, when non-nil, puts this server in HUB MODE: the enrollment, ingest
	// and fleet routes are mounted. Nil ⇒ those routes do not exist at all and
	// the rest of the API is untouched (ADR 0002 — the hub is a role a node
	// takes on, not a separate binary).
	Hub *hub.Hub

	// Gateway, when non-nil, mounts the LLM gateway's dialect endpoints
	// (ADR 0002 decision 1). It brings its own auth: the gateway enforces the
	// caller's scope, model allowlist and budget itself.
	Gateway *gateway.Gateway

	// Metrics serves the Prometheus page (nil ⇒ /metrics 503).
	Metrics *obs.Metrics
	// MetricsPublic exposes /metrics without a token. Off by default: the page
	// carries tenant, agent and token-id labels, so it is read-scoped until an
	// operator explicitly opts out.
	MetricsPublic bool

	// ---- M2 ----

	// Dashboard mounts the embedded React UI at "/" (task 1.3). False ⇒ NO
	// dashboard routes exist at all: an unknown path falls through to the mux's
	// own 404 exactly as it did before M2.
	Dashboard bool
	// DashboardFS overrides the embedded asset tree (nil ⇒ internal/web's
	// embedded bundle). Used by tests and by an operator serving a bundle from
	// disk during UI development.
	DashboardFS fs.FS
	// DashboardCSP overrides the Content-Security-Policy on HTML responses
	// ("" ⇒ web.DefaultCSP, web.CSPOff ⇒ none).
	DashboardCSP string
	// Version is the binary version reported by /api/capabilities ("" ⇒ omitted).
	Version string

	// SelfExt owns the managed agents/ and wiki/ trees. Non-nil mounts the agent
	// FOLDER write routes (ADR 0001 decision 2: the folders are the one source of
	// truth, so a dashboard write is a folder write). Nil ⇒ those routes answer
	// 503 rather than pretend a folder was written.
	SelfExt *selfext.Manager

	// Policies is the per-tenant policy layer of request-context DI (design D5).
	Policies map[string]TenantPolicy
	// Defaults is the platform floor of that same resolution.
	Defaults RunDefaults

	// Getenv resolves webhook shared secrets by env var NAME (nil ⇒ os.Getenv).
	// A secret VALUE never appears in a manifest, a log, or this struct.
	Getenv func(string) string
	// Now is injectable for the public-route rate limiter (nil ⇒ time.Now).
	Now func() time.Time

	Logf func(format string, args ...any)

	// limiters holds one token bucket per public custom route.
	limitersOnce sync.Once
	limiters     *rateLimiters
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// auth wraps h with the authz middleware unless dev mode is on.
func (s *Server) auth(scope authz.Scope, agentFromPath bool, h http.Handler) http.Handler {
	if s.DevMode {
		return h
	}
	return authz.Authorize(s.Tokens, scope, agentFromPath)(h)
}

// ErrNoTokens is why serve mode refuses to start with an empty token store:
// an unauthenticated API that holds provider keys is the one configuration we
// never let happen by accident (ADR 0002 consequences).
var ErrNoTokens = errors.New("no API tokens configured: serve mode requires at least one token (use dev mode on loopback for local work)")

// Validate checks the preconditions for serving on addr. Dev mode trades auth
// for convenience, so it is allowed only when bound to loopback.
func (s *Server) Validate(addr string) error {
	if s.DevMode {
		if !isLoopback(addr) {
			return fmt.Errorf("dev mode bypasses auth and may only bind loopback, got %q", addr)
		}
		return nil
	}
	if s.Tokens == nil || s.Tokens.Len() == 0 {
		return ErrNoTokens
	}
	return nil
}

// Serve validates, binds addr, then serves until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, addr string) error {
	if err := s.Validate(addr); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener validates the listener's address, then serves on it until ctx
// is cancelled. Callers that need the bound port (tests, `--port 0`) listen
// themselves and use this.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	if err := s.Validate(ln.Addr().String()); err != nil {
		ln.Close()
		return err
	}
	addr := ln.Addr().String()
	srv := &http.Server{Handler: s.Handler()}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	s.logf("agentic-nexus serving on %s (dev=%v)", addr, s.DevMode)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// isLoopback reports whether addr binds only the loopback interface. An empty
// or wildcard host binds every interface and is therefore not loopback.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	switch host {
	case "localhost":
		return true
	case "", "*":
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Handler builds the full route table.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.Handle("GET /api/agents", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listAgents)))
	mux.Handle("GET /api/agents/{name}", s.auth(authz.ScopeRead, true, http.HandlerFunc(s.getAgent)))
	// Agent FOLDER writes (M2 task 2.8 support): write-scoped, and refused for a
	// folder that declares `managed: code`. See agentwrite.go.
	mux.Handle("POST /api/agents", s.auth(authz.ScopeWrite, false, http.HandlerFunc(s.createAgent)))
	mux.Handle("PUT /api/agents/{name}", s.auth(authz.ScopeWrite, true, http.HandlerFunc(s.editAgent)))
	// The raw manifest is a READ: an editor must start a round-trip from the real
	// bytes, or a save silently drops every key the parsed summary omits.
	mux.Handle("GET /api/agents/{name}/manifest", s.auth(authz.ScopeRead, true, http.HandlerFunc(s.rawManifest)))
	mux.Handle("POST /api/agents/{name}/runs", s.auth(authz.ScopeRun, true, http.HandlerFunc(s.startRun)))
	mux.Handle("GET /api/runs", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listRuns)))
	mux.Handle("GET /api/runs/{id}", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.getRun)))
	mux.Handle("GET /api/runs/{id}/stream", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.streamRun)))
	mux.Handle("GET /api/schedules", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listSchedules)))
	mux.Handle("POST /api/schedules", s.auth(authz.ScopeWrite, false, http.HandlerFunc(s.createSchedule)))
	mux.Handle("DELETE /api/schedules/{id}", s.auth(authz.ScopeWrite, false, http.HandlerFunc(s.deleteSchedule)))

	// Workflow API (task 7.1). Definitions are read-scoped; starting or
	// resuming a run is run-scoped, exactly like an agent run.
	mux.Handle("GET /api/workflows", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listWorkflows)))
	mux.Handle("GET /api/workflows/{name}", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.getWorkflow)))
	mux.Handle("POST /api/workflows/{name}/runs", s.auth(authz.ScopeRun, false, http.HandlerFunc(s.startWorkflowRun)))
	mux.Handle("GET /api/workflow-runs", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listWorkflowRuns)))
	mux.Handle("GET /api/workflow-runs/{id}", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.getWorkflowRun)))
	mux.Handle("GET /api/workflow-runs/{id}/stream", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.streamWorkflowRun)))
	mux.Handle("POST /api/workflow-runs/{id}/resume", s.auth(authz.ScopeRun, false, http.HandlerFunc(s.resumeWorkflowRun)))

	// Cost ledger API (M2): the ops view's numbers. Read-scoped, tenant-scoped,
	// and the `by/{dimension}` set is closed — see cost.go.
	mux.Handle("GET /api/cost", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listCost)))
	mux.Handle("GET /api/cost/by/{dimension}", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.costByDimension)))
	mux.Handle("GET /api/cost/budgets", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listBudgets)))

	mux.Handle("GET /api/routes", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listRoutes)))

	// Capability report (task 1.4): read-scoped like every other read route.
	mux.Handle("GET /api/capabilities", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.capabilities)))

	// Metrics (task 7.3): read-scoped unless an operator opts into public.
	mux.Handle("GET /metrics", s.metricsHandler())

	// Folder-declared custom routes (task 7.5) under the reserved namespace.
	s.mountCustomRoutes(mux)

	// Hub mode (task 7.2). The hub owns its own auth: enrollment presents an
	// enrollment secret or a per-node token, and fleet reads carry a platform
	// token whose tenant scopes the response — so these handlers are mounted as
	// they come, NOT wrapped in s.auth, which would demand a platform token for
	// an enrollment call that by definition does not have one yet.
	if s.Hub != nil {
		for pattern, h := range s.Hub.Routes() {
			mux.Handle(pattern, h)
		}
	}

	// LLM gateway (ADR 0002 decision 1): mounts its own dialect prefixes.
	if s.Gateway != nil {
		s.Gateway.Mount(mux)
	}

	// A2A/MCP passthrough (toolnexus Toolkit.Serve on loopback).
	proxy := s.passthroughHandler()
	mux.Handle("/.well-known/agent-card.json", proxy)
	mux.Handle("POST /mcp", proxy)
	mux.Handle("POST /a2a", proxy)

	// Embedded dashboard (task 1.3), mounted LAST and at the widest pattern so
	// every route above wins the match. It is served WITHOUT a token: the shell
	// has to load before a user can present one, and it contains no data — every
	// byte it then reads comes from an authenticated API call. The handler
	// itself refuses the API namespaces, so a mis-typed API path still 404s as
	// an API path instead of quietly returning HTML.
	//
	// The pattern is method-less on purpose: a method-qualified "GET /" is
	// REJECTED by net/http as conflicting with the method-less
	// "/.well-known/agent-card.json" above. The handler does the method check
	// itself (GET/HEAD serve, anything else 405) after the API-namespace check.
	if s.Dashboard {
		mux.Handle("/", s.dashboardHandler())
	}
	return mux
}

func (s *Server) passthroughHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Passthrough == "" {
			http.Error(w, "A2A/MCP passthrough not running", http.StatusServiceUnavailable)
			return
		}
		target, err := url.Parse(s.Passthrough)
		if err != nil {
			http.Error(w, "bad passthrough target", http.StatusInternalServerError)
			return
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		if r.URL.Path == "/a2a" {
			r.URL.Path = "/" // toolnexus serves A2A JSON-RPC at root
		}
		proxy.ServeHTTP(w, r)
	})
}

// ---- agents ----

type agentSummary struct {
	Name      string   `json:"name"`
	Does      string   `json:"does"`
	Model     string   `json:"model,omitempty"`
	Provider  string   `json:"provider,omitempty"`
	Grounding []string `json:"grounding,omitempty"`
	// Managed is the folder's ownership label from `managed:` ("" ⇒ not declared).
	Managed string `json:"managed,omitempty"`
	// Editable is ALWAYS present: a UI must not have to know what an absent
	// `managed:` key defaults to in order to decide whether to show edit controls.
	Editable bool `json:"editable"`
}

func summarize(e *discovery.Entry) agentSummary {
	m := e.Manifest
	var g []string
	if m.Grounding.Docs {
		g = append(g, "docs")
	}
	if m.Grounding.Code != "" {
		g = append(g, "code")
	}
	return agentSummary{
		Name: m.Name, Does: m.Does, Model: m.Model.Name, Provider: m.Model.Provider,
		Grounding: g, Managed: string(m.Managed), Editable: m.Editable(),
	}
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	entries := s.Registry.Agents()
	out := make([]agentSummary, 0, len(entries))
	for _, e := range entries {
		out = append(out, summarize(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	e, ok := s.Registry.Get(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	m := e.Manifest
	writeJSON(w, http.StatusOK, map[string]any{
		"agent":      summarize(e),
		"dir":        e.Dir,
		"soul_files": e.Compiled.SoulFiles,
		"verify":     string(m.Grounding.Verify),
		"schedule":   m.Schedule,
	})
}

// ---- runs ----

// startRun launches the run and streams its events as SSE until done.
func (s *Server) startRun(w http.ResponseWriter, r *http.Request) {
	e, ok := s.Registry.Get(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var body map[string]any
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCustomBody)).Decode(&body); err != nil {
		http.Error(w, "body must be JSON with a non-empty prompt", http.StatusBadRequest)
		return
	}
	prompt, _ := body["prompt"].(string)
	if prompt == "" {
		http.Error(w, "body must be JSON with a non-empty prompt", http.StatusBadRequest)
		return
	}
	// Request-context DI (task 7.4): this run's effective configuration is
	// resolved from the caller's identity, not read off the folder. Extra
	// instructions are applied here; the rest of the spec is reported on the
	// stream so a caller sees what was resolved and what was refused.
	spec := s.resolveRun(r, e, overridesFrom(r, body))
	if spec.Instructions != "" {
		prompt = spec.Instructions + "\n\n" + prompt
	}

	runID := executor.NewRunID()
	run := s.Streams.Create(runID)
	for _, field := range spec.Refused {
		run.Publish(stream.EventStatus, "override refused (token lacks the "+string(OverrideScope)+" scope): "+field)
	}

	go func() {
		outcome, err := s.Executor.Execute(r.Context(), e, runID, prompt, func(ev executor.Event) {
			t := stream.EventStatus
			if ev.Type == "chunk" {
				t = stream.EventChunk
			}
			run.Publish(t, ev.Data)
		})
		if err != nil {
			s.logf("run %s: %v", runID, err)
			run.Publish(stream.EventStatus, "failed: "+err.Error())
		}
		raw, _ := json.Marshal(outcome)
		run.Publish(stream.EventDone, string(raw))
	}()

	w.Header().Set("X-Run-ID", runID)
	s.serveSSE(w, r, run, 0)
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	limit := 100
	f := store.RunFilter{
		Agent:  r.URL.Query().Get("agent"),
		Status: r.URL.Query().Get("status"),
		Limit:  limit,
	}
	runs, err := s.Store.ListRuns(f)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if runs == nil {
		runs = []store.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.Store.GetRun(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	scores, err := s.Store.ScoresByRun(run.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// The evidence the verdict was measured against (M2). A verdict without its
	// passages is an assertion; with them it is inspectable — which is the whole
	// point of an `unsupported` answer.
	sources, err := s.Store.RunSources(run.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"run": run, "scores": scores,
		"sources": sources.Sources, "sources_dropped": sources.Dropped,
	})
}

func (s *Server) streamRun(w http.ResponseWriter, r *http.Request) {
	run, ok := s.Streams.Get(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	after, err := stream.ParseLastEventID(r.Header.Get("Last-Event-ID"))
	if err != nil {
		http.Error(w, "bad Last-Event-ID", http.StatusBadRequest)
		return
	}
	s.serveSSE(w, r, run, after)
}

// serveSSE frames a run's events (replay after cursor, then live tail). Every
// SSE route in the platform goes through stream.Serve, so agent runs and
// workflow runs share one framer, one set of anti-buffering headers, and one
// heartbeat/reconnect policy.
func (s *Server) serveSSE(w http.ResponseWriter, r *http.Request, run *stream.Run, after uint64) {
	stream.Serve(w, r, run, after, stream.ServeOptions{})
}

// ---- schedules ----

type scheduleRequest struct {
	Agent  string `json:"agent"`
	Cron   string `json:"cron"`
	Prompt string `json:"prompt"`
}

func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	schedules, err := s.Store.ListSchedules(r.URL.Query().Get("agent"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if schedules == nil {
		schedules = []store.Schedule{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": schedules})
}

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	var req scheduleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad JSON body", http.StatusBadRequest)
		return
	}
	if req.Agent == "" || req.Prompt == "" {
		http.Error(w, "agent and prompt are required", http.StatusBadRequest)
		return
	}
	if _, ok := s.Registry.Get(req.Agent); !ok {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	sched, err := parseCron(req.Cron)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	id, err := s.Store.CreateSchedule(store.Schedule{
		Agent: req.Agent, Cron: req.Cron, Prompt: req.Prompt,
		Source: store.ScheduleSourceTool, NextRun: sched.Next(now), CreatedAt: now,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	var id int64
	if _, err := fmt.Sscanf(r.PathValue("id"), "%d", &id); err != nil {
		http.Error(w, "bad schedule id", http.StatusBadRequest)
		return
	}
	if err := s.Store.DeleteSchedule(id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
