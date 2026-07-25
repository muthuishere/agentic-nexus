package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/obs"
)

// ---- 7.3 /metrics ----

func TestMetricsRouteAuthorization(t *testing.T) {
	tests := []struct {
		name   string
		public bool
		dev    bool
		token  string
		want   int
	}{
		{"read scope may scrape", false, false, "t-read", http.StatusOK},
		{"admin may scrape", false, false, "t-admin", http.StatusOK},
		{"no token is refused", false, false, "", http.StatusUnauthorized},
		{"unknown token is refused", false, false, "t-nope", http.StatusUnauthorized},
		{"run-only token lacks the scope", false, false, "t-runner", http.StatusForbidden},
		{"public exposure is an opt-in", true, false, "", http.StatusOK},
		{"dev mode needs no token", false, true, "", http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			s.Metrics = obs.NewMetrics()
			s.MetricsPublic, s.DevMode = tc.public, tc.dev
			s.Tokens.Put(authz.Token{Token: "t-read", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})
			s.Tokens.Put(authz.Token{Token: "t-runner", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRun}, Agents: []string{"*"}})

			w := do(t, s, "GET", "/metrics", "", tc.token)
			if w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
			if tc.want != http.StatusOK {
				return
			}
			if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
				t.Fatalf("content-type = %q, want Prometheus text", ct)
			}
			if !strings.Contains(w.Body.String(), "# TYPE nexus_runs_total counter") {
				t.Fatalf("platform families missing:\n%s", w.Body.String())
			}
		})
	}
}

// The page is whatever internal/obs renders, including merged runtime families —
// the server adds authorization and nothing else.
func TestMetricsRouteServesMergedRegistry(t *testing.T) {
	s := newTestServer(t)
	m := obs.NewMetrics()
	m.Observe(obs.Labels{Agent: "helper", Tenant: "acme"}, obs.MetricSample{Event: "run", Model: "m", TotalTokens: 12})
	m.AddSource(func() string {
		return "# HELP toolnexus_calls_total Calls.\n# TYPE toolnexus_calls_total counter\ntoolnexus_calls_total{a=\"b\"} 3\n"
	})
	s.Metrics = m

	body := do(t, s, "GET", "/metrics", "", "t-admin").Body.String()
	for _, want := range []string{`nexus_runs_total{agent="helper"`, "toolnexus_calls_total{a=\"b\"} 3"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q:\n%s", want, body)
		}
	}
}

func TestMetricsRoute503WhenUnwired(t *testing.T) {
	s := newTestServer(t)
	if w := do(t, s, "GET", "/metrics", "", "t-admin"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503 with no registry, got %d", w.Code)
	}
}
