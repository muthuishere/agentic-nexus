package authz

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fixture: two tenants, four agents, a spread of tokens.
func newFixture(t *testing.T) (*httptest.Server, *Store) {
	t.Helper()
	store := NewStore()
	agents := NewAgents()

	agents.Put(Agent{Tenant: "tenant-a", Name: "support-bot"})
	agents.Put(Agent{Tenant: "tenant-a", Name: "sales-bot"})
	agents.Put(Agent{Tenant: "tenant-b", Name: "billing-bot"})
	agents.Put(Agent{Tenant: "tenant-b", Name: "support-bot"}) // same name, other tenant

	for _, tok := range []Token{
		{Token: "a-read", Tenant: "tenant-a", Scopes: []Scope{ScopeRead}, Agents: []string{"*"}},
		{Token: "a-run-support", Tenant: "tenant-a", Scopes: []Scope{ScopeRead, ScopeRun}, Agents: []string{"support-bot"}},
		{Token: "a-write", Tenant: "tenant-a", Scopes: []Scope{ScopeWrite}, Agents: []string{"*"}},
		{Token: "a-admin", Tenant: "tenant-a", Scopes: []Scope{ScopeAdmin}, Agents: []string{"*"}},
		{Token: "b-run-all", Tenant: "tenant-b", Scopes: []Scope{ScopeRead, ScopeRun}, Agents: []string{"*"}},
	} {
		store.Put(tok)
	}

	srv := httptest.NewServer(NewServer(store, agents))
	t.Cleanup(srv.Close)
	return srv, store
}

func do(t *testing.T, srv *httptest.Server, method, path, token, body string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srv.URL+path, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// --- scope matrix ------------------------------------------------------------

func TestScopeMatrix(t *testing.T) {
	srv, _ := newFixture(t)
	tests := []struct {
		name   string
		method string
		path   string
		token  string
		body   string
		want   int
	}{
		// authentication
		{name: "no token", method: "GET", path: "/agents", token: "", want: 401},
		{name: "unknown token", method: "GET", path: "/agents", token: "nope", want: 401},

		// read-only token
		{name: "read can list", method: "GET", path: "/agents", token: "a-read", want: 200},
		{name: "read cannot run", method: "POST", path: "/agents/support-bot/run", token: "a-read", want: 403},
		{name: "read cannot write", method: "PUT", path: "/agents/support-bot", token: "a-read", want: 403},
		{name: "read cannot admin", method: "POST", path: "/admin/tokens", token: "a-read", body: `{"token":"x"}`, want: 403},

		// run token (allowlisted to support-bot only)
		{name: "run can run allowed agent", method: "POST", path: "/agents/support-bot/run", token: "a-run-support", want: 200},
		{name: "run cannot run other agent", method: "POST", path: "/agents/sales-bot/run", token: "a-run-support", want: 403},
		{name: "run cannot write", method: "PUT", path: "/agents/support-bot", token: "a-run-support", want: 403},

		// write token
		{name: "write can update agent", method: "PUT", path: "/agents/sales-bot", token: "a-write", want: 200},
		{name: "write cannot run", method: "POST", path: "/agents/sales-bot/run", token: "a-write", want: 403},
		{name: "write cannot list", method: "GET", path: "/agents", token: "a-write", want: 403},

		// admin implies every scope
		{name: "admin can list", method: "GET", path: "/agents", token: "a-admin", want: 200},
		{name: "admin can run", method: "POST", path: "/agents/support-bot/run", token: "a-admin", want: 200},
		{name: "admin can write", method: "PUT", path: "/agents/support-bot", token: "a-admin", want: 200},
		{name: "admin can mint tokens", method: "POST", path: "/admin/tokens", token: "a-admin", body: `{"token":"minted","scopes":["read"],"agents":["*"]}`, want: 201},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, body := do(t, srv, tt.method, tt.path, tt.token, tt.body)
			if got != tt.want {
				t.Fatalf("%s %s (token %q) = %d, want %d; body %q",
					tt.method, tt.path, tt.token, got, tt.want, body)
			}
		})
	}
}

// --- multi-tenant isolation --------------------------------------------------

func TestMultiTenantIsolation(t *testing.T) {
	srv, _ := newFixture(t)

	// tenant-A token allowlisted to support-bot can run it.
	if got, body := do(t, srv, "POST", "/agents/support-bot/run", "a-run-support", ""); got != 200 {
		t.Fatalf("run own agent = %d, body %q", got, body)
	} else {
		var out map[string]string
		if err := json.Unmarshal([]byte(body), &out); err != nil || out["tenant"] != "tenant-a" {
			t.Fatalf("tenant not stamped from context; body %q", body)
		}
	}

	// Same token, tenant-B's agent name (billing-bot): 403 at the ACL.
	if got, _ := do(t, srv, "POST", "/agents/billing-bot/run", "a-run-support", ""); got != 403 {
		t.Fatalf("run tenant-B agent = %d, want 403", got)
	}

	// tenant-B wildcard token, agent name that exists only in tenant-A
	// (sales-bot): the allowlist passes but tenant-scoped resolution 404s —
	// cross-tenant resources are invisible, not merely forbidden.
	if got, _ := do(t, srv, "POST", "/agents/sales-bot/run", "b-run-all", ""); got != 404 {
		t.Fatalf("run cross-tenant name with wildcard token = %d, want 404", got)
	}

	// Listing filters by tenant AND allowlist.
	listNames := func(token string) []string {
		got, body := do(t, srv, "GET", "/agents", token, "")
		if got != 200 {
			t.Fatalf("list (%s) = %d, body %q", token, got, body)
		}
		var ags []Agent
		if err := json.Unmarshal([]byte(body), &ags); err != nil {
			t.Fatalf("decode list: %v", err)
		}
		names := make([]string, len(ags))
		for i, a := range ags {
			names[i] = a.Name
		}
		return names
	}
	tests := []struct {
		name  string
		token string
		want  []string
	}{
		{name: "allowlisted token sees only its agent", token: "a-run-support", want: []string{"support-bot"}},
		{name: "wildcard token sees whole tenant only", token: "b-run-all", want: []string{"billing-bot", "support-bot"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := listNames(tt.token)
			if len(got) != len(tt.want) {
				t.Fatalf("visible agents = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("visible agents = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

// --- admin token minting stays tenant-pinned ---------------------------------

func TestMintedTokenPinnedToMinterTenant(t *testing.T) {
	srv, store := newFixture(t)
	got, body := do(t, srv, "POST", "/admin/tokens", "a-admin",
		`{"token":"fresh","scopes":["run"],"agents":["support-bot"]}`)
	if got != 201 {
		t.Fatalf("mint = %d, body %q", got, body)
	}
	tok, ok := store.Lookup("fresh")
	if !ok || tok.Tenant != "tenant-a" {
		t.Fatalf("minted token = %+v, want tenant-a", tok)
	}
	if got, _ := do(t, srv, "POST", "/agents/support-bot/run", "fresh", ""); got != 200 {
		t.Fatalf("minted token run = %d, want 200", got)
	}
	if got, _ := do(t, srv, "POST", "/agents/billing-bot/run", "fresh", ""); got != 403 {
		t.Fatalf("minted token cross-agent run = %d, want 403", got)
	}
}

// --- unit: token predicates + bearer parsing ---------------------------------

func TestTokenPredicates(t *testing.T) {
	tests := []struct {
		name      string
		tok       Token
		scope     Scope
		agent     string
		wantScope bool
		wantAgent bool
	}{
		{name: "exact scope", tok: Token{Scopes: []Scope{ScopeRun}, Agents: []string{"x"}}, scope: ScopeRun, agent: "x", wantScope: true, wantAgent: true},
		{name: "missing scope", tok: Token{Scopes: []Scope{ScopeRead}, Agents: []string{"x"}}, scope: ScopeRun, agent: "y", wantScope: false, wantAgent: false},
		{name: "admin implies", tok: Token{Scopes: []Scope{ScopeAdmin}, Agents: []string{"*"}}, scope: ScopeWrite, agent: "anything", wantScope: true, wantAgent: true},
		{name: "no scopes", tok: Token{}, scope: ScopeRead, agent: "x", wantScope: false, wantAgent: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.tok.HasScope(tt.scope); got != tt.wantScope {
				t.Fatalf("HasScope(%s) = %v, want %v", tt.scope, got, tt.wantScope)
			}
			if got := tt.tok.AllowsAgent(tt.agent); got != tt.wantAgent {
				t.Fatalf("AllowsAgent(%s) = %v, want %v", tt.agent, got, tt.wantAgent)
			}
		})
	}
}

func TestBearerToken(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   string
		wantOK bool
	}{
		{name: "well formed", header: "Bearer abc", want: "abc", wantOK: true},
		{name: "case-insensitive scheme", header: "bearer abc", want: "abc", wantOK: true},
		{name: "empty", header: "", wantOK: false},
		{name: "wrong scheme", header: "Basic abc", wantOK: false},
		{name: "scheme only", header: "Bearer ", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := http.NewRequest("GET", "/", nil)
			if tt.header != "" {
				r.Header.Set("Authorization", tt.header)
			}
			got, ok := bearerToken(r)
			if ok != tt.wantOK || got != tt.want {
				t.Fatalf("bearerToken(%q) = (%q, %v), want (%q, %v)", tt.header, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
