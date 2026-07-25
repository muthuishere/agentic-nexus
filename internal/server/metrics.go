package server

// /metrics (task 7.3). The page is the merged Prometheus text internal/obs
// renders — platform families plus every runtime client's own families.
//
// It is READ-SCOPED by default. The exposition carries tenant, agent and
// token-id labels, which is exactly the shape of an information leak on an
// open endpoint, so making it public is a deliberate operator decision
// (MetricsPublic) rather than the path of least resistance.

import (
	"net/http"

	"github.com/muthuishere/agentic-nexus/internal/authz"
)

func (s *Server) metricsHandler() http.Handler {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Metrics == nil {
			http.Error(w, "metrics not configured", http.StatusServiceUnavailable)
			return
		}
		s.Metrics.Handler().ServeHTTP(w, r)
	})
	if s.MetricsPublic {
		return h
	}
	return s.auth(authz.ScopeRead, false, h)
}
