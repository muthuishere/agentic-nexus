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
	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
	"github.com/muthuishere/agentic-nexus/internal/store"
	"github.com/muthuishere/agentic-nexus/internal/stream"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// fakeWebhookSecret is an obvious placeholder. A real shared secret only ever
// reaches the process through the env var NAME a manifest declares — never a
// literal in code, a test, or a comment.
const fakeWebhookSecret = "YOUR_SECRET_HERE"

const secretEnvName = "NEXUS_TEST_HOOK_SECRET"

// agent folders declaring custom routes.
const (
	supportManifest = `does: answers questions
api:
  - {path: /ask, method: POST, agent: support}
  - {path: /ask-async, agent: support, async: true}
  - {path: /hook, agent: support, auth: webhook, secretEnv: NEXUS_TEST_HOOK_SECRET}
  - {path: /open, agent: support, auth: public, ratePerMinute: 2}
  - {path: /nested/deep/ask, agent: support}
`
	flowsManifest = `does: runs flows
api:
  - {path: /start, workflow: ok}
  - {path: /start-async, workflow: ok, async: true}
  - {path: /approve, workflow: hitl, event: approval, auth: webhook, secretEnv: NEXUS_TEST_HOOK_SECRET}
`
	// A route that tries to climb out of its namespace never even parses, so the
	// folder fails at discovery and mounts nothing.
	escaperManifest = "does: tries to escape\napi:\n  - {path: /../api/agents, agent: escaper}\n"
)

// newAPIServer builds a server over the given agent folders, a fake LLM, the
// workflow layer, and a single all-scopes token — the same shape newTestServer
// builds, with folders the test controls.
func newAPIServer(t *testing.T, folders map[string]string) *Server {
	t.Helper()
	root := t.TempDir()
	for name, body := range folders {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SOUL.md"), []byte("Be brief.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := discovery.NewRegistry(root, nil)
	if _, _, _, err := reg.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}

	llm := httptest.NewServer(fakeLLM("Short answer."))
	t.Cleanup(llm.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	tokens := authz.NewStore()
	tokens.Put(authz.Token{Token: "t-admin", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeAdmin}, Agents: []string{"*"}})

	s := &Server{
		Registry: reg,
		Executor: &executor.Executor{Store: st, RunConfig: runtime.RunConfig{BaseURL: llm.URL, APIKey: "test"}},
		Store:    st,
		Streams:  stream.NewRegistry(),
		Tokens:   tokens,
		Getenv:   func(name string) string { return map[string]string{secretEnvName: fakeWebhookSecret}[name] },
		Logf:     func(string, ...any) {},
	}
	// The workflow fixtures call the "support" agent, which is the folder these
	// tests declare routes on.
	return withWorkflows(t, s, map[string]string{
		"ok.yaml":   strings.ReplaceAll(wfOK, "agent:helper", "agent:support"),
		"hitl.yaml": strings.ReplaceAll(wfHITL, "agent:helper", "agent:support"),
	})
}

func newCustomAPIServer(t *testing.T) *Server {
	t.Helper()
	return newAPIServer(t, map[string]string{"support": supportManifest, "flows": flowsManifest})
}

// signed issues a request with a valid webhook signature over its body.
func signed(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(SignatureHeader, Sign(fakeWebhookSecret, []byte(body)))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// ---- 7.5 namespace validation ----

func TestMountPointValidation(t *testing.T) {
	tests := []struct {
		name, folder string
		route        manifest.APIRoute
		want         string
		wantErr      string
	}{
		{"simple", "support", manifest.APIRoute{Path: "/ask", Method: "POST"}, "POST /x/support/ask", ""},
		{"nested", "support", manifest.APIRoute{Path: "/a/b/c", Method: "GET"}, "GET /x/support/a/b/c", ""},
		{"traversal", "support", manifest.APIRoute{Path: "/../api/agents", Method: "POST"}, "", ".."},
		{"deep traversal", "support", manifest.APIRoute{Path: "/a/../../metrics", Method: "POST"}, "", ".."},
		{"not rooted", "support", manifest.APIRoute{Path: "ask", Method: "POST"}, "", "rooted"},
		{"unclean", "support", manifest.APIRoute{Path: "/ask/", Method: "POST"}, "", "clean"},
		{"folder with a slash", "sup/port", manifest.APIRoute{Path: "/ask", Method: "POST"}, "", "namespace"},
		{"folder traversal", "..", manifest.APIRoute{Path: "/ask", Method: "POST"}, "", "namespace"},
		{"empty folder", "", manifest.APIRoute{Path: "/ask", Method: "POST"}, "", "namespace"},
		{"no method", "support", manifest.APIRoute{Path: "/ask"}, "", "method"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mountPoint(tc.folder, tc.route)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v (%q)", tc.wantErr, err, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
			// Whatever comes out is inside the namespace, always.
			if !strings.Contains(got, " "+CustomNamespace+"/") {
				t.Fatalf("pattern %q is not inside %q", got, CustomNamespace)
			}
		})
	}
}

// A conflict fails ONE folder, is reported, and leaves the others mounted.
func TestRouteTableIsolatesConflictingFolders(t *testing.T) {
	entry := func(name string, routes ...manifest.APIRoute) *discovery.Entry {
		return &discovery.Entry{Name: name, Dir: "/tmp/" + name,
			Manifest: &manifest.Manifest{Name: name, Does: "x", API: routes}}
	}
	ask := manifest.APIRoute{Path: "/ask", Method: "POST", Agent: "a", Auth: manifest.APIAuthToken}

	routes, errs := routeTable([]*discovery.Entry{
		entry("first", ask),
		// Same name is impossible after discovery's own conflict check, so this is
		// defence in depth: if two folders ever claim one pattern, the second one
		// loses and says so.
		entry("first", ask),
		entry("second", ask),
		entry("unsafe/name", ask),
		entry("noroutes"),
	})
	if len(routes) != 2 {
		t.Fatalf("want first + second mounted, got %+v", routes)
	}
	if routes[0].Pattern != "POST /x/first/ask" || routes[1].Pattern != "POST /x/second/ask" {
		t.Fatalf("mounted: %+v", routes)
	}
	if len(errs) != 2 {
		t.Fatalf("want two reported failures, got %+v", errs)
	}
	if !strings.Contains(errs[0].Error, "already mounted") || !strings.Contains(errs[1].Error, "namespace") {
		t.Fatalf("failures: %+v", errs)
	}
}

// The end-to-end version of the same rule: a folder whose declared path escapes
// the namespace fails at discovery and mounts nothing, and its neighbour works.
func TestEscapingFolderIsIsolatedAtDiscovery(t *testing.T) {
	s := newAPIServer(t, map[string]string{"support": supportManifest, "escaper": escaperManifest})

	if _, ok := s.Registry.Get("escaper"); ok {
		t.Fatal("a folder with an escaping route must not load")
	}
	errs := s.Registry.Errors()
	if len(errs) != 1 || !strings.Contains(errs[0].Dir, "escaper") {
		t.Fatalf("discovery did not report it: %+v", errs)
	}
	// Nothing was mounted for it, the platform route it aimed at is intact, and
	// the healthy folder still serves.
	if w := do(t, s, "POST", "/x/escaper/../api/agents", `{"prompt":"hi"}`, "t-admin"); w.Code == http.StatusOK {
		t.Fatalf("escaping route answered 200")
	}
	if w := do(t, s, "GET", "/api/agents", "", "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("platform route shadowed: %d", w.Code)
	}
	if w := do(t, s, "POST", "/x/support/ask", `{"prompt":"hi"}`, "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("healthy folder broken by its neighbour: %d %s", w.Code, w.Body.String())
	}
}

func TestRoutesAPIReportsMountedRoutes(t *testing.T) {
	s := newCustomAPIServer(t)
	body := decode(t, do(t, s, "GET", "/api/routes", "", "t-admin"))
	routes, _ := body["routes"].([]any)
	if len(routes) != 8 {
		t.Fatalf("want every declared route reported, got %d: %v", len(routes), routes)
	}
	patterns := map[string]bool{}
	for _, raw := range routes {
		rt := raw.(map[string]any)
		patterns[rt["pattern"].(string)] = true
	}
	for _, want := range []string{
		"POST /x/support/ask", "POST /x/support/hook", "POST /x/support/nested/deep/ask",
		"POST /x/flows/start", "POST /x/flows/approve",
	} {
		if !patterns[want] {
			t.Fatalf("route %q not reported: %v", want, patterns)
		}
	}
	if errs, _ := body["errors"].([]any); len(errs) != 0 {
		t.Fatalf("unexpected route errors: %v", errs)
	}
}

// ---- 7.5 auth modes ----

func TestCustomTokenRouteRunsTheAgent(t *testing.T) {
	s := newCustomAPIServer(t)

	w := do(t, s, "POST", "/x/support/ask", `{"prompt":"hi"}`, "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("token route: %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	run, _ := body["run"].(map[string]any)
	if run == nil || run["agent"] != "support" || run["answer"] != "Short answer." {
		t.Fatalf("outcome: %v", body)
	}
	// The resolved run spec (task 7.4) travels with the answer.
	if _, ok := body["resolved"].(map[string]any); !ok {
		t.Fatalf("resolved spec missing: %v", body)
	}
	// A nested path mounts where it says it does.
	if w := do(t, s, "POST", "/x/support/nested/deep/ask", `{"prompt":"hi"}`, "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("nested route: %d %s", w.Code, w.Body.String())
	}
	// Wrong method is not a route.
	if w := do(t, s, "GET", "/x/support/ask", "", "t-admin"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET on a POST route: want 405, got %d", w.Code)
	}
	if w := do(t, s, "POST", "/x/support/ask", `{}`, "t-admin"); w.Code != http.StatusBadRequest {
		t.Fatalf("missing prompt: want 400, got %d", w.Code)
	}
}

func TestCustomTokenRouteEnforcesScopesAndACLs(t *testing.T) {
	s := newCustomAPIServer(t)
	s.Tokens.Put(authz.Token{Token: "t-read", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})
	s.Tokens.Put(authz.Token{Token: "t-other", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRun}, Agents: []string{"someone-else"}})

	tests := []struct {
		name, token string
		want        int
	}{
		{"no token", "", http.StatusUnauthorized},
		{"unknown token", "t-nope", http.StatusUnauthorized},
		{"read may not run", "t-read", http.StatusForbidden},
		{"folder not allowlisted", "t-other", http.StatusForbidden},
		{"admin may run", "t-admin", http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, "POST", "/x/support/ask", `{"prompt":"hi"}`, tc.token); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}

	s.DevMode = true
	if w := do(t, s, "POST", "/x/support/ask", `{"prompt":"hi"}`, ""); w.Code != http.StatusOK {
		t.Fatalf("dev mode should not require a token, got %d %s", w.Code, w.Body.String())
	}
}

// ---- 7.6 async routes ----

func TestAsyncCustomRouteAnswers202AndIsObservable(t *testing.T) {
	s := newCustomAPIServer(t)

	w := do(t, s, "POST", "/x/support/ask-async", `{"prompt":"hi"}`, "t-admin")
	if w.Code != http.StatusAccepted {
		t.Fatalf("async route: want 202, got %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	runID, _ := body["run_id"].(string)
	if runID == "" || body["stream"] != "/api/runs/"+runID+"/stream" {
		t.Fatalf("202 body must carry the run id and its stream: %v", body)
	}
	// The run is observable on the existing agent run stream.
	sse := do(t, s, "GET", "/api/runs/"+runID+"/stream", "", "t-admin")
	if sse.Code != http.StatusOK || !strings.Contains(sse.Body.String(), "event: done") {
		t.Fatalf("run not observable: %d\n%s", sse.Code, sse.Body.String())
	}
	waitFor(t, "the async run to be recorded", func() bool {
		_, err := s.Store.GetRun(runID)
		return err == nil
	})
}

func TestAsyncCustomWorkflowRouteAnswers202(t *testing.T) {
	s := newCustomAPIServer(t)
	w := do(t, s, "POST", "/x/flows/start-async", `{"topic":"x"}`, "t-admin")
	if w.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d %s", w.Code, w.Body.String())
	}
	runID, _ := decode(t, w)["run_id"].(string)
	if runID == "" {
		t.Fatalf("no run id: %s", w.Body.String())
	}
	waitFor(t, "the workflow run to finish", func() bool {
		row, ok, err := s.Store.GetWorkflowRun(runID)
		return err == nil && ok && row.Status == string(workflow.RunDone)
	})
}

// A sync workflow route waits for the outcome instead.
func TestSyncCustomWorkflowRouteReturnsTheOutcome(t *testing.T) {
	s := newCustomAPIServer(t)
	w := do(t, s, "POST", "/x/flows/start", `{}`, "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("sync workflow route: %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	if body["status"] != string(workflow.RunDone) || body["run_id"] == "" {
		t.Fatalf("outcome: %v", body)
	}
}

// ---- 7.5 webhook auth ----

func TestWebhookRouteVerifiesSignatureBeforeAnyRun(t *testing.T) {
	s := newCustomAPIServer(t)
	const payload = `{"prompt":"from the hook"}`

	countRuns := func() int {
		runs, err := s.Store.ListRuns(store.RunFilter{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		return len(runs)
	}

	// No signature, a wrong one, and a malformed one are all 401 — and none of
	// them creates a run.
	for _, tc := range []struct {
		name, header string
	}{
		{"missing", ""},
		{"wrong secret", Sign("some-other-secret", []byte(payload))},
		{"tampered body", Sign(fakeWebhookSecret, []byte(`{"prompt":"different"}`))},
		{"not hex", "sha256=zzzz"},
		{"empty digest", "sha256="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/x/support/hook", strings.NewReader(payload))
			if tc.header != "" {
				r.Header.Set(SignatureHeader, tc.header)
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("want 401, got %d: %s", w.Code, w.Body.String())
			}
			if n := countRuns(); n != 0 {
				t.Fatalf("an unverified webhook started %d run(s)", n)
			}
			if strings.Contains(w.Body.String(), fakeWebhookSecret) {
				t.Fatal("the response echoed the shared secret")
			}
		})
	}

	// A valid signature is accepted and answers 202 + run id (task 7.6).
	w := signed(t, s, "POST", "/x/support/hook", payload)
	if w.Code != http.StatusAccepted {
		t.Fatalf("signed webhook: want 202, got %d %s", w.Code, w.Body.String())
	}
	runID, _ := decode(t, w)["run_id"].(string)
	if runID == "" {
		t.Fatalf("no run id: %s", w.Body.String())
	}
	waitFor(t, "the webhook run to be recorded", func() bool {
		_, err := s.Store.GetRun(runID)
		return err == nil
	})
}

// An unset secret env var is a server misconfiguration, not an open door.
func TestWebhookRouteRefusesWhenSecretEnvIsUnset(t *testing.T) {
	s := newCustomAPIServer(t)
	s.Getenv = func(string) string { return "" }
	w := signed(t, s, "POST", "/x/support/hook", `{"prompt":"hi"}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d: %s", w.Code, w.Body.String())
	}
	runs, _ := s.Store.ListRuns(store.RunFilter{Limit: 10})
	if len(runs) != 0 {
		t.Fatalf("a misconfigured webhook started %d run(s)", len(runs))
	}
}

// ---- 7.6 webhook ingest → workflow resume ----

func TestWebhookResumesSuspendedWorkflowRun(t *testing.T) {
	s := newCustomAPIServer(t)

	start := do(t, s, "POST", "/api/workflows/hitl/runs", `{}`, "t-admin")
	runID := start.Header().Get("X-Run-ID")
	waitFor(t, "the run to suspend", func() bool {
		row, ok, err := s.Store.GetWorkflowRun(runID)
		return err == nil && ok && row.Status == string(workflow.RunSuspended)
	})

	// Unsigned: refused, and the run stays suspended.
	if w := do(t, s, "POST", "/x/flows/approve", `{"run_id":"`+runID+`"}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned resume: want 401, got %d", w.Code)
	}
	row, _, _ := s.Store.GetWorkflowRun(runID)
	if row.Status != string(workflow.RunSuspended) {
		t.Fatalf("an unverified webhook moved the run to %q", row.Status)
	}

	// Signed: 202 and the run completes.
	w := signed(t, s, "POST", "/x/flows/approve", `{"run_id":"`+runID+`","by":"muthu"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("signed resume: want 202, got %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	if body["run_id"] != runID || body["event"] != "approval" {
		t.Fatalf("202 body: %v", body)
	}
	waitFor(t, "the resumed run to finish", func() bool {
		row, ok, err := s.Store.GetWorkflowRun(runID)
		return err == nil && ok && row.Status == string(workflow.RunDone)
	})
}

func TestWebhookResumeRejectsBadTargets(t *testing.T) {
	s := newCustomAPIServer(t)
	tests := []struct {
		name, body string
		want       int
	}{
		{"no run id", `{}`, http.StatusBadRequest},
		{"unknown run", `{"run_id":"nope"}`, http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := signed(t, s, "POST", "/x/flows/approve", tc.body); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
}

// ---- 7.5 public routes are rate-limited ----

func TestPublicRouteIsRateLimited(t *testing.T) {
	s := newCustomAPIServer(t)
	now := time.Now()
	s.Now = func() time.Time { return now }

	// The manifest allows 2/minute.
	for i := range 2 {
		w := do(t, s, "POST", "/x/support/open", `{"prompt":"hi"}`, "")
		if w.Code != http.StatusOK {
			t.Fatalf("public call %d: want 200 with no token, got %d %s", i+1, w.Code, w.Body.String())
		}
	}
	w := do(t, s, "POST", "/x/support/open", `{"prompt":"hi"}`, "")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("third call: want 429, got %d", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}

	// The bucket refills with time.
	now = now.Add(time.Minute)
	if w := do(t, s, "POST", "/x/support/open", `{"prompt":"hi"}`, ""); w.Code != http.StatusOK {
		t.Fatalf("after a minute: want 200, got %d", w.Code)
	}
}

// The limiter is per client, so one noisy caller cannot lock everyone out.
func TestPublicRateLimitIsPerClient(t *testing.T) {
	s := newCustomAPIServer(t)
	now := time.Now()
	s.Now = func() time.Time { return now }

	call := func(ip string) int {
		r := httptest.NewRequest("POST", "/x/support/open", strings.NewReader(`{"prompt":"hi"}`))
		r.RemoteAddr = ip + ":12345"
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	for range 3 {
		call("10.0.0.1")
	}
	if code := call("10.0.0.1"); code != http.StatusTooManyRequests {
		t.Fatalf("noisy client not limited: %d", code)
	}
	if code := call("10.0.0.2"); code != http.StatusOK {
		t.Fatalf("second client punished for the first: %d", code)
	}
	// X-Forwarded-For is caller-controlled and must not mint a new identity.
	r := httptest.NewRequest("POST", "/x/support/open", strings.NewReader(`{"prompt":"hi"}`))
	r.RemoteAddr = "10.0.0.1:12345"
	r.Header.Set("X-Forwarded-For", "10.9.9.9")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed forwarding header bypassed the limit: %d", w.Code)
	}
}

// A folder with no api: key mounts nothing and changes nothing.
func TestFolderWithoutAPIKeyMountsNothing(t *testing.T) {
	s := newAPIServer(t, map[string]string{"plain": "does: nothing special\n"})
	routes, errs := s.CustomRoutes()
	if len(routes) != 0 || len(errs) != 0 {
		t.Fatalf("routes=%+v errs=%+v", routes, errs)
	}
	if w := do(t, s, "POST", "/x/plain/ask", `{"prompt":"hi"}`, "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("undeclared route answered %d", w.Code)
	}
}
