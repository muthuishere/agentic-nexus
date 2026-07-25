package store

import (
	"sync"
	"testing"
	"time"
)

func gatewayCases() []storeCase {
	return []storeCase{
		{"gateway audit one row per call", caseGatewayAuditPerCall},
		{"gateway audit filters", caseGatewayAuditFilters},
		{"gateway audit carries no credential", caseGatewayAuditNoCredential},
		{"budget usage accumulates", caseBudgetUsageAccumulates},
		{"budget window resets", caseBudgetWindowResets},
		{"budget scopes are independent", caseBudgetScopes},
		{"gateway budget counters are keyed by window", caseGatewayBudgetUsage},
		{"gateway budget charges accumulate atomically", caseGatewayBudgetConcurrentCharge},
		{"llm cache hit miss and expiry", caseLLMCache},
		{"llm cache expiry honours a caller clock", caseLLMCacheCallerClock},
	}
}

func caseGatewayAuditPerCall(t *testing.T, f *fixture) {
	s := f.open(t)
	at := time.Date(2026, 7, 24, 11, 0, 0, 0, time.UTC)
	// One row per call: an allowed call, a denial, and a cache hit.
	rows := []GatewayAudit{
		{Tenant: "acme", TokenID: "tok-1", Agent: "reviewer", Node: "n1", Dialect: "openai",
			RequestedModel: "gpt-x", Model: "gpt-x", Outcome: GatewayOutcomeOK, StatusCode: 200,
			Attempts: `["gpt-x"]`, PromptTokens: 100, CompletionTokens: 20, CostUSD: 0.004, LatencyMS: 512, At: at},
		{Tenant: "acme", TokenID: "tok-1", Agent: "reviewer", Dialect: "openai",
			RequestedModel: "forbidden-model", Outcome: GatewayOutcomeDenied, Reason: ReasonModelNotAllowed,
			StatusCode: 403, At: at.Add(time.Second)},
		{Tenant: "acme", TokenID: "tok-2", Agent: "digest", Dialect: "anthropic",
			RequestedModel: "claude-x", Model: "claude-x", Outcome: GatewayOutcomeCacheHit, StatusCode: 200,
			PromptTokens: 100, CompletionTokens: 20, CostUSD: 0, CacheHit: true, At: at.Add(2 * time.Second)},
	}
	for i, r := range rows {
		id, err := s.AppendGatewayAudit(r)
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		if id == 0 {
			t.Fatalf("append %d: no id", i)
		}
	}
	got, err := s.ListGatewayAudit(GatewayAuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 audit rows, got %d", len(got))
	}
	// Newest first.
	if got[0].Outcome != GatewayOutcomeCacheHit || !got[0].CacheHit || got[0].CostUSD != 0 {
		t.Fatalf("cache hit row: %+v", got[0])
	}
	if got[1].Outcome != GatewayOutcomeDenied || got[1].Reason != ReasonModelNotAllowed || got[1].Model != "" {
		t.Fatalf("denial row: %+v", got[1])
	}
	if got[2].PromptTokens != 100 || got[2].CompletionTokens != 20 || got[2].CostUSD != 0.004 || got[2].LatencyMS != 512 {
		t.Fatalf("ok row: %+v", got[2])
	}
	if !got[2].At.Equal(at) {
		t.Fatalf("timestamp: %v", got[2].At)
	}
}

func caseGatewayAuditFilters(t *testing.T, f *fixture) {
	s := f.open(t)
	at := time.Date(2026, 7, 24, 11, 0, 0, 0, time.UTC)
	seed := []GatewayAudit{
		{Tenant: "t1", TokenID: "k1", Agent: "a", Model: "m1", Outcome: GatewayOutcomeOK, At: at},
		{Tenant: "t1", TokenID: "k2", Agent: "b", Model: "m2", Outcome: GatewayOutcomeDenied, Reason: ReasonOverBudget, At: at.Add(time.Second)},
		{Tenant: "t2", TokenID: "k3", Agent: "a", Model: "m1", Outcome: GatewayOutcomeError, At: at.Add(2 * time.Second)},
	}
	for _, r := range seed {
		if _, err := s.AppendGatewayAudit(r); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		filter GatewayAuditFilter
		want   int
	}{
		{"all", GatewayAuditFilter{}, 3},
		{"by tenant", GatewayAuditFilter{Tenant: "t1"}, 2},
		{"by token", GatewayAuditFilter{TokenID: "k2"}, 1},
		{"by agent", GatewayAuditFilter{Agent: "a"}, 2},
		{"by outcome", GatewayAuditFilter{Outcome: GatewayOutcomeDenied}, 1},
		{"since", GatewayAuditFilter{Since: at.Add(time.Second)}, 2},
		{"limit", GatewayAuditFilter{Limit: 1}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.ListGatewayAudit(tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tc.want {
				t.Fatalf("got %d rows, want %d: %+v", len(got), tc.want, got)
			}
		})
	}
}

// caseGatewayAuditNoCredential pins the security shape: the audit partition has
// columns for a token IDENTIFIER and nothing that could hold a provider key
// value, and nothing a caller writes can smuggle one in.
func caseGatewayAuditNoCredential(t *testing.T, f *fixture) {
	s := f.open(t)
	cols, err := s.allColumns()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"id": true, "tenant": true, "token_id": true, "agent": true, "node": true,
		"dialect": true, "path": true, "requested_model": true, "model": true,
		"outcome": true, "reason": true, "status_code": true, "attempts": true,
		"budget_subject": true, "prompt_tokens": true, "completion_tokens": true,
		"total_tokens": true, "cost_usd": true, "cache_hit": true, "streamed": true,
		"latency_ms": true, "at": true,
	}
	found := map[string]bool{}
	for _, c := range cols {
		if c.table == "gateway_audit" {
			found[c.column] = true
		}
	}
	if len(found) == 0 {
		t.Fatal("gateway_audit not found")
	}
	for c := range found {
		if !want[c] {
			t.Fatalf("unexpected gateway_audit column %q: the audit row must have nowhere to put a provider credential", c)
		}
	}
	for c := range want {
		if !found[c] {
			t.Fatalf("missing gateway_audit column %q", c)
		}
	}
}

func caseBudgetUsageAccumulates(t *testing.T, f *fixture) {
	s := f.open(t)
	now := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	b := Budget{Scope: BudgetScopeToken, Subject: "tok-1", Tenant: "acme",
		LimitUSD: 1.0, Window: time.Hour, WindowStart: now}
	if err := s.SetBudget(b); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, ok, err := s.GetBudget(BudgetScopeToken, "tok-1")
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if got.LimitUSD != 1.0 || got.Window != time.Hour || got.SpentUSD != 0 {
		t.Fatalf("fresh budget: %+v", got)
	}
	after, err := s.AddBudgetUsage(BudgetScopeToken, "tok-1", 0.25, 100, 50, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if after.SpentUSD != 0.25 || after.PromptTokens != 100 || after.CompletionTokens != 50 || after.Calls != 1 {
		t.Fatalf("after first call: %+v", after)
	}
	after, err = s.AddBudgetUsage(BudgetScopeToken, "tok-1", 0.5, 10, 5, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if after.SpentUSD != 0.75 || after.Calls != 2 || after.PromptTokens != 110 {
		t.Fatalf("after second call: %+v", after)
	}
	if after.SpentUSD >= after.LimitUSD {
		t.Fatalf("should still be under budget: %+v", after)
	}
	// Over the limit is reported, not enforced here: the gateway decides.
	after, err = s.AddBudgetUsage(BudgetScopeToken, "tok-1", 0.5, 0, 0, now.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if after.SpentUSD != 1.25 || after.SpentUSD < after.LimitUSD {
		t.Fatalf("over budget state: %+v", after)
	}
	// Re-setting limits must not zero accumulated usage.
	b.LimitUSD = 5
	if err := s.SetBudget(b); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.GetBudget(BudgetScopeToken, "tok-1")
	if got.LimitUSD != 5 || got.SpentUSD != 1.25 {
		t.Fatalf("after limit change: %+v", got)
	}
}

func caseBudgetWindowResets(t *testing.T, f *fixture) {
	s := f.open(t)
	start := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	if err := s.SetBudget(Budget{Scope: BudgetScopeAgent, Subject: "reviewer", LimitUSD: 2,
		Window: time.Hour, WindowStart: start}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddBudgetUsage(BudgetScopeAgent, "reviewer", 1.5, 10, 10, start.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name      string
		at        time.Time
		cost      float64
		wantSpent float64
		wantStart time.Time
		wantCalls int
	}{
		{"inside window accumulates", start.Add(45 * time.Minute), 0.25, 1.75, start, 2},
		{"past window resets", start.Add(90 * time.Minute), 0.5, 0.5, start.Add(time.Hour), 1},
		{"next window accumulates again", start.Add(100 * time.Minute), 0.5, 1.0, start.Add(time.Hour), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.AddBudgetUsage(BudgetScopeAgent, "reviewer", tc.cost, 0, 0, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			if got.SpentUSD != tc.wantSpent {
				t.Fatalf("spent=%v want %v", got.SpentUSD, tc.wantSpent)
			}
			if !got.WindowStart.Equal(tc.wantStart) {
				t.Fatalf("window_start=%v want %v", got.WindowStart, tc.wantStart)
			}
			if got.Calls != tc.wantCalls {
				t.Fatalf("calls=%d want %d", got.Calls, tc.wantCalls)
			}
		})
	}
	// A budget-less subject must be usable too: usage is tracked with no limit.
	got, err := s.AddBudgetUsage(BudgetScopeToken, "unbudgeted", 0.1, 1, 1, start)
	if err != nil {
		t.Fatalf("unbudgeted subject: %v", err)
	}
	if got.LimitUSD != 0 || got.SpentUSD != 0.1 {
		t.Fatalf("unbudgeted: %+v", got)
	}
}

func caseBudgetScopes(t *testing.T, f *fixture) {
	s := f.open(t)
	now := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	// Same subject name in two scopes is two independent counters.
	for _, scope := range []string{BudgetScopeToken, BudgetScopeAgent} {
		if err := s.SetBudget(Budget{Scope: scope, Subject: "shared", LimitUSD: 1, Window: time.Hour, WindowStart: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddBudgetUsage(BudgetScopeToken, "shared", 0.3, 0, 0, now); err != nil {
		t.Fatal(err)
	}
	tok, _, _ := s.GetBudget(BudgetScopeToken, "shared")
	ag, _, _ := s.GetBudget(BudgetScopeAgent, "shared")
	if tok.SpentUSD != 0.3 || ag.SpentUSD != 0 {
		t.Fatalf("scopes leaked: token=%+v agent=%+v", tok, ag)
	}
	list, err := s.ListBudgets()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("want 2 budgets, got %+v", list)
	}
	if _, ok, err := s.GetBudget(BudgetScopeToken, "nobody"); err != nil || ok {
		t.Fatalf("absent budget: ok=%v err=%v", ok, err)
	}
	if _, err := s.AddBudgetUsage("bogus-scope", "x", 1, 0, 0, now); err == nil {
		t.Fatal("unknown budget scope must be rejected")
	}
}

func caseLLMCache(t *testing.T, f *fixture) {
	s := f.open(t)
	now := time.Date(2026, 7, 24, 13, 0, 0, 0, time.UTC)
	clock := now
	s.SetClock(func() time.Time { return clock })

	if _, ok, err := s.GetLLMCache("k1"); err != nil || ok {
		t.Fatalf("cold miss: ok=%v err=%v", ok, err)
	}
	e := CacheEntry{Key: "k1", Model: "gpt-x", Response: `{"choices":[]}`,
		Status: 200, ContentType: "application/json",
		PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15,
		CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}
	if err := s.PutLLMCache(e); err != nil {
		t.Fatalf("put: %v", err)
	}
	got, ok, err := s.GetLLMCache("k1")
	if err != nil || !ok {
		t.Fatalf("hit: %v ok=%v", err, ok)
	}
	if got.Response != `{"choices":[]}` || got.Model != "gpt-x" || got.PromptTokens != 10 {
		t.Fatalf("entry: %+v", got)
	}
	if got.Status != 200 || got.ContentType != "application/json" || got.TotalTokens != 15 {
		t.Fatalf("a cached response is a status + content type + body: %+v", got)
	}
	// Overwriting the same key replaces the entry, never duplicates it.
	e.Response = `{"choices":[1]}`
	if err := s.PutLLMCache(e); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.GetLLMCache("k1")
	if got.Response != `{"choices":[1]}` {
		t.Fatalf("overwrite: %+v", got)
	}
	// Expiry is read-side, from the injected clock — no sweeper needed.
	clock = now.Add(11 * time.Minute)
	if _, ok, err := s.GetLLMCache("k1"); err != nil || ok {
		t.Fatalf("expired entry must miss: ok=%v err=%v", ok, err)
	}
	n, err := s.PurgeExpiredLLMCache()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("purged %d, want 1", n)
	}
	if n, err := s.PurgeExpiredLLMCache(); err != nil || n != 0 {
		t.Fatalf("second purge: n=%d err=%v", n, err)
	}
}

// caseGatewayBudgetUsage pins design D4's counter model: the GATEWAY owns window
// arithmetic, so a counter is keyed by the window it belongs to and a reset is
// simply a different key — never a sweeper, and never a forgiven charge.
func caseGatewayBudgetUsage(t *testing.T, f *fixture) {
	s := f.open(t)
	w0 := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	w1 := w0.Add(time.Hour)

	if _, ok, err := s.GatewayBudgetUsage(BudgetScopeToken, "acme", "digest-1", w0); err != nil || ok {
		t.Fatalf("cold read: ok=%v err=%v", ok, err)
	}
	charges := []struct {
		scope, tenant, subject string
		window                 time.Time
		delta                  GatewayUsage
	}{
		{BudgetScopeToken, "acme", "digest-1", w0, GatewayUsage{Requests: 1, Tokens: 100, CostUSD: 0.01}},
		{BudgetScopeToken, "acme", "digest-1", w0, GatewayUsage{Requests: 1, Tokens: 50, CostUSD: 0.02}},
		{BudgetScopeToken, "acme", "digest-1", w1, GatewayUsage{Requests: 1, Tokens: 7, CostUSD: 0.5}},
		{BudgetScopeToken, "other", "digest-1", w0, GatewayUsage{Requests: 1, Tokens: 3, CostUSD: 0.3}},
		{BudgetScopeAgent, "acme", "reviewer", w0, GatewayUsage{Requests: 1, Tokens: 9, CostUSD: 0.09}},
	}
	for i, c := range charges {
		if err := s.ChargeGatewayBudget(c.scope, c.tenant, c.subject, c.window, c.delta); err != nil {
			t.Fatalf("charge %d: %v", i, err)
		}
	}
	reads := []struct {
		name                   string
		scope, tenant, subject string
		window                 time.Time
		want                   GatewayUsage
	}{
		{"same window accumulates", BudgetScopeToken, "acme", "digest-1", w0,
			GatewayUsage{Requests: 2, Tokens: 150, CostUSD: 0.03}},
		{"next window starts clean", BudgetScopeToken, "acme", "digest-1", w1,
			GatewayUsage{Requests: 1, Tokens: 7, CostUSD: 0.5}},
		{"another tenant is a different counter", BudgetScopeToken, "other", "digest-1", w0,
			GatewayUsage{Requests: 1, Tokens: 3, CostUSD: 0.3}},
		{"another scope is a different counter", BudgetScopeAgent, "acme", "reviewer", w0,
			GatewayUsage{Requests: 1, Tokens: 9, CostUSD: 0.09}},
	}
	for _, tc := range reads {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := s.GatewayBudgetUsage(tc.scope, tc.tenant, tc.subject, tc.window)
			if err != nil || !ok {
				t.Fatalf("read: ok=%v err=%v", ok, err)
			}
			if got.Requests != tc.want.Requests || got.Tokens != tc.want.Tokens ||
				!almostEqual(got.CostUSD, tc.want.CostUSD) {
				t.Fatalf("usage = %+v, want %+v", got, tc.want)
			}
		})
	}
	// An unknown scope is rejected, never interpolated.
	if err := s.ChargeGatewayBudget("bogus", "acme", "x", w0, GatewayUsage{Requests: 1}); err == nil {
		t.Fatal("unknown gateway budget scope must be rejected")
	}
	if _, _, err := s.GatewayBudgetUsage("bogus", "acme", "x", w0); err == nil {
		t.Fatal("unknown gateway budget scope must be rejected on read too")
	}
}

// caseGatewayBudgetConcurrentCharge is the reason Charge is one statement: the
// gateway charges concurrently, and a read-modify-write would lose calls.
func caseGatewayBudgetConcurrentCharge(t *testing.T, f *fixture) {
	s := f.open(t)
	w0 := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	const n = 40
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.ChargeGatewayBudget(BudgetScopeToken, "acme", "digest-1", w0,
				GatewayUsage{Requests: 1, Tokens: 10, CostUSD: 0.001})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent charge: %v", err)
		}
	}
	got, ok, err := s.GatewayBudgetUsage(BudgetScopeToken, "acme", "digest-1", w0)
	if err != nil || !ok {
		t.Fatalf("read: ok=%v err=%v", ok, err)
	}
	if got.Requests != n || got.Tokens != 10*n {
		t.Fatalf("usage = %+v, want %d requests / %d tokens", got, n, 10*n)
	}
}

// caseLLMCacheCallerClock covers the consumer that carries its own clock (the
// gateway passes the request timestamp): expiry is still enforced on the read.
func caseLLMCacheCallerClock(t *testing.T, f *fixture) {
	s := f.open(t)
	// The store clock is deliberately parked in the past, so a pass here can only
	// come from the caller's clock being honoured.
	stored := time.Date(2026, 7, 24, 13, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return stored })
	if err := s.PutLLMCache(CacheEntry{Key: "k1", Response: "body", Status: 200,
		CreatedAt: stored, ExpiresAt: stored.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"live at the caller's now", stored.Add(30 * time.Second), true},
		{"expired at the caller's now", stored.Add(2 * time.Minute), false},
		{"exactly at expiry is expired", stored.Add(time.Minute), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok, err := s.GetLLMCacheAt("k1", tc.now)
			if err != nil {
				t.Fatal(err)
			}
			if ok != tc.want {
				t.Fatalf("hit = %v, want %v", ok, tc.want)
			}
		})
	}
}

// almostEqual compares accumulated float money without pinning FP noise.
func almostEqual(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 1e-9
}
