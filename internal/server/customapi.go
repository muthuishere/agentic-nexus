package server

// Folder-declared custom routes (tasks 7.5 + 7.6, design D7).
//
// A folder may declare `api:` entries; the platform mounts them under the
// RESERVED `/x/<folder>/<path>` namespace. Three rules make that safe:
//
//  1. the mount point is computed, never taken from the manifest — a declared
//     path is validated at parse time AND re-validated here against the folder's
//     namespace, so no route can shadow a platform route or escape its prefix;
//  2. a conflict (an unsafe namespace, a pattern another folder already claimed)
//     fails THAT folder and is reported, leaving every other folder mounted —
//     the same isolation a broken agent folder gets;
//  3. every route declares its auth: `token` (existing scopes + per-agent ACLs),
//     `webhook` (shared-secret HMAC verified BEFORE any run starts, secret read
//     from an env var NAME), or `public` (explicit opt-in, rate-limited).

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/stream"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// CustomNamespace is the one reserved prefix folder routes may mount under.
const CustomNamespace = "/x"

// SignatureHeader carries the webhook HMAC. The value is "sha256=<hex>" (bare
// hex is also accepted) over the exact request body.
const SignatureHeader = "X-Nexus-Signature"

// DefaultPublicRate is the per-minute cap applied to a public route that does
// not name its own. Public means unauthenticated, so it is never unlimited.
const DefaultPublicRate = 60

// maxCustomBody bounds a custom route's request body.
const maxCustomBody = 4 << 20

// CustomRoute is one mounted folder route.
type CustomRoute struct {
	// Pattern is the net/http route pattern ("POST /x/support/ask").
	Pattern string `json:"pattern"`
	Method  string `json:"method"`
	Path    string `json:"path"`
	// Folder is the agent folder that declared the route.
	Folder   string           `json:"folder"`
	Target   string           `json:"target"`
	Auth     manifest.APIAuth `json:"auth"`
	Async    bool             `json:"async"`
	decl     manifest.APIRoute
	rateWant int
}

// RouteError is a folder whose routes could not be mounted.
type RouteError struct {
	Folder string `json:"folder"`
	Dir    string `json:"dir,omitempty"`
	Error  string `json:"error"`
}

// mountPoint computes and re-validates a route's mount pattern. Validation here
// is deliberately redundant with manifest parsing: this is the function that
// hands a string to the mux, so this is where "cannot escape the namespace" has
// to be true.
func mountPoint(folder string, r manifest.APIRoute) (string, error) {
	if folder == "" || strings.ContainsAny(folder, "/\\%{} \t") || strings.Contains(folder, "..") {
		return "", fmt.Errorf("folder name %q cannot be a route namespace", folder)
	}
	base := CustomNamespace + "/" + folder
	if !strings.HasPrefix(r.Path, "/") || strings.Contains(r.Path, "..") {
		return "", fmt.Errorf("route path %q is not a rooted, traversal-free path", r.Path)
	}
	full := base + r.Path
	if path.Clean(full) != full {
		return "", fmt.Errorf("route %q does not clean to itself (want %q)", full, path.Clean(full))
	}
	if !strings.HasPrefix(full, base+"/") {
		return "", fmt.Errorf("route %q escapes the folder namespace %q", full, base)
	}
	if r.Method == "" {
		return "", fmt.Errorf("route %q has no method", full)
	}
	return r.Method + " " + full, nil
}

// CustomRoutes computes the mountable route table plus the folders that failed.
// It is a pure function of the current registry state, so calling it twice
// reports the same thing twice — the route table never accumulates.
func (s *Server) CustomRoutes() ([]CustomRoute, []RouteError) {
	if s.Registry == nil {
		return nil, nil
	}
	return routeTable(s.Registry.Agents())
}

// routeTable is the pure core of CustomRoutes: entries in, mountable routes and
// per-folder failures out. Pure so the conflict rules are testable without a
// filesystem or a mux.
func routeTable(entries []*discovery.Entry) ([]CustomRoute, []RouteError) {
	var mounted []CustomRoute
	var errs []RouteError
	claimed := map[string]string{}
	for _, e := range entries {
		if e.Manifest == nil || len(e.Manifest.API) == 0 {
			continue
		}
		folder := e.Name
		routes := make([]CustomRoute, 0, len(e.Manifest.API))
		var failure error
		for _, decl := range e.Manifest.API {
			pattern, err := mountPoint(folder, decl)
			if err != nil {
				failure = err
				break
			}
			if owner, dup := claimed[pattern]; dup {
				failure = fmt.Errorf("route %q is already mounted by folder %q", pattern, owner)
				break
			}
			target := decl.Agent
			if decl.Workflow != "" {
				target = "workflow:" + decl.Workflow
				if decl.Event != "" {
					target += " (resume " + decl.Event + ")"
				}
			}
			routes = append(routes, CustomRoute{
				Pattern: pattern, Method: decl.Method, Path: decl.Path,
				Folder: folder, Target: target, Auth: decl.Auth, Async: decl.Async,
				decl: decl, rateWant: decl.RatePerMinute,
			})
		}
		if failure != nil {
			// The whole folder fails: a folder with one bad route is a folder whose
			// author has not seen the error yet, and mounting the rest would hide it.
			errs = append(errs, RouteError{Folder: folder, Dir: e.Dir, Error: failure.Error()})
			continue
		}
		for _, rt := range routes {
			claimed[rt.Pattern] = folder
			mounted = append(mounted, rt)
		}
	}
	return mounted, errs
}

// mountCustomRoutes attaches the computed table to the mux.
func (s *Server) mountCustomRoutes(mux *http.ServeMux) {
	routes, errs := s.CustomRoutes()
	for _, e := range errs {
		s.logf("custom api: folder %s mounted no routes: %s", e.Folder, e.Error)
	}
	for _, rt := range routes {
		mux.Handle(rt.Pattern, s.customRouteHandler(rt))
	}
}

// listRoutes reports the mounted custom routes AND the folders that failed, so a
// conflict is visible over the API and not only in the log.
func (s *Server) listRoutes(w http.ResponseWriter, r *http.Request) {
	routes, errs := s.CustomRoutes()
	if routes == nil {
		routes = []CustomRoute{}
	}
	if errs == nil {
		errs = []RouteError{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"routes": routes, "errors": errs})
}

// customRouteHandler builds the handler for one route: auth by declared mode,
// then dispatch to an agent run, a workflow run, or a workflow resume.
func (s *Server) customRouteHandler(rt CustomRoute) http.Handler {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCustomBody))
		if err != nil {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		switch rt.decl.Auth {
		case manifest.APIAuthWebhook:
			// Verified BEFORE anything else happens: an unverified webhook must
			// never cost a token, a run row, or a provider call.
			if code, msg := s.verifyWebhook(rt, r, body); code != 0 {
				http.Error(w, msg, code)
				return
			}
		case manifest.APIAuthPublic:
			if !s.allowPublic(rt, r) {
				w.Header().Set("Retry-After", "60")
				http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
		default:
			// Token mode: the middleware already checked the scope; the per-agent
			// ACL is checked here because the folder is a literal path segment,
			// not a {name} wildcard the middleware could read.
			if !s.DevMode {
				id, ok := authz.IdentityFrom(r.Context())
				if !ok {
					http.Error(w, "missing bearer token", http.StatusUnauthorized)
					return
				}
				if !id.Token.AllowsAgent(rt.Folder) {
					http.Error(w, "agent not permitted for this token", http.StatusForbidden)
					return
				}
			}
		}
		s.dispatchCustomRoute(w, r, rt, body)
	})
	if rt.decl.Auth == manifest.APIAuthToken {
		return s.auth(authz.ScopeRun, false, h)
	}
	return h
}

// verifyWebhook checks the HMAC signature. It returns (0, "") on success, or the
// HTTP status and message to answer with. The secret is read from the env var
// NAME the manifest declared; neither the name nor the value is ever logged.
func (s *Server) verifyWebhook(rt CustomRoute, r *http.Request, body []byte) (int, string) {
	secret := s.getenv(rt.decl.SecretEnv)
	if secret == "" {
		// A misconfigured server must not silently accept unsigned webhooks.
		s.logf("custom api: route %s cannot verify webhooks (its secret env var is unset)", rt.Pattern)
		return http.StatusServiceUnavailable, "webhook secret not configured"
	}
	provided := r.Header.Get(SignatureHeader)
	if provided == "" {
		return http.StatusUnauthorized, "missing " + SignatureHeader
	}
	provided = strings.TrimPrefix(provided, "sha256=")
	want := signBody(secret, body)
	// Constant-time on the decoded bytes: comparing hex strings with == leaks a
	// prefix length, and a hex decode error must not distinguish "malformed" from
	// "wrong" either.
	got, err := hex.DecodeString(provided)
	if err != nil || !hmac.Equal(got, want) {
		return http.StatusUnauthorized, "signature verification failed"
	}
	return 0, ""
}

// signBody is the HMAC-SHA256 of the exact request body under the shared secret.
func signBody(secret string, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return mac.Sum(nil)
}

// Sign renders the signature header value for a body — the helper a caller (or a
// test) uses so the wire format lives in exactly one place.
func Sign(secret string, body []byte) string {
	return "sha256=" + hex.EncodeToString(signBody(secret, body))
}

func (s *Server) getenv(name string) string {
	if s.Getenv != nil {
		return s.Getenv(name)
	}
	return os.Getenv(name)
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// dispatchCustomRoute turns a verified request into a run.
func (s *Server) dispatchCustomRoute(w http.ResponseWriter, r *http.Request, rt CustomRoute, body []byte) {
	payload := map[string]any{}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			http.Error(w, "body must be a JSON object", http.StatusBadRequest)
			return
		}
	}
	switch {
	case rt.decl.Workflow != "" && rt.decl.Event != "":
		s.customResume(w, r, rt, payload)
	case rt.decl.Workflow != "":
		s.customWorkflowRun(w, r, rt, payload)
	default:
		s.customAgentRun(w, r, rt, payload)
	}
}

// asyncRoute reports whether this route answers 202 instead of the outcome. A
// webhook is always async: the sender is a machine with a short timeout, and it
// must not be held open for an agent turn.
func (rt CustomRoute) asyncRoute() bool {
	return rt.decl.Async || rt.decl.Auth == manifest.APIAuthWebhook
}

// customResume delivers a webhook/HTTP event to a suspended workflow run
// (task 7.6). The run id comes from the body or the query string.
func (s *Server) customResume(w http.ResponseWriter, r *http.Request, rt CustomRoute, payload map[string]any) {
	if !s.workflowsReady(w) {
		return
	}
	runID, _ := payload["run_id"].(string)
	if runID == "" {
		runID = r.URL.Query().Get("run")
	}
	if runID == "" {
		http.Error(w, "run_id is required to resume a suspended run", http.StatusBadRequest)
		return
	}
	if _, ok := s.Workflows.Get(rt.decl.Workflow); !ok {
		http.NotFound(w, r)
		return
	}
	id, status, _ := s.resume(r, rt.decl.Event, payload, runID)
	switch status {
	case http.StatusAccepted:
		writeJSON(w, http.StatusAccepted, map[string]any{
			"run_id": id,
			"status": "resuming",
			"event":  rt.decl.Event,
			"stream": "/api/workflow-runs/" + id + "/stream",
		})
	case http.StatusConflict:
		http.Error(w, "run is not suspended", http.StatusConflict)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) customWorkflowRun(w http.ResponseWriter, r *http.Request, rt CustomRoute, payload map[string]any) {
	if !s.workflowsReady(w) {
		return
	}
	g, ok := s.Workflows.Get(rt.decl.Workflow)
	if !ok {
		http.NotFound(w, r)
		return
	}
	runID := executor.NewRunID()
	run := s.Streams.Create(runID)
	ctx := context.WithoutCancel(r.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.driveWorkflow(ctx, g, runID, run, func() (map[string]map[string]any, error) {
			return s.Engine.Start(ctx, g, runID, payload)
		})
	}()

	if rt.asyncRoute() {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"run_id": runID, "workflow": g.Name, "status": "accepted",
			"stream": "/api/workflow-runs/" + runID + "/stream",
		})
		return
	}
	<-done
	row, found, err := s.Store.GetWorkflowRun(runID)
	if err != nil || !found {
		writeJSON(w, http.StatusOK, map[string]any{"run_id": runID, "workflow": g.Name})
		return
	}
	out := map[string]any{"run_id": runID, "workflow": g.Name, "status": row.Status}
	if row.Status == string(workflow.RunSuspended) {
		out["waiting_for"] = row.WaitingStep
		if g, ok := s.Workflows.Get(row.Workflow); ok {
			out["waiting_event"] = waitEventFor(g, row.WaitingStep)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) customAgentRun(w http.ResponseWriter, r *http.Request, rt CustomRoute, payload map[string]any) {
	if s.Registry == nil || s.Executor == nil || s.Streams == nil {
		http.Error(w, "agent runs not configured", http.StatusServiceUnavailable)
		return
	}
	entry, ok := s.Registry.Get(rt.decl.Agent)
	if !ok {
		http.NotFound(w, r)
		return
	}
	prompt, _ := payload["prompt"].(string)
	if prompt == "" {
		http.Error(w, "body must be JSON with a non-empty prompt", http.StatusBadRequest)
		return
	}
	// Request-context DI (task 7.4): the effective configuration for THIS run.
	// Resolved extra instructions are prepended to the prompt, which is the only
	// layer the M0 executor can currently take per run; the rest of the spec is
	// reported so a caller can see what was resolved and what was refused.
	spec := s.resolveRun(r, entry, overridesFrom(r, payload))
	if spec.Instructions != "" {
		prompt = spec.Instructions + "\n\n" + prompt
	}

	runID := executor.NewRunID()
	if rt.asyncRoute() {
		ctx := context.WithoutCancel(r.Context())
		s.launchAgentRun(ctx, entry, runID, prompt)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"run_id": runID, "agent": entry.Name, "status": "accepted",
			"stream":   "/api/runs/" + runID + "/stream",
			"resolved": spec,
		})
		return
	}
	outcome, err := s.Executor.Execute(r.Context(), entry, runID, prompt, nil)
	if err != nil {
		s.logf("custom route %s run %s: %v", rt.Pattern, runID, err)
		writeJSON(w, http.StatusBadGateway, map[string]any{"run_id": runID, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": outcome, "resolved": spec})
}

// launchAgentRun starts an agent run in the background on its own stream, so an
// async route's 202 is immediately followed by an observable run.
func (s *Server) launchAgentRun(ctx context.Context, entry *discovery.Entry, runID, prompt string) *stream.Run {
	run := s.Streams.Create(runID)
	go func() {
		outcome, err := s.Executor.Execute(ctx, entry, runID, prompt, func(ev executor.Event) {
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
	return run
}

// ---- public-route rate limiting ----

type rateLimiters struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
}

// tokenBucket is a per-(route, client) leaky bucket: burst = one minute's
// allowance, refilled continuously.
type tokenBucket struct {
	tokens float64
	last   time.Time
}

func (s *Server) allowPublic(rt CustomRoute, r *http.Request) bool {
	perMinute := rt.rateWant
	if perMinute <= 0 {
		perMinute = DefaultPublicRate
	}
	s.limitersOnce.Do(func() { s.limiters = &rateLimiters{buckets: map[string]*tokenBucket{}} })
	key := rt.Pattern + "|" + clientIP(r)
	now := s.now()

	s.limiters.mu.Lock()
	defer s.limiters.mu.Unlock()
	b, ok := s.limiters.buckets[key]
	if !ok {
		b = &tokenBucket{tokens: float64(perMinute), last: now}
		s.limiters.buckets[key] = b
	}
	refill := now.Sub(b.last).Minutes() * float64(perMinute)
	if refill > 0 {
		b.tokens += refill
		if b.tokens > float64(perMinute) {
			b.tokens = float64(perMinute)
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// clientIP identifies the caller for rate-limiting purposes. Only the socket
// peer is trusted: X-Forwarded-For is caller-controlled, so honoring it would
// let one client mint unlimited identities.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
