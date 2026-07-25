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
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/store"
	"github.com/muthuishere/agentic-nexus/internal/stream"
)

// Server wires the platform API.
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
	Logf        func(format string, args ...any)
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
	mux.Handle("POST /api/agents/{name}/runs", s.auth(authz.ScopeRun, true, http.HandlerFunc(s.startRun)))
	mux.Handle("GET /api/runs", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listRuns)))
	mux.Handle("GET /api/runs/{id}", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.getRun)))
	mux.Handle("GET /api/runs/{id}/stream", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.streamRun)))
	mux.Handle("GET /api/schedules", s.auth(authz.ScopeRead, false, http.HandlerFunc(s.listSchedules)))
	mux.Handle("POST /api/schedules", s.auth(authz.ScopeWrite, false, http.HandlerFunc(s.createSchedule)))
	mux.Handle("DELETE /api/schedules/{id}", s.auth(authz.ScopeWrite, false, http.HandlerFunc(s.deleteSchedule)))

	// A2A/MCP passthrough (toolnexus Toolkit.Serve on loopback).
	proxy := s.passthroughHandler()
	mux.Handle("/.well-known/agent-card.json", proxy)
	mux.Handle("POST /mcp", proxy)
	mux.Handle("POST /a2a", proxy)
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
	return agentSummary{Name: m.Name, Does: m.Does, Model: m.Model.Name, Provider: m.Model.Provider, Grounding: g}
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

type runRequest struct {
	Prompt string `json:"prompt"`
}

// startRun launches the run and streams its events as SSE until done.
func (s *Server) startRun(w http.ResponseWriter, r *http.Request) {
	e, ok := s.Registry.Get(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var req runRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Prompt == "" {
		http.Error(w, "body must be JSON with a non-empty prompt", http.StatusBadRequest)
		return
	}
	runID := executor.NewRunID()
	run := s.Streams.Create(runID)

	go func() {
		outcome, err := s.Executor.Execute(r.Context(), e, runID, req.Prompt, func(ev executor.Event) {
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
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "scores": scores})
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

// serveSSE frames a run's events (replay after cursor, then live tail).
func (s *Server) serveSSE(w http.ResponseWriter, r *http.Request, run *stream.Run, after uint64) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	replay, live, cancel := run.Subscribe(after)
	defer cancel()
	for _, ev := range replay {
		stream.WriteSSE(w, ev)
	}
	flusher.Flush()
	if live == nil {
		return
	}
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-live:
			if !ok {
				return
			}
			stream.WriteSSE(w, ev)
			flusher.Flush()
		}
	}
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
