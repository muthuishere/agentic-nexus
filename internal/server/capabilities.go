package server

import (
	"io/fs"
	"net/http"

	"github.com/muthuishere/agentic-nexus/internal/web"
)

// Capabilities is what GET /api/capabilities returns (M2 task 1.4).
//
// It reports THIS SERVER'S ACTUAL WIRING, computed from the same nil checks the
// route table uses — never from config. That distinction is the whole point: a
// config file can promise hub mode while the hub failed to build, and a UI that
// trusted the config would render a fleet nav item that 404s. Every field here
// is derived from a pointer the mux itself branched on.
type Capabilities struct {
	// Mode is "fleet" when the hub is mounted, else "node".
	Mode string `json:"mode"`
	// Version is the binary's version ("" ⇒ omitted; the CLI sets it).
	Version string `json:"version,omitempty"`
	// DevMode reports that auth is bypassed (loopback dev only).
	DevMode bool `json:"dev_mode"`
	// Features is the flat capability map the UI branches on.
	Features CapabilityFeatures `json:"features"`
	// Routes lists the mounted top-level API namespaces, so a client can show
	// what exists without probing for 404s.
	Routes []string `json:"routes"`
	// ReservedPrefixes are the namespaces the API owns; a dashboard client-side
	// route must not collide with one (the SPA fallback refuses them).
	ReservedPrefixes []string `json:"reserved_prefixes"`
}

// CapabilityFeatures is deliberately a flat set of booleans: the UI asks "may I
// render this page?", nothing more.
type CapabilityFeatures struct {
	Agents    bool `json:"agents"`
	Runs      bool `json:"runs"`
	Streaming bool `json:"streaming"`
	Schedules bool `json:"schedules"`
	Workflows bool `json:"workflows"`
	// Cost is the cost-ledger read API (spend/tokens by dimension, budget burn).
	Cost bool `json:"cost"`
	// AgentWrite is the agent-FOLDER write API (POST /api/agents,
	// PUT /api/agents/{name}). False ⇒ the UI offers no create/edit controls.
	AgentWrite   bool `json:"agent_write"`
	Hub          bool `json:"hub"`
	Fleet        bool `json:"fleet"`
	Gateway      bool `json:"gateway"`
	Metrics      bool `json:"metrics"`
	Passthrough  bool `json:"passthrough"`
	CustomRoutes bool `json:"custom_routes"`
	Dashboard    bool `json:"dashboard"`
	// DashboardBundle is false when only the committed placeholder shell is
	// embedded (a no-npm build), so the UI can say so instead of looking broken.
	DashboardBundle bool `json:"dashboard_bundle"`
}

// Capabilities computes the report.
func (s *Server) Capabilities() Capabilities {
	// A workflow route needs the whole chain wired; see workflowsReady.
	workflows := s.Workflows != nil && s.Engine != nil && s.Streams != nil && s.Store != nil
	customRoutes := false
	if s.Registry != nil {
		routes, _ := s.CustomRoutes()
		customRoutes = len(routes) > 0
	}
	c := Capabilities{
		Mode:    "node",
		Version: s.Version,
		DevMode: s.DevMode,
		Features: CapabilityFeatures{
			Agents:          s.Registry != nil,
			Runs:            s.Store != nil,
			Streaming:       s.Streams != nil,
			Schedules:       s.Store != nil,
			Workflows:       workflows,
			Cost:            s.Store != nil,
			AgentWrite:      s.SelfExt != nil,
			Hub:             s.Hub != nil,
			Fleet:           s.Hub != nil,
			Gateway:         s.Gateway != nil,
			Metrics:         s.Metrics != nil,
			Passthrough:     s.Passthrough != "",
			CustomRoutes:    customRoutes,
			Dashboard:       s.Dashboard,
			DashboardBundle: s.Dashboard && s.dashboardHasBundle(),
		},
		ReservedPrefixes: web.ReservedPrefixes(),
	}
	if s.Hub != nil {
		c.Mode = "fleet"
	}
	c.Routes = mountedRoutes(c.Features)
	return c
}

// dashboardHasBundle reports whether the served asset tree is a real build
// rather than the committed placeholder.
func (s *Server) dashboardHasBundle() bool {
	if s.DashboardFS == nil {
		return web.HasBundle()
	}
	entries, err := fs.ReadDir(s.DashboardFS, "assets")
	return err == nil && len(entries) > 0
}

// mountedRoutes lists the namespaces a client may call, in a stable order.
func mountedRoutes(f CapabilityFeatures) []string {
	routes := []string{"/api/capabilities", "/healthz"}
	if f.Agents {
		routes = append(routes, "/api/agents")
	}
	if f.Runs {
		routes = append(routes, "/api/runs")
	}
	if f.Schedules {
		routes = append(routes, "/api/schedules")
	}
	if f.Workflows {
		routes = append(routes, "/api/workflows", "/api/workflow-runs")
	}
	if f.Cost {
		routes = append(routes, "/api/cost")
	}
	routes = append(routes, "/api/routes")
	if f.Metrics {
		routes = append(routes, "/metrics")
	}
	if f.Hub {
		routes = append(routes, "/fleet")
	}
	if f.Gateway {
		routes = append(routes, "/llm")
	}
	if f.Passthrough {
		routes = append(routes, "/mcp", "/a2a")
	}
	return routes
}

func (s *Server) capabilities(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Capabilities())
}

// dashboardHandler builds the embedded-UI handler for this server.
func (s *Server) dashboardHandler() http.Handler {
	h := &web.Handler{FS: s.DashboardFS, CSP: s.DashboardCSP}
	return h
}
