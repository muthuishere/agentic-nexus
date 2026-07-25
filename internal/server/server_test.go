package server

import (
	"context"
	"encoding/json"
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
	"github.com/muthuishere/agentic-nexus/internal/grounding"
	"github.com/muthuishere/agentic-nexus/internal/hub"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
	"github.com/muthuishere/agentic-nexus/internal/store"
	"github.com/muthuishere/agentic-nexus/internal/stream"
)

// fakeLLM answers every call with one plain content turn.
func fakeLLM(answer string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"message":       map[string]any{"role": "assistant", "content": answer},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"total_tokens": 7},
		})
	}
}

// newTestServer builds a server over one discovered agent ("helper") with a
// fake LLM upstream and a single all-scopes token ("t-admin").
func newTestServer(t *testing.T) *Server {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "helper")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte("does: helps people\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SOUL.md"), []byte("Be brief.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := discovery.NewRegistry(root, nil)
	if _, _, _, err := reg.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("helper"); !ok {
		t.Fatalf("agent not discovered; errors: %+v", reg.Errors())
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

	return &Server{
		Registry: reg,
		Executor: &executor.Executor{Store: st, RunConfig: runtime.RunConfig{BaseURL: llm.URL, APIKey: "test"}},
		Store:    st,
		Streams:  stream.NewRegistry(),
		Tokens:   tokens,
		Logf:     func(string, ...any) {},
	}
}

// do issues an authenticated request against the server's handler.
func do(t *testing.T, s *Server, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("body is not JSON (%d): %s", w.Code, w.Body.String())
	}
	return out
}

// ---- 7.3 agents API ----

func TestAgentsAPI(t *testing.T) {
	s := newTestServer(t)

	w := do(t, s, "GET", "/api/agents", "", "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	agents, _ := decode(t, w)["agents"].([]any)
	if len(agents) != 1 {
		t.Fatalf("expected 1 agent, got %v", agents)
	}
	if got := agents[0].(map[string]any)["does"]; got != "helps people" {
		t.Fatalf("summary does = %v", got)
	}

	w = do(t, s, "GET", "/api/agents/helper", "", "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("get: %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	if body["dir"] == "" || body["dir"] == nil {
		t.Fatalf("detail missing dir: %v", body)
	}
	souls, _ := body["soul_files"].([]any)
	if len(souls) == 0 {
		t.Fatalf("SOUL.md not reported: %v", body)
	}

	if w := do(t, s, "GET", "/api/agents/nope", "", "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown agent: want 404, got %d", w.Code)
	}
}

// ---- 7.4 run API ----

func TestStartRunStreamsSSEAndPersistsRun(t *testing.T) {
	s := newTestServer(t)

	w := do(t, s, "POST", "/api/agents/helper/runs", `{"prompt":"hi"}`, "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("run: %d %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	runID := w.Header().Get("X-Run-ID")
	if runID == "" {
		t.Fatal("no X-Run-ID header")
	}
	sse := w.Body.String()
	for _, want := range []string{"event: status", "event: done", "id: 1"} {
		if !strings.Contains(sse, want) {
			t.Fatalf("SSE missing %q:\n%s", want, sse)
		}
	}
	if !strings.Contains(sse, "Short answer.") {
		t.Fatalf("answer not streamed:\n%s", sse)
	}

	// Run row persisted, reachable through the history API.
	got := decode(t, do(t, s, "GET", "/api/runs/"+runID, "", "t-admin"))
	run, _ := got["run"].(map[string]any)
	if run == nil || run["agent"] != "helper" || run["status"] != string(store.RunSucceeded) {
		t.Fatalf("run row: %v", got)
	}
}

func TestStartRunRejectsEmptyPromptAndUnknownAgent(t *testing.T) {
	s := newTestServer(t)
	tests := []struct {
		name, path, body string
		want             int
	}{
		{"empty prompt", "/api/agents/helper/runs", `{"prompt":""}`, http.StatusBadRequest},
		{"bad json", "/api/agents/helper/runs", `{`, http.StatusBadRequest},
		{"unknown agent", "/api/agents/nope/runs", `{"prompt":"hi"}`, http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, "POST", tc.path, tc.body, "t-admin"); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
}

func TestStreamRunResumesFromLastEventID(t *testing.T) {
	s := newTestServer(t)
	run := s.Streams.Create("run-x")
	run.Publish(stream.EventStatus, "running")
	run.Publish(stream.EventChunk, "hello")
	run.Publish(stream.EventDone, `{"status":"succeeded"}`)

	// Fresh subscriber gets the whole log.
	full := do(t, s, "GET", "/api/runs/run-x/stream", "", "t-admin")
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), "id: 1") {
		t.Fatalf("full replay: %d\n%s", full.Code, full.Body.String())
	}

	// Resuming after event 2 replays only event 3 — no gap, no duplicate.
	r := httptest.NewRequest("GET", "/api/runs/run-x/stream", nil)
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

	if w := do(t, s, "GET", "/api/runs/nope/stream", "", "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown run stream: want 404, got %d", w.Code)
	}
	r = httptest.NewRequest("GET", "/api/runs/run-x/stream", nil)
	r.Header.Set("Authorization", "Bearer t-admin")
	r.Header.Set("Last-Event-ID", "abc")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad Last-Event-ID: want 400, got %d", w.Code)
	}
}

// ---- 7.5 runs history ----

func TestRunsHistoryListFilters(t *testing.T) {
	s := newTestServer(t)
	do(t, s, "POST", "/api/agents/helper/runs", `{"prompt":"one"}`, "t-admin")
	do(t, s, "POST", "/api/agents/helper/runs", `{"prompt":"two"}`, "t-admin")

	runs, _ := decode(t, do(t, s, "GET", "/api/runs", "", "t-admin"))["runs"].([]any)
	if len(runs) != 2 {
		t.Fatalf("want 2 runs, got %d", len(runs))
	}
	runs, _ = decode(t, do(t, s, "GET", "/api/runs?agent=helper&status=succeeded", "", "t-admin"))["runs"].([]any)
	if len(runs) != 2 {
		t.Fatalf("filtered: want 2, got %d", len(runs))
	}
	runs, _ = decode(t, do(t, s, "GET", "/api/runs?agent=other", "", "t-admin"))["runs"].([]any)
	if len(runs) != 0 {
		t.Fatalf("non-matching filter returned %d runs", len(runs))
	}
	if w := do(t, s, "GET", "/api/runs/missing", "", "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown run: want 404, got %d", w.Code)
	}
}

// ---- 7.6 schedules ----

func TestSchedulesAPI(t *testing.T) {
	s := newTestServer(t)

	w := do(t, s, "POST", "/api/schedules", `{"agent":"helper","cron":"*/5 * * * *","prompt":"tick"}`, "t-admin")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	id, ok := decode(t, w)["id"].(float64)
	if !ok || id == 0 {
		t.Fatalf("no schedule id: %s", w.Body.String())
	}

	list, _ := decode(t, do(t, s, "GET", "/api/schedules?agent=helper", "", "t-admin"))["schedules"].([]any)
	if len(list) != 1 {
		t.Fatalf("want 1 schedule, got %d", len(list))
	}
	sched := list[0].(map[string]any)
	if sched["cron"] != "*/5 * * * *" || sched["next_run"] == nil {
		t.Fatalf("schedule row: %v", sched)
	}

	if w := do(t, s, "DELETE", "/api/schedules/1", "", "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	list, _ = decode(t, do(t, s, "GET", "/api/schedules", "", "t-admin"))["schedules"].([]any)
	if len(list) != 0 {
		t.Fatalf("delete left %d schedules", len(list))
	}
}

func TestSchedulesAPIRejectsBadInput(t *testing.T) {
	s := newTestServer(t)
	tests := []struct {
		name, method, path, body string
		want                     int
	}{
		{"bad json", "POST", "/api/schedules", `{`, http.StatusBadRequest},
		{"no agent", "POST", "/api/schedules", `{"cron":"* * * * *","prompt":"x"}`, http.StatusBadRequest},
		{"no prompt", "POST", "/api/schedules", `{"agent":"helper","cron":"* * * * *"}`, http.StatusBadRequest},
		{"unknown agent", "POST", "/api/schedules", `{"agent":"nope","cron":"* * * * *","prompt":"x"}`, http.StatusNotFound},
		{"bad cron", "POST", "/api/schedules", `{"agent":"helper","cron":"nonsense","prompt":"x"}`, http.StatusBadRequest},
		{"bad id", "DELETE", "/api/schedules/abc", "", http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, tc.method, tc.path, tc.body, "t-admin"); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
}

// ---- 7.7 A2A/MCP passthrough ----

func TestPassthroughProxiesToToolkitServe(t *testing.T) {
	s := newTestServer(t)

	// Not running ⇒ 503, never a reimplementation.
	for _, path := range []string{"/.well-known/agent-card.json", "/mcp", "/a2a"} {
		method := "GET"
		if path != "/.well-known/agent-card.json" {
			method = "POST"
		}
		if w := do(t, s, method, path, "", "t-admin"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s without passthrough: want 503, got %d", path, w.Code)
		}
	}

	var gotPaths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		writeJSON(w, http.StatusOK, map[string]any{"upstream": true})
	}))
	t.Cleanup(upstream.Close)
	s.Passthrough = upstream.URL

	if w := do(t, s, "GET", "/.well-known/agent-card.json", "", "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("agent card: %d %s", w.Code, w.Body.String())
	}
	if w := do(t, s, "POST", "/mcp", `{"jsonrpc":"2.0"}`, "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("mcp: %d", w.Code)
	}
	if w := do(t, s, "POST", "/a2a", `{"jsonrpc":"2.0"}`, "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("a2a: %d", w.Code)
	}
	want := []string{"/.well-known/agent-card.json", "/mcp", "/"}
	if len(gotPaths) != 3 || gotPaths[0] != want[0] || gotPaths[1] != want[1] || gotPaths[2] != want[2] {
		t.Fatalf("upstream paths = %v, want %v (A2A JSON-RPC is served at root)", gotPaths, want)
	}
}

// ---- auth wiring on the real routes ----

func TestRoutesEnforceTokenScopes(t *testing.T) {
	s := newTestServer(t)
	s.Tokens.Put(authz.Token{Token: "t-read", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})
	s.Tokens.Put(authz.Token{Token: "t-other", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRun, authz.ScopeRead}, Agents: []string{"someone-else"}})

	tests := []struct {
		name, method, path, body, token string
		want                            int
	}{
		{"no token", "GET", "/api/agents", "", "", http.StatusUnauthorized},
		{"unknown token", "GET", "/api/agents", "", "t-nope", http.StatusUnauthorized},
		{"read may list", "GET", "/api/agents", "", "t-read", http.StatusOK},
		{"read may not run", "POST", "/api/agents/helper/runs", `{"prompt":"hi"}`, "t-read", http.StatusForbidden},
		{"read may not write schedules", "POST", "/api/schedules", `{"agent":"helper","cron":"* * * * *","prompt":"x"}`, "t-read", http.StatusForbidden},
		{"agent not allowlisted", "GET", "/api/agents/helper", "", "t-other", http.StatusForbidden},
		{"healthz is open", "GET", "/healthz", "", "", http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, tc.method, tc.path, tc.body, tc.token); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
}

func TestDevModeBypassesAuth(t *testing.T) {
	s := newTestServer(t)
	s.DevMode = true
	if w := do(t, s, "GET", "/api/agents", "", ""); w.Code != http.StatusOK {
		t.Fatalf("dev mode should not require a token, got %d", w.Code)
	}
}

// ---- 7.8 serve preconditions ----

func TestValidateRefusesUnsafeConfigurations(t *testing.T) {
	tests := []struct {
		name    string
		dev     bool
		tokens  bool
		addr    string
		wantErr bool
	}{
		{"serve with tokens", false, true, "0.0.0.0:8080", false},
		{"serve without tokens", false, false, "0.0.0.0:8080", true},
		{"dev on loopback", true, false, "127.0.0.1:8080", false},
		{"dev on localhost", true, false, "localhost:8080", false},
		{"dev on ipv6 loopback", true, false, "[::1]:8080", false},
		{"dev on wildcard", true, false, "0.0.0.0:8080", true},
		{"dev on empty host", true, false, ":8080", true},
		{"dev on lan ip", true, false, "192.168.1.10:8080", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{DevMode: tc.dev, Tokens: authz.NewStore()}
			if tc.tokens {
				s.Tokens.Put(authz.Token{Token: "t", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeAdmin}, Agents: []string{"*"}})
			}
			err := s.Validate(tc.addr)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate(%q) err = %v, wantErr %v", tc.addr, err, tc.wantErr)
			}
		})
	}

	// A nil token store is the same refusal, not a nil-pointer panic.
	s := &Server{}
	if err := s.Validate("0.0.0.0:8080"); err == nil {
		t.Fatal("nil token store must refuse to serve")
	}
}

func TestServeRefusesWithoutTokens(t *testing.T) {
	s := &Server{Tokens: authz.NewStore(), Logf: func(string, ...any) {}}
	if err := s.Serve(context.Background(), "127.0.0.1:0"); err == nil {
		t.Fatal("Serve must refuse to start with no tokens")
	}
}

// ---- 7.2 hub mode ----

// TestHubModeMountsEnrollmentAndFleetRoutes proves the hub is a ROLE a node
// takes on, not a second binary: the same server that serves agents also serves
// the fleet when a *hub.Hub is wired in, and does not when it isn't.
func TestHubModeMountsEnrollmentAndFleetRoutes(t *testing.T) {
	s := newTestServer(t)

	// Hub mode off: the routes do not exist, and the rest of the API is intact.
	for _, path := range []string{"/enroll", "/heartbeat", "/runs"} {
		if w := do(t, s, "POST", path, `{}`, "t-admin"); w.Code != http.StatusNotFound {
			t.Fatalf("%s without hub mode: want 404, got %d", path, w.Code)
		}
	}
	if w := do(t, s, "GET", "/fleet", "", "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("/fleet without hub mode: want 404, got %d", w.Code)
	}
	if w := do(t, s, "GET", "/api/agents", "", "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("agents API must be unaffected: %d", w.Code)
	}

	// Hub mode on.
	secrets := hub.NewSecrets()
	const enrollSecret = "YOUR_ENROLL_SECRET_HERE" // obvious fake, never a real credential
	secrets.Add("acme", enrollSecret)
	h, err := hub.New(hub.NewMemoryRegistry(), secrets, s.Tokens)
	if err != nil {
		t.Fatal(err)
	}
	s.Hub = h

	// Enrollment carries an enrollment secret, NOT a platform token — so it must
	// not be wrapped in the platform auth middleware.
	body := `{"node":"laptop-a","token":"` + enrollSecret + `","agents":[{"name":"helper","kind":"node"}]}`
	w := do(t, s, "POST", "/enroll", body, "")
	if w.Code != http.StatusOK {
		t.Fatalf("enroll: %d %s", w.Code, w.Body.String())
	}
	enrolled := decode(t, w)
	nodeToken, _ := enrolled["node_token"].(string)
	if nodeToken == "" {
		t.Fatalf("no per-node token minted: %v", enrolled)
	}

	// The fleet read is a platform-token read, and it sees the enrolled node.
	w = do(t, s, "GET", "/fleet", "", "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("fleet: %d %s", w.Code, w.Body.String())
	}
	nodes, _ := decode(t, w)["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("want 1 node, got %v", nodes)
	}
	node := nodes[0].(map[string]any)
	if node["name"] != "laptop-a" {
		t.Fatalf("node = %v", node)
	}
	agents, _ := node["agents"].([]any)
	if len(agents) != 1 {
		t.Fatalf("roster not recorded: %v", node)
	}

	// A fleet read with no platform token is still refused.
	if w := do(t, s, "GET", "/fleet", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated fleet read: want 401, got %d", w.Code)
	}
}

// ---- M2: run detail carries the evidence the verdict was measured against ----

func TestRunDetailReturnsRetrievedPassages(t *testing.T) {
	s := newTestServer(t)
	started := time.Date(2026, 7, 25, 9, 0, 0, 0, time.UTC)
	if err := s.Store.CreateRun(store.Run{
		ID: "run-ev", Agent: "helper", Prompt: "reset?", Status: store.RunRunning, StartedAt: started,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.FinishRun("run-ev", store.RunSucceeded, "answer", 12, 2, "unsupported", started.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.SaveScore(store.Score{
		RunID: "run-ev", Agent: "helper", Scorer: "grounded-gate", Value: 0,
		Verdict: "unsupported", Reason: "claim: unicorns", CreatedAt: started,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.SaveRunSources("run-ev", []store.RunSource{
		{Source: "docs/faq.md#L2", Text: "Open Settings and click Reset Password."},
		{Source: "docs/faq.md#L9", Text: "Support answers within one business day."},
	}); err != nil {
		t.Fatal(err)
	}

	w := do(t, s, "GET", "/api/runs/run-ev", "", "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("run detail: %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	sources, _ := body["sources"].([]any)
	if len(sources) != 2 {
		t.Fatalf("want 2 passages, got %v", body["sources"])
	}
	first, _ := sources[0].(map[string]any)
	if first["source"] != "docs/faq.md#L2" || first["text"] != "Open Settings and click Reset Password." {
		t.Fatalf("passage: %v", first)
	}
	if body["sources_dropped"] != float64(0) {
		t.Fatalf("sources_dropped: %v", body["sources_dropped"])
	}
	// The verdict and its scores are still there — the passages are additive.
	if run, _ := body["run"].(map[string]any); run["verdict"] != "unsupported" {
		t.Fatalf("run row: %v", body["run"])
	}
	if scores, _ := body["scores"].([]any); len(scores) != 1 {
		t.Fatalf("scores: %v", body["scores"])
	}
}

func TestRunDetailWithNoPassagesReturnsEmptyList(t *testing.T) {
	s := newTestServer(t)
	w := do(t, s, "POST", "/api/agents/helper/runs", `{"prompt":"hi"}`, "t-admin")
	runID := w.Header().Get("X-Run-ID")
	if runID == "" {
		t.Fatalf("no run id: %d %s", w.Code, w.Body.String())
	}
	body := decode(t, do(t, s, "GET", "/api/runs/"+runID, "", "t-admin"))
	sources, ok := body["sources"].([]any)
	if !ok || len(sources) != 0 {
		t.Fatalf("an ungrounded run must report [] passages, got %v", body["sources"])
	}
}

// TestRunDetailPassagesSurviveTheStream proves the whole point of the partition:
// the passages are readable AFTER the live stream has closed.
func TestRunDetailPassagesSurviveTheStream(t *testing.T) {
	s := newTestServer(t)
	root := t.TempDir()
	dir := filepath.Join(root, "grounded")
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte("does: answers from docs\ngrounding:\n  docs: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs", "faq.md"), []byte("Short answer. lives in the manual.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := discovery.NewRegistry(root, nil)
	if _, _, _, err := reg.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, ok := reg.Get("grounded")
	if !ok {
		t.Fatalf("agent not discovered: %+v", reg.Errors())
	}
	// Seed the evidence buffer through the caller-supplied evidence path, which is
	// the same buffer retrieval writes into.
	out, err := s.Executor.ExecuteRequest(context.Background(), e, executor.NewRunID(), executor.Request{
		Prompt:   "what is the answer?",
		Evidence: []grounding.Passage{{Source: "docs/faq.md", Text: "Short answer. lives in the manual."}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := decode(t, do(t, s, "GET", "/api/runs/"+out.RunID, "", "t-admin"))
	sources, _ := body["sources"].([]any)
	if len(sources) != 1 {
		t.Fatalf("passages did not survive the run: %v", body)
	}
}
