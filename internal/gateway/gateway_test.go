package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
)

// fakeKeyEnv NAMES the env var the tests put a fake provider key in. The value
// is an obvious placeholder — no real credential ever appears in this package.
const (
	fakeKeyEnv   = "NEXUS_TEST_PROVIDER_KEY"
	fakeKeyValue = "YOUR_KEY_HERE-fake-provider-key"
	callerToken  = "node-token-abc"
)

// ---- fakes for the persistence seams -------------------------------------

type fakeAudit struct {
	mu   sync.Mutex
	rows []AuditRow
}

func (f *fakeAudit) WriteAudit(_ context.Context, row AuditRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, row)
	return nil
}

func (f *fakeAudit) all() []AuditRow {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]AuditRow, len(f.rows))
	copy(out, f.rows)
	return out
}

func (f *fakeAudit) last(t *testing.T) AuditRow {
	t.Helper()
	rows := f.all()
	if len(rows) == 0 {
		t.Fatal("no audit rows written")
	}
	return rows[len(rows)-1]
}

type fakeLedger struct {
	mu   sync.Mutex
	rows []LedgerRow
}

func (f *fakeLedger) WriteCost(_ context.Context, row LedgerRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, row)
	return nil
}

func (f *fakeLedger) all() []LedgerRow {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]LedgerRow, len(f.rows))
	copy(out, f.rows)
	return out
}

// ---- harness -------------------------------------------------------------

type harness struct {
	gw      *Gateway
	srv     *httptest.Server
	audit   *fakeAudit
	ledger  *fakeLedger
	budgets *MemoryBudgets
	cache   *MemoryCache
	// upstreamCalls counts requests that actually reached a fake upstream.
	upstreamCalls func() int
}

// newHarness builds a gateway in front of the given fake upstream handler.
func newHarness(t *testing.T, policy Policy, upstream http.Handler, opts ...func(*Config)) *harness {
	t.Helper()
	t.Setenv(fakeKeyEnv, fakeKeyValue)

	var mu sync.Mutex
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		upstream.ServeHTTP(w, r)
	}))
	t.Cleanup(up.Close)

	tokens := authz.NewStore()
	tokens.Put(authz.Token{
		Token:  callerToken,
		Tenant: "acme",
		Scopes: []authz.Scope{authz.ScopeRun},
		Agents: []string{"researcher"},
	})

	audit := &fakeAudit{}
	ledger := &fakeLedger{}
	budgets := NewMemoryBudgets()
	cache := NewMemoryCache()

	if policy.Token == "" {
		policy.Token = callerToken
	}
	cfg := Config{
		Tokens:   tokens,
		Policies: NewMemoryPolicies(policy),
		Upstreams: map[string]Upstream{
			DialectOpenAI:    {BaseURL: up.URL, KeyEnv: fakeKeyEnv},
			DialectAnthropic: {BaseURL: up.URL, KeyEnv: fakeKeyEnv},
		},
		Audit:   audit,
		Ledger:  ledger,
		Budgets: budgets,
		Cache:   cache,
		Prices: map[string]Price{
			"gpt-4o-mini":       {InputPer1K: 0.01, OutputPer1K: 0.02},
			"claude-3-5-sonnet": {InputPer1K: 0.03, OutputPer1K: 0.06},
		},
	}
	for _, o := range opts {
		o(&cfg)
	}
	gw, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	return &harness{
		gw: gw, srv: srv, audit: audit, ledger: ledger, budgets: budgets, cache: cache,
		upstreamCalls: func() int { mu.Lock(); defer mu.Unlock(); return calls },
	}
}

// post sends a gateway request as the enrolled caller.
func (h *harness) post(t *testing.T, path, body string, hdr ...[2]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+callerToken)
	req.Header.Set(HeaderAgent, "researcher")
	req.Header.Set(HeaderNode, "laptop-1")
	for _, kv := range hdr {
		req.Header.Set(kv[0], kv[1])
	}
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// openAIUpstream answers like an OpenAI chat-completions endpoint and records
// what it saw.
type recordingUpstream struct {
	mu       sync.Mutex
	auth     string
	apiKey   string
	path     string
	body     string
	respBody string
	status   int
}

func (u *recordingUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.auth = r.Header.Get("Authorization")
	u.apiKey = r.Header.Get("x-api-key")
	u.path = r.URL.Path
	u.body = string(b)
	status, body := u.status, u.respBody
	u.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (u *recordingUpstream) snapshot() recordingUpstream {
	u.mu.Lock()
	defer u.mu.Unlock()
	return recordingUpstream{auth: u.auth, apiKey: u.apiKey, path: u.path, body: u.body}
}

const openAIResponse = `{"id":"cmpl-1","model":"gpt-4o-mini","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`

const anthropicResponse = `{"id":"msg-1","model":"claude-3-5-sonnet","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":20,"output_tokens":7}}`

// ---- 3.1 / 3.2: dialects, key injection, metering -----------------------

func TestDialectProxyInjectsKeyAndMeters(t *testing.T) {
	tests := []struct {
		name         string
		path         string
		body         string
		respBody     string
		model        string
		wantUpPath   string
		wantAuth     string
		wantAPIKey   string
		wantPrompt   int
		wantComplete int
		wantCost     float64
	}{
		{
			name: "openai dialect uses bearer", path: OpenAIPrefix + "/chat/completions",
			body:     `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`,
			respBody: openAIResponse, model: "gpt-4o-mini",
			wantUpPath: "/chat/completions", wantAuth: "Bearer " + fakeKeyValue, wantAPIKey: "",
			wantPrompt: 10, wantComplete: 5, wantCost: 10.0/1000*0.01 + 5.0/1000*0.02,
		},
		{
			name: "anthropic dialect uses x-api-key", path: AnthropicPrefix + "/messages",
			body:     `{"model":"claude-3-5-sonnet","messages":[{"role":"user","content":"hi"}]}`,
			respBody: anthropicResponse, model: "claude-3-5-sonnet",
			wantUpPath: "/messages", wantAuth: "", wantAPIKey: fakeKeyValue,
			wantPrompt: 20, wantComplete: 7, wantCost: 20.0/1000*0.03 + 7.0/1000*0.06,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			up := &recordingUpstream{respBody: tc.respBody}
			h := newHarness(t, Policy{Models: []string{"*"}}, up)

			resp := h.post(t, tc.path, tc.body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, body %s", resp.StatusCode, readBody(t, resp))
			}
			if got := readBody(t, resp); got != tc.respBody {
				t.Fatalf("body passthrough = %q, want %q", got, tc.respBody)
			}

			got := up.snapshot()
			if got.path != tc.wantUpPath {
				t.Errorf("upstream path = %q, want %q", got.path, tc.wantUpPath)
			}
			if got.auth != tc.wantAuth {
				t.Errorf("upstream Authorization = %q, want %q", got.auth, tc.wantAuth)
			}
			if got.apiKey != tc.wantAPIKey {
				t.Errorf("upstream x-api-key = %q, want %q", got.apiKey, tc.wantAPIKey)
			}
			if strings.Contains(got.auth, callerToken) || strings.Contains(got.apiKey, callerToken) {
				t.Error("caller token was forwarded upstream; it must be stripped")
			}

			row := h.audit.last(t)
			if row.Outcome != OutcomeOK || row.Status != http.StatusOK {
				t.Errorf("audit outcome/status = %q/%d", row.Outcome, row.Status)
			}
			if row.Tenant != "acme" || row.Agent != "researcher" || row.Node != "laptop-1" {
				t.Errorf("attribution wrong: %+v", row)
			}
			if row.Model != tc.model || row.RequestedModel != tc.model {
				t.Errorf("model = %q/%q, want %q", row.Model, row.RequestedModel, tc.model)
			}
			if row.PromptTokens != tc.wantPrompt || row.CompletionTokens != tc.wantComplete {
				t.Errorf("usage = %d/%d, want %d/%d", row.PromptTokens, row.CompletionTokens, tc.wantPrompt, tc.wantComplete)
			}
			if len(row.Attempts) != 1 || row.Attempts[0].Model != tc.model {
				t.Errorf("attempts = %+v", row.Attempts)
			}

			ledger := h.ledger.all()
			if len(ledger) != 1 {
				t.Fatalf("ledger rows = %d, want 1", len(ledger))
			}
			if diff := ledger[0].CostUSD - tc.wantCost; diff > 1e-9 || diff < -1e-9 {
				t.Errorf("cost = %v, want %v", ledger[0].CostUSD, tc.wantCost)
			}
			if ledger[0].Tenant != "acme" || ledger[0].Model != tc.model || ledger[0].Node != "laptop-1" {
				t.Errorf("ledger attribution wrong: %+v", ledger[0])
			}
		})
	}
}

func TestGatewayRequiresToken(t *testing.T) {
	up := &recordingUpstream{respBody: openAIResponse}
	h := newHarness(t, Policy{Models: []string{"*"}}, up)

	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+OpenAIPrefix+"/chat/completions", strings.NewReader(`{"model":"gpt-4o-mini"}`))
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if h.upstreamCalls() != 0 {
		t.Fatal("unauthenticated request reached the upstream")
	}
}

func TestAgentMustBeAllowlistedByToken(t *testing.T) {
	up := &recordingUpstream{respBody: openAIResponse}
	h := newHarness(t, Policy{Models: []string{"*"}}, up)

	resp := h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"gpt-4o-mini"}`,
		[2]string{HeaderAgent, "not-mine"})
	assertTerminalDenial(t, resp, ReasonAgentNotPermitted)
	if h.upstreamCalls() != 0 {
		t.Fatal("denied request reached the upstream")
	}
	if row := h.audit.last(t); row.Reason != ReasonAgentNotPermitted {
		t.Errorf("audit reason = %q", row.Reason)
	}
}

// assertTerminalDenial checks the response is a machine-readable, NON-retryable
// denial (ADR 0002 friction #3: a retryable status re-charges the meter).
func assertTerminalDenial(t *testing.T, resp *http.Response, wantReason string) {
	t.Helper()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		t.Fatalf("denial status %d is retryable; must be terminal", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("denial status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get(HeaderDenied); got != wantReason {
		t.Errorf("%s = %q, want %q", HeaderDenied, got, wantReason)
	}
	if got := resp.Header.Get(HeaderRetryable); got != "false" {
		t.Errorf("%s = %q, want false", HeaderRetryable, got)
	}
	var body struct {
		Error struct {
			Type      string `json:"type"`
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	raw := readBody(t, resp)
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("denial body is not JSON (%v): %s", err, raw)
	}
	if body.Error.Code != wantReason {
		t.Errorf("denial code = %q, want %q", body.Error.Code, wantReason)
	}
	if body.Error.Retryable {
		t.Error("denial body says retryable:true")
	}
}

// ---- 3.3: model allowlist ----------------------------------------------

func TestModelAllowlist(t *testing.T) {
	tests := []struct {
		name    string
		allowed []string
		model   string
		wantOK  bool
	}{
		{"allowlisted", []string{"gpt-4o-mini"}, "gpt-4o-mini", true},
		{"wildcard", []string{"*"}, "anything", true},
		{"not allowlisted", []string{"gpt-4o-mini"}, "gpt-4o", false},
		{"empty allowlist fails closed", nil, "gpt-4o-mini", false},
		{"missing model in body", []string{"*"}, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			up := &recordingUpstream{respBody: openAIResponse}
			h := newHarness(t, Policy{Models: tc.allowed}, up)

			resp := h.post(t, OpenAIPrefix+"/chat/completions",
				`{"model":"`+tc.model+`","messages":[]}`)
			if tc.wantOK {
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", resp.StatusCode, readBody(t, resp))
				}
				return
			}
			want := ReasonModelNotAllowed
			if tc.model == "" {
				want = ReasonModelMissing
			}
			assertTerminalDenial(t, resp, want)
			if h.upstreamCalls() != 0 {
				t.Fatal("denied request reached the upstream")
			}
			row := h.audit.last(t)
			if row.Outcome != OutcomeDenied || row.Reason != want {
				t.Errorf("audit = %q/%q, want denied/%s", row.Outcome, row.Reason, want)
			}
			if len(h.ledger.all()) != 1 {
				t.Errorf("ledger rows = %d, want 1 (denials are metered too)", len(h.ledger.all()))
			}
		})
	}
}

// ---- 3.4: budgets ------------------------------------------------------

func TestBudgetsAreTerminalAndAudited(t *testing.T) {
	tests := []struct {
		name   string
		policy Policy
		subj   string
	}{
		{
			name: "per-token request budget",
			policy: Policy{Models: []string{"*"},
				TokenBudget: &BudgetLimit{MaxRequests: 1, Window: time.Hour}},
			subj: string(SubjectToken),
		},
		{
			name: "per-agent token budget",
			policy: Policy{Models: []string{"*"},
				AgentBudget: &BudgetLimit{MaxTokens: 10, Window: time.Hour}},
			subj: string(SubjectAgent),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			up := &recordingUpstream{respBody: openAIResponse}
			h := newHarness(t, tc.policy, up)
			body := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`

			// First call goes through and charges the meter (15 tokens).
			if resp := h.post(t, OpenAIPrefix+"/chat/completions", body); resp.StatusCode != http.StatusOK {
				t.Fatalf("first call status = %d", resp.StatusCode)
			}
			callsAfterFirst := h.upstreamCalls()

			// Second call is over budget: terminal, audited, NO upstream call.
			resp := h.post(t, OpenAIPrefix+"/chat/completions", body)
			assertTerminalDenial(t, resp, ReasonBudgetExceeded)
			if h.upstreamCalls() != callsAfterFirst {
				t.Fatal("over-budget request reached the upstream")
			}
			row := h.audit.last(t)
			if row.Outcome != OutcomeDenied || row.Reason != ReasonBudgetExceeded {
				t.Errorf("audit = %q/%q", row.Outcome, row.Reason)
			}
			if row.BudgetSubject != tc.subj {
				t.Errorf("audit budget subject = %q, want %q", row.BudgetSubject, tc.subj)
			}
		})
	}
}

func TestBudgetWindowResets(t *testing.T) {
	up := &recordingUpstream{respBody: openAIResponse}
	now := time.Date(2026, 7, 25, 10, 30, 0, 0, time.UTC)
	h := newHarness(t, Policy{Models: []string{"*"},
		TokenBudget: &BudgetLimit{MaxRequests: 1, Window: time.Hour}}, up,
		func(c *Config) { c.Now = func() time.Time { return now } })
	body := `{"model":"gpt-4o-mini","messages":[]}`

	if resp := h.post(t, OpenAIPrefix+"/chat/completions", body); resp.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d", resp.StatusCode)
	}
	if resp := h.post(t, OpenAIPrefix+"/chat/completions", body); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("second status = %d, want 403", resp.StatusCode)
	}
	// Cross into the next window: the counter resets.
	now = now.Add(time.Hour)
	if resp := h.post(t, OpenAIPrefix+"/chat/completions", body); resp.StatusCode != http.StatusOK {
		t.Fatalf("after window reset status = %d, want 200", resp.StatusCode)
	}
}

// ---- 3.5: fallback chains ---------------------------------------------

func TestFallbackChain(t *testing.T) {
	tests := []struct {
		name         string
		statuses     []int // per-attempt upstream status
		wantStatus   int
		wantAttempts []string
		wantModel    string
	}{
		{
			name: "advance on 5xx", statuses: []int{503, 200},
			wantStatus: 200, wantAttempts: []string{"gpt-4o-mini", "backup-a"}, wantModel: "backup-a",
		},
		{
			name: "never advance on 4xx", statuses: []int{400},
			wantStatus: 400, wantAttempts: []string{"gpt-4o-mini"}, wantModel: "gpt-4o-mini",
		},
		{
			name: "all candidates 5xx", statuses: []int{503, 500, 502},
			wantStatus: 502, wantAttempts: []string{"gpt-4o-mini", "backup-a", "backup-b"}, wantModel: "backup-b",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seenModels []string
			i := 0
			up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				var parsed struct{ Model string }
				_ = json.Unmarshal(b, &parsed)
				mu.Lock()
				seenModels = append(seenModels, parsed.Model)
				status := tc.statuses[min(i, len(tc.statuses)-1)]
				i++
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if status == 200 {
					_, _ = w.Write([]byte(openAIResponse))
				} else {
					_, _ = w.Write([]byte(`{"error":{"message":"upstream says no"}}`))
				}
			})
			h := newHarness(t, Policy{
				Models:    []string{"*"},
				Fallbacks: map[string][]string{"gpt-4o-mini": {"backup-a", "backup-b"}},
			}, up)

			resp := h.post(t, OpenAIPrefix+"/chat/completions",
				`{"model":"gpt-4o-mini","messages":[]}`)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			mu.Lock()
			got := append([]string(nil), seenModels...)
			mu.Unlock()
			if strings.Join(got, ",") != strings.Join(tc.wantAttempts, ",") {
				t.Errorf("upstream saw models %v, want %v", got, tc.wantAttempts)
			}
			row := h.audit.last(t)
			var auditModels []string
			for _, a := range row.Attempts {
				auditModels = append(auditModels, a.Model)
			}
			if strings.Join(auditModels, ",") != strings.Join(tc.wantAttempts, ",") {
				t.Errorf("audited attempts %v, want %v", auditModels, tc.wantAttempts)
			}
			if row.Model != tc.wantModel {
				t.Errorf("audit model = %q, want %q", row.Model, tc.wantModel)
			}
			if row.RequestedModel != "gpt-4o-mini" {
				t.Errorf("requested model = %q", row.RequestedModel)
			}
		})
	}
}

func TestFallbackOnTimeout(t *testing.T) {
	var mu sync.Mutex
	n := 0
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			time.Sleep(200 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(openAIResponse))
	})
	h := newHarness(t, Policy{
		Models:    []string{"*"},
		Fallbacks: map[string][]string{"gpt-4o-mini": {"backup-a"}},
	}, up, func(c *Config) { c.AttemptTimeout = 30 * time.Millisecond })

	resp := h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"gpt-4o-mini","messages":[]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, readBody(t, resp))
	}
	row := h.audit.last(t)
	if len(row.Attempts) != 2 {
		t.Fatalf("attempts = %+v, want 2 (timeout then success)", row.Attempts)
	}
	if row.Attempts[0].Error == "" {
		t.Error("first attempt should record a timeout error")
	}
}

// ---- 3.6: response cache ----------------------------------------------

func TestResponseCache(t *testing.T) {
	body := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}],"temperature":0.2}`

	t.Run("hit serves from cache with no upstream call", func(t *testing.T) {
		up := &recordingUpstream{respBody: openAIResponse}
		h := newHarness(t, Policy{Models: []string{"*"}, CacheTTL: time.Minute}, up)

		first := h.post(t, OpenAIPrefix+"/chat/completions", body)
		if first.StatusCode != http.StatusOK {
			t.Fatalf("first status = %d", first.StatusCode)
		}
		_ = readBody(t, first)
		afterFirst := h.upstreamCalls()

		second := h.post(t, OpenAIPrefix+"/chat/completions", body)
		if second.StatusCode != http.StatusOK {
			t.Fatalf("second status = %d", second.StatusCode)
		}
		if got := readBody(t, second); got != openAIResponse {
			t.Fatalf("cached body = %q", got)
		}
		if second.Header.Get(HeaderCache) != "hit" {
			t.Errorf("%s = %q, want hit", HeaderCache, second.Header.Get(HeaderCache))
		}
		if h.upstreamCalls() != afterFirst {
			t.Fatal("cache hit still called the upstream")
		}
		row := h.audit.last(t)
		if row.Outcome != OutcomeCacheHit || !row.CacheHit {
			t.Errorf("audit outcome = %q, cacheHit = %v", row.Outcome, row.CacheHit)
		}
		if row.CostUSD != 0 {
			t.Errorf("cache hit cost = %v, want 0", row.CostUSD)
		}
		ledger := h.ledger.all()
		last := ledger[len(ledger)-1]
		if !last.CacheHit || last.CostUSD != 0 {
			t.Errorf("ledger cache-hit row = %+v", last)
		}
	})

	t.Run("cache is opt-in per token", func(t *testing.T) {
		up := &recordingUpstream{respBody: openAIResponse}
		h := newHarness(t, Policy{Models: []string{"*"}}, up) // no CacheTTL

		h.post(t, OpenAIPrefix+"/chat/completions", body)
		h.post(t, OpenAIPrefix+"/chat/completions", body)
		if h.upstreamCalls() != 2 {
			t.Fatalf("upstream calls = %d, want 2 (cache disabled)", h.upstreamCalls())
		}
	})

	t.Run("expired entry is not served", func(t *testing.T) {
		up := &recordingUpstream{respBody: openAIResponse}
		now := time.Date(2026, 7, 25, 9, 0, 0, 0, time.UTC)
		h := newHarness(t, Policy{Models: []string{"*"}, CacheTTL: time.Minute}, up,
			func(c *Config) { c.Now = func() time.Time { return now } })

		h.post(t, OpenAIPrefix+"/chat/completions", body)
		now = now.Add(2 * time.Minute)
		h.post(t, OpenAIPrefix+"/chat/completions", body)
		if h.upstreamCalls() != 2 {
			t.Fatalf("upstream calls = %d, want 2 (entry expired)", h.upstreamCalls())
		}
	})

	t.Run("differing requests do not collide", func(t *testing.T) {
		up := &recordingUpstream{respBody: openAIResponse}
		h := newHarness(t, Policy{Models: []string{"*"}, CacheTTL: time.Minute}, up)
		variants := []string{
			`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"a"}]}`,
			`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"b"}]}`,
			`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"a"}],"temperature":0.9}`,
			`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"a"}],"tools":[{"type":"function"}]}`,
			`{"model":"other-model","messages":[{"role":"user","content":"a"}]}`,
		}
		for _, v := range variants {
			h.post(t, OpenAIPrefix+"/chat/completions", v)
		}
		if h.upstreamCalls() != len(variants) {
			t.Fatalf("upstream calls = %d, want %d", h.upstreamCalls(), len(variants))
		}
		// Whitespace-only differences ARE the same request.
		h.post(t, OpenAIPrefix+"/chat/completions",
			`{"model":"gpt-4o-mini",  "messages":[ {"role":"user","content":"a"} ]}`)
		if h.upstreamCalls() != len(variants) {
			t.Fatalf("normalization failed: upstream calls = %d", h.upstreamCalls())
		}
	})

	t.Run("streaming responses are never cached", func(t *testing.T) {
		up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
				"data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4,\"total_tokens\":7}}\n\ndata: [DONE]\n\n"))
		})
		h := newHarness(t, Policy{Models: []string{"*"}, CacheTTL: time.Minute}, up)
		streamBody := `{"model":"gpt-4o-mini","messages":[],"stream":true}`

		first := h.post(t, OpenAIPrefix+"/chat/completions", streamBody)
		if got := readBody(t, first); !strings.Contains(got, "data:") {
			t.Fatalf("stream body = %q", got)
		}
		h.post(t, OpenAIPrefix+"/chat/completions", streamBody)
		if h.upstreamCalls() != 2 {
			t.Fatalf("upstream calls = %d, want 2 (streams never cached)", h.upstreamCalls())
		}
		if n := h.cache.Len(); n != 0 {
			t.Fatalf("cache holds %d streaming entries, want 0", n)
		}
		// Usage sniffed out of the SSE stream is still metered.
		row := h.audit.last(t)
		if row.PromptTokens != 3 || row.CompletionTokens != 4 {
			t.Errorf("streamed usage = %d/%d, want 3/4", row.PromptTokens, row.CompletionTokens)
		}
		if !row.Streamed {
			t.Error("audit row should be marked streamed")
		}
	})
}

// ---- 3.7: audit + ledger for every call -------------------------------

func TestAuditAndLedgerForEveryCall(t *testing.T) {
	up := &recordingUpstream{respBody: openAIResponse}
	h := newHarness(t, Policy{
		Models:      []string{"gpt-4o-mini"},
		CacheTTL:    time.Minute,
		TokenBudget: &BudgetLimit{MaxRequests: 3, Window: time.Hour},
	}, up)
	body := `{"model":"gpt-4o-mini","messages":[]}`

	h.post(t, OpenAIPrefix+"/chat/completions", body)                             // ok
	h.post(t, OpenAIPrefix+"/chat/completions", body)                             // cache hit
	h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"nope","messages":[]}`) // denied
	h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"gpt-4o-mini","x":1}`)  // ok
	h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"gpt-4o-mini","x":2}`)  // over budget
	wantOutcomes := []Outcome{OutcomeOK, OutcomeCacheHit, OutcomeDenied, OutcomeOK, OutcomeDenied}

	rows := h.audit.all()
	if len(rows) != len(wantOutcomes) {
		t.Fatalf("audit rows = %d, want %d (%+v)", len(rows), len(wantOutcomes), rows)
	}
	ledger := h.ledger.all()
	if len(ledger) != len(wantOutcomes) {
		t.Fatalf("ledger rows = %d, want %d", len(ledger), len(wantOutcomes))
	}
	for i, want := range wantOutcomes {
		if rows[i].Outcome != want {
			t.Errorf("row %d outcome = %q, want %q", i, rows[i].Outcome, want)
		}
		if rows[i].Token != callerToken || rows[i].Tenant != "acme" {
			t.Errorf("row %d attribution = %+v", i, rows[i])
		}
		if rows[i].At.IsZero() {
			t.Errorf("row %d has zero timestamp", i)
		}
		if ledger[i].Outcome != want {
			t.Errorf("ledger %d outcome = %q, want %q", i, ledger[i].Outcome, want)
		}
	}
}

// ---- construction + header hygiene -------------------------------------

func TestNewRejectsUnsafeConfig(t *testing.T) {
	valid := func() Config {
		return Config{
			Tokens:    authz.NewStore(),
			Policies:  NewMemoryPolicies(),
			Upstreams: map[string]Upstream{DialectOpenAI: {BaseURL: "http://up", KeyEnv: "SOME_ENV_NAME"}},
			Audit:     &fakeAudit{},
			Ledger:    &fakeLedger{},
		}
	}
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"no token store", func(c *Config) { c.Tokens = nil }},
		{"no policies", func(c *Config) { c.Policies = nil }},
		{"no upstreams", func(c *Config) { c.Upstreams = nil }},
		{"no audit writer", func(c *Config) { c.Audit = nil }},
		{"no ledger writer", func(c *Config) { c.Ledger = nil }},
		{"unknown dialect", func(c *Config) {
			c.Upstreams = map[string]Upstream{"bedrock": {BaseURL: "http://up", KeyEnv: "SOME_ENV_NAME"}}
		}},
		{"upstream without key env NAME", func(c *Config) {
			c.Upstreams = map[string]Upstream{DialectOpenAI: {BaseURL: "http://up"}}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid()
			tc.mutate(&cfg)
			if _, err := New(cfg); err == nil {
				t.Fatal("New accepted an unsafe config")
			}
		})
	}
	if _, err := New(valid()); err != nil {
		t.Fatalf("New rejected a valid config: %v", err)
	}
}

func TestCallerCannotSmuggleOrOverrideCredentials(t *testing.T) {
	up := &recordingUpstream{respBody: openAIResponse}
	h := newHarness(t, Policy{Models: []string{"*"}}, up)

	resp := h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"gpt-4o-mini","messages":[]}`,
		[2]string{"x-api-key", "caller-supplied-key"},
		[2]string{"Cookie", "session=caller-cookie"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	got := up.snapshot()
	if got.apiKey != "" {
		t.Errorf("caller's x-api-key reached the upstream: %q", got.apiKey)
	}
	if got.auth != "Bearer "+fakeKeyValue {
		t.Errorf("upstream Authorization = %q, want the injected key", got.auth)
	}
}

func TestConcurrentCallsAreMeteredOnce(t *testing.T) {
	up := &recordingUpstream{respBody: openAIResponse}
	now := time.Date(2026, 7, 25, 12, 0, 0, 0, time.UTC)
	h := newHarness(t, Policy{Models: []string{"*"},
		TokenBudget: &BudgetLimit{MaxTokens: 1_000_000, Window: time.Hour}}, up,
		func(c *Config) { c.Now = func() time.Time { return now } })

	const n = 12
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := `{"model":"gpt-4o-mini","messages":[],"n":` + string(rune('0'+i%10)) + `}`
			req, err := http.NewRequest(http.MethodPost, h.srv.URL+OpenAIPrefix+"/chat/completions", strings.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			req.Header.Set("Authorization", "Bearer "+callerToken)
			req.Header.Set(HeaderAgent, "researcher")
			resp, err := h.srv.Client().Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}(i)
	}
	wg.Wait()

	if got := len(h.audit.all()); got != n {
		t.Fatalf("audit rows = %d, want %d", got, n)
	}
	usage, _ := h.budgets.Usage(context.Background(), BudgetSubject{Kind: SubjectToken, Tenant: "acme", ID: callerToken}, BudgetLimit{Window: time.Hour}.windowStart(now))
	if usage.Requests != n || usage.Tokens != n*15 {
		t.Fatalf("charged %+v, want %d requests / %d tokens", usage, n, n*15)
	}
}
