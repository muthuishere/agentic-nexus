package cli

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
)

// startServer runs a verb in the background and returns its bound address.
func startServer(t *testing.T, a *App, args ...string) (string, func()) {
	t.Helper()
	ready := make(chan string, 1)
	a.Ready = func(addr string) { ready <- addr }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- a.Main(ctx, args) }()
	select {
	case addr := <-ready:
		return addr, func() {
			cancel()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Error("server did not shut down")
			}
		}
	case code := <-done:
		cancel()
		t.Fatalf("server exited (%d) instead of binding", code)
	case <-time.After(20 * time.Second):
		cancel()
		t.Fatal("server never bound")
	}
	return "", func() {}
}

func get(t *testing.T, url, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := make([]byte, 8192)
	n, _ := resp.Body.Read(body)
	return resp.StatusCode, string(body[:n])
}

// TestDevWiresWorkflowsAndMetrics is task 8.4's core claim: the routes other
// agents built are actually reachable from the binary, not merely present.
func TestDevWiresWorkflowsAndMetrics(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, _, _ := newApp(t)
	scaffold(t, a, llm)
	writeWorkflow(t, a.Dir, "triage.yaml", "flow:\n  - {id: ask, uses: \"agent:example\", with: {prompt: \"hi\"}}\n")

	addr, stop := startServer(t, a, "dev", "--port", "0")
	defer stop()

	code, body := get(t, "http://"+addr+"/api/workflows", "")
	if code != http.StatusOK {
		t.Fatalf("workflow API not wired: %d %s", code, body)
	}
	var wf struct {
		Workflows []struct{ Name string } `json:"workflows"`
	}
	if err := json.Unmarshal([]byte(body), &wf); err != nil {
		t.Fatalf("body: %s", body)
	}
	if len(wf.Workflows) != 1 || wf.Workflows[0].Name != "triage" {
		t.Fatalf("workflows = %+v", wf.Workflows)
	}

	// /metrics must serve Prometheus text, not 503 (the registry is wired).
	code, body = get(t, "http://"+addr+"/metrics", "")
	if code != http.StatusOK {
		t.Fatalf("/metrics not wired: %d %s", code, body)
	}
	if !strings.Contains(body, "# TYPE") {
		t.Fatalf("/metrics is not Prometheus text: %q", body)
	}
}

// TestServeHubModeEnrollsANode wires hub mode through the CLI and enrolls a real
// node against the durable fleet partition.
func TestServeHubModeEnrollsANode(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	t.Setenv("NEXUS_TOKEN_TEST", "tok-hub")
	t.Setenv("NEXUS_TEST_ENROLL", "YOUR_ENROLL_SECRET_HERE")
	appendConfig(t, a.Dir, `
hub_mode: true
enroll_secrets:
  - env: NEXUS_TEST_ENROLL
    tenant: acme
tokens:
  - env: NEXUS_TOKEN_TEST
    tenant: acme
    scopes: [read, run]
    agents: ["*"]
`)

	addr, stop := startServer(t, a, "serve", "--port", "0")
	defer stop()

	body := `{"node":"laptop-a","token":"YOUR_ENROLL_SECRET_HERE","agents":[{"name":"example","kind":"node"}]}`
	resp, err := http.Post("http://"+addr+"/enroll", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enroll: %d (stderr %s)", resp.StatusCode, errBuf.String())
	}
	var enrolled struct {
		NodeToken string `json:"node_token"`
		Tenant    string `json:"tenant"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&enrolled); err != nil {
		t.Fatal(err)
	}
	if enrolled.NodeToken == "" || enrolled.Tenant != "acme" {
		t.Fatalf("enrolled = %+v", enrolled)
	}

	// The fleet shows the node, and the minted node token was admitted to the
	// platform token store — so it works as an API credential immediately.
	code, fleet := get(t, "http://"+addr+"/fleet", enrolled.NodeToken)
	if code != http.StatusOK {
		t.Fatalf("fleet with the minted token: %d %s", code, fleet)
	}
	if !strings.Contains(fleet, "laptop-a") {
		t.Fatalf("fleet: %s", fleet)
	}
	// No secret may appear in the logs.
	if strings.Contains(errBuf.String(), "YOUR_ENROLL_SECRET_HERE") || strings.Contains(errBuf.String(), enrolled.NodeToken) {
		t.Fatal("a credential was logged")
	}
}

func TestServeHubModeRefusesWithoutAnEnrollSecret(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	t.Setenv("NEXUS_TOKEN_TEST", "tok-hub")
	appendConfig(t, a.Dir, `
hub_mode: true
tokens:
  - env: NEXUS_TOKEN_TEST
    tenant: acme
    scopes: [read]
    agents: ["*"]
`)
	// An enrollment endpoint nobody can pass — and that an operator believes is
	// protecting something — is worse than no hub at all.
	if code := a.Main(context.Background(), []string{"serve", "--port", "0"}); code == 0 {
		t.Fatal("hub mode with no usable enrollment secret must refuse to start")
	}
	if !strings.Contains(errBuf.String(), "enroll_secrets") {
		t.Fatalf("stderr should name the missing config: %q", errBuf.String())
	}
}

func TestGatewayWiringRequiresAKeyInTheEnvironment(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	t.Setenv("NEXUS_TOKEN_TEST", "tok-gw")
	appendConfig(t, a.Dir, `
gateway:
  enabled: true
tokens:
  - env: NEXUS_TOKEN_TEST
    tenant: acme
    scopes: [read, run]
    agents: ["*"]
`)
	// The scaffold names OPENAI_API_KEY; with it unset the gateway must fail at
	// startup rather than on some node's first call.
	t.Setenv("OPENAI_API_KEY", "")
	if code := a.Main(context.Background(), []string{"serve", "--port", "0"}); code == 0 {
		t.Fatal("a gateway with no upstream credential must refuse to start")
	}
	if !strings.Contains(errBuf.String(), "OPENAI_API_KEY") {
		t.Fatalf("stderr should name the missing variable: %q", errBuf.String())
	}
}

func TestGatewayServesDialectEndpointsWhenWired(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, _, _ := newApp(t)
	scaffold(t, a, llm)
	t.Setenv("NEXUS_TOKEN_TEST", "tok-gw")
	t.Setenv("OPENAI_API_KEY", "YOUR_KEY_HERE")
	appendConfig(t, a.Dir, `
gateway:
  enabled: true
tokens:
  - env: NEXUS_TOKEN_TEST
    tenant: acme
    scopes: [read, run]
    agents: ["*"]
    models: ["*"]
`)
	addr, stop := startServer(t, a, "serve", "--port", "0")
	defer stop()

	// Unauthenticated calls are refused; the gateway is not an open relay.
	resp, err := http.Post("http://"+addr+"/llm/openai/v1/chat/completions",
		"application/json", strings.NewReader(`{"model":"gpt-4o-mini","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("gateway without a token: want 401, got %d", resp.StatusCode)
	}
}

func TestHubModeAndGatewayAreOffByDefault(t *testing.T) {
	// Zero-config must stay zero-config: dev with no hub/gateway keys serves
	// neither, and does not fail.
	llm := fakeLLMServer(t, "hi")
	a, _, _ := newApp(t)
	scaffold(t, a, llm)
	addr, stop := startServer(t, a, "dev", "--port", "0")
	defer stop()

	if code, _ := get(t, "http://"+addr+"/fleet", ""); code != http.StatusNotFound {
		t.Fatalf("/fleet should not exist without hub mode: %d", code)
	}
	resp, err := http.Post("http://"+addr+"/llm/openai/v1/chat/completions", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("gateway should not exist unless enabled: %d", resp.StatusCode)
	}
	// And the project on disk is untouched by any of this.
	if _, err := os.Stat(filepath.Join(a.Dir, ".nexus", "hub.json")); !os.IsNotExist(err) {
		t.Fatal("dev must not create hub credentials")
	}
}

// TestGatewayProxiesAnAllowlistedCall is the point of the gateway: a caller with
// a platform token and no provider key of its own completes a call, because the
// gateway injects the credential server-side.
func TestGatewayProxiesAnAllowlistedCall(t *testing.T) {
	upstream := fakeLLMServer(t, "from upstream")
	a, _, errBuf := newApp(t)
	scaffold(t, a, upstream)
	t.Setenv("NEXUS_TOKEN_TEST", "tok-gw")
	t.Setenv("OPENAI_API_KEY", "YOUR_KEY_HERE")
	appendConfig(t, a.Dir, `
gateway:
  enabled: true
tokens:
  - env: NEXUS_TOKEN_TEST
    tenant: acme
    scopes: [read, run]
    agents: ["*"]
    models: ["gpt-4o-mini"]
`)
	addr, stop := startServer(t, a, "serve", "--port", "0")
	defer stop()

	call := func(model string) int {
		req, _ := http.NewRequest("POST", "http://"+addr+"/llm/openai/v1/chat/completions",
			strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer tok-gw")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	if code := call("gpt-4o-mini"); code != http.StatusOK {
		t.Fatalf("allowlisted model: want 200, got %d (stderr %s)", code, errBuf.String())
	}
	// A model outside the allowlist is denied — and NOT with a 429, which the
	// runtime would retry and re-charge the meter for.
	code := call("gpt-4-turbo")
	if code == http.StatusOK {
		t.Fatal("a model outside the allowlist must be denied")
	}
	if code == http.StatusTooManyRequests {
		t.Fatalf("a denial must be terminal, not a retryable 429 (got %d)", code)
	}
}

func TestGatewayRefusesWhenNoTokenGrantsAccess(t *testing.T) {
	// models: absent ⇒ fails closed ⇒ the gateway would answer 403 to everyone.
	// Better to refuse at startup than to serve a wall.
	llm := fakeLLMServer(t, "hi")
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	t.Setenv("NEXUS_TOKEN_TEST", "tok-gw")
	t.Setenv("OPENAI_API_KEY", "YOUR_KEY_HERE")
	appendConfig(t, a.Dir, `
gateway:
  enabled: true
tokens:
  - env: NEXUS_TOKEN_TEST
    tenant: acme
    scopes: [read, run]
    agents: ["*"]
`)
	if code := a.Main(context.Background(), []string{"serve", "--port", "0"}); code == 0 {
		t.Fatal("a gateway where no token has a models: allowlist must refuse to start")
	}
	if !strings.Contains(errBuf.String(), "models:") {
		t.Fatalf("stderr should name the missing config: %q", errBuf.String())
	}
}

// TestNotificationsReachTheHubOnAFailedRun is task 5.3 end to end: a run fails
// inside the server and a human hears about it, through config alone.
func TestNotificationsReachTheHubOnAFailedRun(t *testing.T) {
	// The provider is broken, so the run fails for a real reason.
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}))
	t.Cleanup(broken.Close)

	type delivery struct {
		Channel string `json:"channel"`
		Text    string `json:"text"`
	}
	got := make(chan delivery, 4)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var d delivery
		_ = json.NewDecoder(r.Body).Decode(&d)
		got <- d
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(hub.Close)

	a, _, errBuf := newApp(t)
	scaffold(t, a, broken.URL)
	t.Setenv("NEXUS_TOKEN_TEST", "tok-notify")
	appendConfig(t, a.Dir, `
notify:
  messenger:
    base_url: `+hub.URL+`
    channel: ops
  subscriptions:
    - adapter: messenger
      kinds: [run_failed]
tokens:
  - env: NEXUS_TOKEN_TEST
    tenant: acme
    scopes: [read, run]
    agents: ["*"]
`)
	addr, stop := startServer(t, a, "serve", "--port", "0")
	defer stop()

	req, _ := http.NewRequest("POST", "http://"+addr+"/api/agents/example/runs",
		strings.NewReader(`{"prompt":"hi"}`))
	req.Header.Set("Authorization", "Bearer tok-notify")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	select {
	case d := <-got:
		if d.Channel != "ops" || !strings.Contains(strings.ToLower(d.Text), "fail") {
			t.Fatalf("delivery = %+v", d)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("no notification delivered (stderr %s)", errBuf.String())
	}
}

func TestNotificationsOffByDefault(t *testing.T) {
	// Nothing configured ⇒ nothing sent, and the server still starts.
	llm := fakeLLMServer(t, "hi")
	a, out, _ := newApp(t)
	scaffold(t, a, llm)
	addr, stop := startServer(t, a, "dev", "--port", "0")
	defer stop()
	if code, _ := get(t, "http://"+addr+"/healthz", ""); code != http.StatusOK {
		t.Fatalf("server unhealthy without notifications: %d", code)
	}
	if strings.Contains(out.String(), "notifications:") {
		t.Fatalf("nothing should be announced when nothing is configured: %q", out.String())
	}
}

func TestDashboardOnInDevOffInServeUnlessConfigured(t *testing.T) {
	// Defaults: a local UI is the point of dev; exposing one publicly should be
	// a deliberate act.
	if got := (Config{}).DashboardEnabled(true); !got {
		t.Fatal("dev should default to dashboard on")
	}
	if got := (Config{}).DashboardEnabled(false); got {
		t.Fatal("serve should default to dashboard off")
	}
	on, off := true, false
	if got := (Config{Dashboard: &off}).DashboardEnabled(true); got {
		t.Fatal("explicit false must win in dev")
	}
	if got := (Config{Dashboard: &on}).DashboardEnabled(false); !got {
		t.Fatal("explicit true must win in serve")
	}
}

func TestDevServesTheDashboardShell(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, _, _ := newApp(t)
	scaffold(t, a, llm)
	addr, stop := startServer(t, a, "dev", "--port", "0")
	defer stop()

	code, body := get(t, "http://"+addr+"/", "")
	if code != http.StatusOK {
		t.Fatalf("dashboard shell: %d", code)
	}
	if !strings.Contains(strings.ToLower(body), "<html") {
		t.Fatalf("expected an HTML shell, got %q", body[:min(len(body), 120)])
	}
	// The shell must not swallow API paths.
	if code, _ := get(t, "http://"+addr+"/api/nope", ""); code != http.StatusNotFound {
		t.Fatalf("a mistyped API path must 404 as an API path, got %d", code)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
