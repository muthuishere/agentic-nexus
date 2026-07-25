package authz

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func newServer(store *Store, scope Scope, agentFromPath bool) *httptest.Server {
	mux := http.NewServeMux()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := IdentityFrom(r.Context())
		w.Header().Set("X-Tenant", id.Tenant)
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /api/agents/{name}", Authorize(store, scope, agentFromPath)(handler))
	mux.Handle("GET /api/plain", Authorize(store, scope, false)(handler))
	return httptest.NewServer(mux)
}

func TestAuthorizeTable(t *testing.T) {
	st := NewStore()
	st.Put(Token{Token: "reader", Tenant: "t1", Scopes: []Scope{ScopeRead}, Agents: []string{"*"}})
	st.Put(Token{Token: "runner-a", Tenant: "t1", Scopes: []Scope{ScopeRun}, Agents: []string{"alpha"}})
	st.Put(Token{Token: "admin", Tenant: "t1", Scopes: []Scope{ScopeAdmin}, Agents: []string{"*"}})

	cases := []struct {
		name      string
		scope     Scope
		pathAgent bool
		url       string
		token     string
		wantCode  int
	}{
		{"missing token", ScopeRead, false, "/api/plain", "", http.StatusUnauthorized},
		{"unknown token", ScopeRead, false, "/api/plain", "nope", http.StatusUnauthorized},
		{"read ok", ScopeRead, false, "/api/plain", "reader", http.StatusOK},
		{"wrong scope", ScopeRun, false, "/api/plain", "reader", http.StatusForbidden},
		{"admin implies all", ScopeRun, false, "/api/plain", "admin", http.StatusOK},
		{"allowlisted agent", ScopeRun, true, "/api/agents/alpha", "runner-a", http.StatusOK},
		{"non-allowlisted agent", ScopeRun, true, "/api/agents/beta", "runner-a", http.StatusForbidden},
		{"wildcard agent", ScopeRead, true, "/api/agents/anything", "reader", http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newServer(st, tc.scope, tc.pathAgent)
			defer srv.Close()
			req, _ := http.NewRequest("GET", srv.URL+tc.url, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.wantCode {
				t.Fatalf("code = %d, want %d", resp.StatusCode, tc.wantCode)
			}
		})
	}
}

func TestIdentityStamped(t *testing.T) {
	st := NewStore()
	st.Put(Token{Token: "reader", Tenant: "acme", Scopes: []Scope{ScopeRead}, Agents: []string{"*"}})
	srv := newServer(st, ScopeRead, false)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/plain", nil)
	req.Header.Set("Authorization", "Bearer reader")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("X-Tenant"); got != "acme" {
		t.Fatalf("tenant = %q", got)
	}
}
