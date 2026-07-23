package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"
)

const (
	keyEnv     = "S1_UPSTREAM_API_KEY"
	fakeKey    = "test-key-123" // fake value set into the env by tests, never a real key
	nodeTokenA = "node-token-alpha"
)

// fakeUpstream speaks enough of the OpenAI chat-completions wire format for the
// toolnexus client to complete a turn, and records the Authorization header it
// received so tests can prove key injection happened.
type fakeUpstream struct {
	mu        sync.Mutex
	authSeen  []string
	pathsSeen []string
}

func (f *fakeUpstream) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.authSeen = append(f.authSeen, r.Header.Get("Authorization"))
		f.pathsSeen = append(f.pathsSeen, r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// Same shape as toolnexus's own test fixtures (toolnexus_test.go).
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{"role":"assistant","content":"hello from upstream"}}],
			"usage":{"prompt_tokens":10,"completion_tokens":7,"total_tokens":17}
		}`))
	})
}

func startGateway(t *testing.T, budget int) (*Gateway, *fakeUpstream, *httptest.Server) {
	t.Helper()
	t.Setenv(keyEnv, fakeKey)
	up := &fakeUpstream{}
	upstream := httptest.NewServer(up.handler())
	t.Cleanup(upstream.Close)
	gw, err := New(upstream.URL, keyEnv, budget)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	gwSrv := httptest.NewServer(gw.Handler())
	t.Cleanup(gwSrv.Close)
	return gw, up, gwSrv
}

// TestAgentTurnThroughGateway is THE spike proof: a toolnexus agent, configured
// with nothing but a BaseURL pointing at the gateway (and its node token as the
// "API key"), completes a full turn. Zero agent-side code changes.
func TestAgentTurnThroughGateway(t *testing.T) {
	gw, up, gwSrv := startGateway(t, 10)

	bot := agents.New("hubbot", agents.Spec{
		Does: "answers questions through the hub LLM gateway",
	})
	res, _ := bot.Run(agents.Options{
		LLM: &agents.LLMOptions{
			BaseURL: gwSrv.URL + "/llm/openai/v1", // the ONLY wiring change
			Style:   tn.StyleOpenAI,
			APIKey:  nodeTokenA, // node token, not a provider key
			Model:   "gpt-fake-4",
		},
	}, "say hello")

	if res.IsError || res.Status != "done" {
		t.Fatalf("agent turn failed: status=%q text=%q", res.Status, res.Text)
	}
	if res.Text != "hello from upstream" {
		t.Fatalf("unexpected answer: %q", res.Text)
	}

	// Upstream must have seen the INJECTED provider key, never the node token.
	if len(up.authSeen) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(up.authSeen))
	}
	if up.authSeen[0] != "Bearer "+fakeKey {
		t.Fatalf("upstream auth = %q, want injected key", up.authSeen[0])
	}
	if up.pathsSeen[0] != "/chat/completions" {
		t.Fatalf("upstream path = %q, want /chat/completions", up.pathsSeen[0])
	}

	// One audit row, fully populated.
	audit := gw.Audit()
	if len(audit) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(audit))
	}
	row := audit[0]
	if row.Token != nodeTokenA || row.Model != "gpt-fake-4" || row.Path != "/chat/completions" {
		t.Fatalf("audit row = %+v", row)
	}
	if row.TokensUsed != 17 {
		t.Fatalf("audit tokens = %d, want 17", row.TokensUsed)
	}
	if row.At.IsZero() {
		t.Fatal("audit timestamp is zero")
	}
}

// TestBudgetEnforcement drives the classic toolnexus client through the gateway
// with a per-token budget of 1: the first call succeeds, the second surfaces as
// an error (the gateway's 429 exhausts the client's retries).
func TestBudgetEnforcement(t *testing.T) {
	gw, _, gwSrv := startGateway(t, 1)

	tk, err := tn.CreateToolkit(context.Background(), tn.Options{Builtins: false})
	if err != nil {
		t.Fatalf("CreateToolkit: %v", err)
	}
	client := tn.CreateClient(tn.ClientOptions{
		BaseURL:     gwSrv.URL + "/llm/openai/v1",
		Style:       tn.StyleOpenAI,
		Model:       "gpt-fake-4",
		APIKey:      nodeTokenA,
		RetryBaseMs: 1, // keep the 429-retry loop fast in tests
	})

	if _, err := client.Run(context.Background(), "first", tk); err != nil {
		t.Fatalf("call within budget failed: %v", err)
	}
	_, err = client.Run(context.Background(), "second", tk)
	if err == nil {
		t.Fatal("call over budget succeeded, want error")
	}
	if !strings.Contains(err.Error(), "429") {
		t.Fatalf("over-budget error = %v, want a 429", err)
	}
	if got := gw.Count(nodeTokenA); got <= 1 {
		t.Fatalf("token charge count = %d, want >1 (retries also charged)", got)
	}
	// Only the in-budget call reached upstream and produced an audit row.
	if rows := gw.Audit(); len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1 (rejected calls are not proxied)", len(rows))
	}
}

// TestGatewayUnitBehaviors covers the proxy edges table-style, straight HTTP.
func TestGatewayUnitBehaviors(t *testing.T) {
	cases := []struct {
		name       string
		auth       string
		body       string
		wantStatus int
	}{
		{"no bearer token", "", `{"model":"m"}`, http.StatusUnauthorized},
		{"valid call", "Bearer tok-1", `{"model":"m"}`, http.StatusOK},
		{"unparseable body still proxies", "Bearer tok-2", `not-json`, http.StatusOK},
	}
	_, _, gwSrv := startGateway(t, 5)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/llm/openai/v1/chat/completions", strings.NewReader(tc.body))
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			if resp.StatusCode == http.StatusOK {
				var out map[string]any
				if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if _, ok := out["choices"]; !ok {
					t.Fatal("proxied response missing choices")
				}
			}
		})
	}
}
