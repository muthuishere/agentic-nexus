package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// seedCost writes the ops-view fixture: two tenants, two agents, two models,
// two nodes, and one cache hit that cost nothing but is still a row.
func seedCost(t *testing.T, s *Server) time.Time {
	t.Helper()
	t0 := time.Date(2026, 7, 24, 15, 0, 0, 0, time.UTC)
	rows := []store.CostEntry{
		{Tenant: "acme", TokenID: "tok-a", Agent: "reviewer", Model: "gpt-x", Node: "n1", RunID: "r1",
			PromptTokens: 1000, CompletionTokens: 200, TotalTokens: 1200, CostUSD: 0.5, At: t0},
		{Tenant: "acme", TokenID: "tok-a", Agent: "digest", Model: "gpt-x", Node: "n1", RunID: "r2",
			PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150, CostUSD: 0.25, At: t0.Add(time.Minute)},
		{Tenant: "globex", TokenID: "tok-b", Agent: "reviewer", Model: "claude-x", Node: "n2", RunID: "r3",
			PromptTokens: 400, CompletionTokens: 100, TotalTokens: 500, CostUSD: 1.0, At: t0.Add(2 * time.Minute)},
		// No price for this model: the cost is 0 and the row still exists.
		{Tenant: "globex", TokenID: "tok-b", Agent: "reviewer", Model: "free-x", Node: "n2", RunID: "r4",
			PromptTokens: 400, CompletionTokens: 100, TotalTokens: 500, CostUSD: 0, CacheHit: true, At: t0.Add(3 * time.Minute)},
	}
	for i, e := range rows {
		if _, err := s.Store.AppendCost(e); err != nil {
			t.Fatalf("seed cost %d: %v", i, err)
		}
	}
	return t0
}

func TestCostAPITotalsAndRows(t *testing.T) {
	s := newTestServer(t)
	// A dev-mode server has no caller tenant, so it sees the whole ledger — which
	// is what makes the unscoped totals assertable here.
	s.DevMode = true
	t0 := seedCost(t, s)

	w := do(t, s, "GET", "/api/cost", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("cost: %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	total, _ := body["total"].(map[string]any)
	if total == nil {
		t.Fatalf("no total: %v", body)
	}
	if total["calls"] != float64(4) || total["cost_usd"] != 1.75 {
		t.Fatalf("total: %v", total)
	}
	if total["prompt_tokens"] != float64(1900) || total["total_tokens"] != float64(2350) {
		t.Fatalf("token totals: %v", total)
	}
	entries, _ := body["entries"].([]any)
	if len(entries) != 4 {
		t.Fatalf("want 4 entries, got %d: %v", len(entries), body)
	}
	// Newest first, and the unpriced cache hit is a real row with zero cost.
	first, _ := entries[0].(map[string]any)
	if first["run_id"] != "r4" || first["cost_usd"] != float64(0) || first["cache_hit"] != true {
		t.Fatalf("newest row: %v", first)
	}

	// Filters map onto CostFilter, one param at a time.
	cases := []struct {
		name      string
		query     string
		wantCalls int
		wantCost  float64
	}{
		{"agent", "?agent=reviewer", 3, 1.5},
		{"model", "?model=gpt-x", 2, 0.75},
		{"token", "?token=tok-a", 2, 0.75},
		{"node", "?node=n2", 2, 1.0},
		{"tenant", "?tenant=globex", 2, 1.0},
		{"run", "?run=r1", 1, 0.5},
		{"since", "?since=" + t0.Add(time.Minute).Format(time.RFC3339), 3, 1.25},
		{"until", "?until=" + t0.Add(time.Minute).Format(time.RFC3339), 2, 0.75},
		{"combined", "?agent=reviewer&model=claude-x", 1, 1.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decode(t, do(t, s, "GET", "/api/cost"+tc.query, "", ""))
			total, _ := got["total"].(map[string]any)
			if total["calls"] != float64(tc.wantCalls) || total["cost_usd"] != tc.wantCost {
				t.Fatalf("total: %v want calls=%d cost=%v", total, tc.wantCalls, tc.wantCost)
			}
			entries, _ := got["entries"].([]any)
			if len(entries) != tc.wantCalls {
				t.Fatalf("rows: got %d want %d", len(entries), tc.wantCalls)
			}
		})
	}

	// limit caps the rows but never the total: the total is the whole slice.
	got := decode(t, do(t, s, "GET", "/api/cost?limit=1", "", ""))
	if entries, _ := got["entries"].([]any); len(entries) != 1 {
		t.Fatalf("limit=1 returned %d rows", len(entries))
	}
	if total, _ := got["total"].(map[string]any); total["calls"] != float64(4) {
		t.Fatalf("limit must not change the total: %v", total)
	}

	// An empty ledger slice is [] and a zero total, never null.
	got = decode(t, do(t, s, "GET", "/api/cost?agent=nobody", "", ""))
	entries, ok := got["entries"].([]any)
	if !ok || len(entries) != 0 {
		t.Fatalf("empty entries: %v", got["entries"])
	}
}

func TestCostByDimension(t *testing.T) {
	s := newTestServer(t)
	s.DevMode = true
	seedCost(t, s)

	cases := []struct {
		dim   string
		want  map[string]float64 // key -> cost_usd
		canon string
	}{
		{dim: "agent", canon: "agent", want: map[string]float64{"reviewer": 1.5, "digest": 0.25}},
		{dim: "model", canon: "model", want: map[string]float64{"gpt-x": 0.75, "claude-x": 1.0, "free-x": 0}},
		{dim: "node", canon: "node", want: map[string]float64{"n1": 0.75, "n2": 1.0}},
		{dim: "tenant", canon: "tenant", want: map[string]float64{"acme": 0.75, "globex": 1.0}},
		{dim: "token", canon: "token_id", want: map[string]float64{"tok-a": 0.75, "tok-b": 1.0}},
		{dim: "token_id", canon: "token_id", want: map[string]float64{"tok-a": 0.75, "tok-b": 1.0}},
	}
	for _, tc := range cases {
		t.Run(tc.dim, func(t *testing.T) {
			w := do(t, s, "GET", "/api/cost/by/"+tc.dim, "", "")
			if w.Code != http.StatusOK {
				t.Fatalf("by/%s: %d %s", tc.dim, w.Code, w.Body.String())
			}
			body := decode(t, w)
			if body["dimension"] != tc.canon {
				t.Fatalf("dimension echoed as %v, want %q", body["dimension"], tc.canon)
			}
			groups, _ := body["groups"].([]any)
			if len(groups) != len(tc.want) {
				t.Fatalf("got %d groups, want %d: %v", len(groups), len(tc.want), groups)
			}
			var sum float64
			for _, raw := range groups {
				g, _ := raw.(map[string]any)
				key, _ := g["key"].(string)
				want, ok := tc.want[key]
				if !ok {
					t.Fatalf("unexpected group %q", key)
				}
				if g["cost_usd"] != want {
					t.Fatalf("group %q cost = %v, want %v", key, g["cost_usd"], want)
				}
				sum += want
			}
			// The groups reconcile with the total the same call reports.
			total, _ := body["total"].(map[string]any)
			if total["cost_usd"] != sum {
				t.Fatalf("total %v does not reconcile with groups (%v)", total["cost_usd"], sum)
			}
		})
	}

	// A filter narrows an aggregate exactly as it narrows the rows.
	body := decode(t, do(t, s, "GET", "/api/cost/by/agent?tenant=acme", "", ""))
	if groups, _ := body["groups"].([]any); len(groups) != 2 {
		t.Fatalf("filtered aggregate: %v", groups)
	}
}

// TestCostRejectsUnknownDimension is the SQL-injection guard at the HTTP edge:
// an unknown dimension is a 400, never interpolated into a query.
func TestCostRejectsUnknownDimension(t *testing.T) {
	s := newTestServer(t)
	s.DevMode = true
	seedCost(t, s)

	tests := []struct {
		name, path string
		want       int
	}{
		{"unknown dimension", "/api/cost/by/prompt_tokens", http.StatusBadRequest},
		{"sql injection attempt", "/api/cost/by/cost_usd%3B%20DROP%20TABLE%20cost_ledger", http.StatusBadRequest},
		{"empty dimension", "/api/cost/by/", http.StatusNotFound},
		{"bad since", "/api/cost?since=yesterday", http.StatusBadRequest},
		{"bad until", "/api/cost?until=1753000000", http.StatusBadRequest},
		{"bad limit", "/api/cost?limit=lots", http.StatusBadRequest},
		{"negative limit", "/api/cost?limit=-1", http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, "GET", tc.path, "", ""); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
	// The table is still there — the rejected dimension changed nothing.
	if body := decode(t, do(t, s, "GET", "/api/cost", "", "")); body["total"] == nil {
		t.Fatalf("ledger unreadable after a rejected dimension: %v", body)
	}
}

// TestCostIsTenantScoped: a caller with a tenant sees only its own rows, and
// asking for another tenant's slice is a 404 (never a 403, which would confirm
// the other tenant exists).
func TestCostIsTenantScoped(t *testing.T) {
	s := newTestServer(t)
	seedCost(t, s)
	s.Tokens.Put(authz.Token{Token: "t-acme", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})
	s.Tokens.Put(authz.Token{Token: "t-globex", Tenant: "globex", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})

	body := decode(t, do(t, s, "GET", "/api/cost", "", "t-acme"))
	total, _ := body["total"].(map[string]any)
	if total["calls"] != float64(2) || total["cost_usd"] != 0.75 {
		t.Fatalf("acme total: %v", total)
	}
	entries, _ := body["entries"].([]any)
	for _, raw := range entries {
		if e, _ := raw.(map[string]any); e["tenant"] != "acme" {
			t.Fatalf("acme saw another tenant's row: %v", e)
		}
	}

	// Aggregates are scoped too.
	body = decode(t, do(t, s, "GET", "/api/cost/by/agent", "", "t-globex"))
	groups, _ := body["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("globex agent groups: %v", groups)
	}

	// Cross-tenant is 404 on every cost route.
	for _, path := range []string{"/api/cost?tenant=globex", "/api/cost/by/agent?tenant=globex"} {
		if w := do(t, s, "GET", path, "", "t-acme"); w.Code != http.StatusNotFound {
			t.Fatalf("%s as acme: want 404, got %d", path, w.Code)
		}
	}
	// Asking for your OWN tenant explicitly is fine.
	if w := do(t, s, "GET", "/api/cost?tenant=acme", "", "t-acme"); w.Code != http.StatusOK {
		t.Fatalf("own tenant: %d %s", w.Code, w.Body.String())
	}
}

func TestCostBudgetBurn(t *testing.T) {
	s := newTestServer(t)
	s.DevMode = true
	now := time.Date(2026, 7, 24, 15, 0, 0, 0, time.UTC)
	if err := s.Store.SetBudget(store.Budget{
		Scope: "agent", Subject: "reviewer", Tenant: "acme", LimitUSD: 10, Window: time.Hour, WindowStart: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.AddBudgetUsage("agent", "reviewer", 2.5, 100, 20, now); err != nil {
		t.Fatal(err)
	}
	// An unlimited counter must not report a burn ratio of +Inf.
	if err := s.Store.SetBudget(store.Budget{Scope: "agent", Subject: "digest", Tenant: "acme", WindowStart: now}); err != nil {
		t.Fatal(err)
	}

	w := do(t, s, "GET", "/api/cost/budgets", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("budgets: %d %s", w.Code, w.Body.String())
	}
	budgets, _ := decode(t, w)["budgets"].([]any)
	if len(budgets) != 2 {
		t.Fatalf("want 2 budgets, got %v", budgets)
	}
	bySubject := map[string]map[string]any{}
	for _, raw := range budgets {
		b, _ := raw.(map[string]any)
		bySubject[b["subject"].(string)] = b
	}
	reviewer := bySubject["reviewer"]
	if reviewer["spent_usd"] != 2.5 || reviewer["limit_usd"] != float64(10) {
		t.Fatalf("reviewer budget: %v", reviewer)
	}
	if reviewer["burn"] != 0.25 || reviewer["exceeded"] != false {
		t.Fatalf("reviewer burn: %v", reviewer)
	}
	if digest := bySubject["digest"]; digest["burn"] != float64(0) || digest["exceeded"] != false {
		t.Fatalf("unlimited budget must report burn 0, got %v", digest)
	}
}

func TestCostBudgetsAreTenantScoped(t *testing.T) {
	s := newTestServer(t)
	now := time.Date(2026, 7, 24, 15, 0, 0, 0, time.UTC)
	for _, b := range []store.Budget{
		{Scope: "agent", Subject: "reviewer", Tenant: "acme", LimitUSD: 10, WindowStart: now},
		{Scope: "agent", Subject: "auditor", Tenant: "globex", LimitUSD: 5, WindowStart: now},
	} {
		if err := s.Store.SetBudget(b); err != nil {
			t.Fatal(err)
		}
	}
	s.Tokens.Put(authz.Token{Token: "t-acme", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})

	budgets, _ := decode(t, do(t, s, "GET", "/api/cost/budgets", "", "t-acme"))["budgets"].([]any)
	if len(budgets) != 1 {
		t.Fatalf("acme must see only its own budgets: %v", budgets)
	}
	if b, _ := budgets[0].(map[string]any); b["subject"] != "reviewer" {
		t.Fatalf("wrong budget: %v", b)
	}
}

func TestCostRoutesAuthMatrix(t *testing.T) {
	s := newTestServer(t)
	seedCost(t, s)
	s.Tokens.Put(authz.Token{Token: "t-read", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})
	s.Tokens.Put(authz.Token{Token: "t-run", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRun}, Agents: []string{"*"}})

	paths := []string{"/api/cost", "/api/cost/by/agent", "/api/cost/budgets"}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			tests := []struct {
				name, token string
				want        int
			}{
				{"missing token", "", http.StatusUnauthorized},
				{"unknown token", "t-nope", http.StatusUnauthorized},
				{"wrong scope", "t-run", http.StatusForbidden},
				{"read scope", "t-read", http.StatusOK},
				{"admin", "t-admin", http.StatusOK},
			}
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					if w := do(t, s, "GET", path, "", tc.token); w.Code != tc.want {
						t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
					}
				})
			}
		})
	}

	// Dev mode bypasses auth on the cost routes exactly like every other route.
	s.DevMode = true
	for _, path := range paths {
		if w := do(t, s, "GET", path, "", ""); w.Code != http.StatusOK {
			t.Fatalf("dev mode %s: %d", path, w.Code)
		}
	}
}

// TestCostRoutesWithoutStore: a half-wired server answers 503, never panics.
func TestCostRoutesWithoutStore(t *testing.T) {
	s := &Server{DevMode: true, Logf: func(string, ...any) {}}
	for _, path := range []string{"/api/cost", "/api/cost/by/agent", "/api/cost/budgets"} {
		if w := do(t, s, "GET", path, "", ""); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s without a store: want 503, got %d", path, w.Code)
		}
	}
}

func TestCapabilitiesReportsCost(t *testing.T) {
	s := newTestServer(t)
	if c := capsOf(t, s); !c.Features.Cost {
		t.Fatalf("cost feature not reported with a store: %+v", c.Features)
	}
	if c := capsOf(t, s); !contains(c.Routes, "/api/cost") {
		t.Fatalf("routes missing /api/cost: %v", c.Routes)
	}
}
