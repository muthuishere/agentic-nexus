package server

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/muthuishere/agentic-nexus/internal/hub"
	"github.com/muthuishere/agentic-nexus/internal/obs"
	"github.com/muthuishere/agentic-nexus/internal/web"
)

// testBundle stands in for a built dashboard so the assertions do not depend on
// whatever happens to be in internal/web/dist.
func testBundle() fs.FS {
	return fstest.MapFS{
		"index.html":               {Data: []byte("<!doctype html><div id=app></div>")},
		"assets/index-DhZ7pQ2s.js": {Data: []byte("console.log(1)")},
	}
}

// ---- 1.3 mount behind Dashboard bool ----

func TestDashboardOffMountsNoRoutes(t *testing.T) {
	s := newTestServer(t)
	s.DashboardFS = testBundle() // present but must not be reachable

	for _, path := range []string{"/", "/ui/agents", "/index.html", "/assets/index-DhZ7pQ2s.js"} {
		w := do(t, s, "GET", path, "", "t-admin")
		if w.Code == http.StatusOK {
			t.Errorf("%s: served %d with Dashboard off; body %q", path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "id=app") {
			t.Errorf("%s: dashboard shell served with Dashboard off", path)
		}
	}
}

func TestDashboardOnServesShellAndAssets(t *testing.T) {
	s := newTestServer(t)
	s.Dashboard = true
	s.DashboardFS = testBundle()

	cases := []struct {
		name     string
		path     string
		code     int
		wantHTML bool
	}{
		{"root", "/", http.StatusOK, true},
		{"client route", "/ui/agents/helper", http.StatusOK, true},
		{"asset", "/assets/index-DhZ7pQ2s.js", http.StatusOK, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// No token: the shell must load before a user can present one.
			w := do(t, s, "GET", tc.path, "", "")
			if w.Code != tc.code {
				t.Fatalf("%s: %d want %d (%s)", tc.path, w.Code, tc.code, w.Body.String())
			}
			isHTML := strings.Contains(w.Header().Get("Content-Type"), "text/html")
			if isHTML != tc.wantHTML {
				t.Fatalf("%s: html=%v want %v", tc.path, isHTML, tc.wantHTML)
			}
		})
	}
}

// The defect the SPA fallback invites: with the dashboard mounted at "/", an
// unknown API path must still be an API 404, not a 200 HTML shell.
func TestDashboardNeverSwallowsAPIPaths(t *testing.T) {
	s := newTestServer(t)
	s.Dashboard = true
	s.DashboardFS = testBundle()
	s.Metrics = obs.NewMetrics()

	paths := []string{
		"/api/agnets",
		"/api/agents/helper/nope",
		"/api/runs/bogus/extra",
		"/api/",
		"/api",
		"/metrics/typo",
		"/healthz/typo",
		"/enroll",
		"/heartbeat",
		"/runs",
		"/fleet",
		"/fleet/nodes/n1",
		"/x/support/ask",
		"/llm/openai/v1/chat/completions",
		"/mcp/typo",
		"/a2a/typo",
		"/.well-known/nope.json",
	}
	for _, p := range paths {
		w := do(t, s, "GET", p, "", "t-admin")
		if strings.Contains(w.Body.String(), "id=app") {
			t.Errorf("%s: returned the dashboard shell (%d) instead of an API 404", p, w.Code)
		}
		if strings.Contains(w.Header().Get("Content-Type"), "text/html") &&
			w.Code == http.StatusOK {
			t.Errorf("%s: 200 text/html for an API path", p)
		}
	}

	// The real routes still work with the dashboard mounted at "/".
	if w := do(t, s, "GET", "/api/agents", "", "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("api still works: %d %s", w.Code, w.Body.String())
	}
	if w := do(t, s, "GET", "/healthz", "", ""); w.Code != http.StatusOK {
		t.Fatalf("healthz: %d", w.Code)
	}
	// The passthrough keeps its method-less well-known route (503 here because
	// no toolnexus instance is running) rather than losing it to the catch-all.
	if w := do(t, s, "GET", "/.well-known/agent-card.json", "", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("agent card: %d %s", w.Code, w.Body.String())
	}
	// A write to an API namespace is a 404 on that path; a write to a dashboard
	// path is a 405, because the dashboard is read-only.
	if w := do(t, s, "POST", "/api/agnets", "{}", "t-admin"); w.Code != http.StatusNotFound {
		t.Fatalf("POST mistyped api: %d want 404", w.Code)
	}
	if w := do(t, s, "POST", "/ui/agents", "{}", "t-admin"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST dashboard path: %d want 405", w.Code)
	}
}

// ---- 1.4 capabilities ----

func capsOf(t *testing.T, s *Server) Capabilities {
	t.Helper()
	w := do(t, s, "GET", "/api/capabilities", "", "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("capabilities: %d %s", w.Code, w.Body.String())
	}
	var c Capabilities
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatalf("capabilities body: %v (%s)", err, w.Body.String())
	}
	return c
}

func TestCapabilitiesReflectsWiring(t *testing.T) {
	t.Run("node mode, minimal wiring", func(t *testing.T) {
		s := newTestServer(t)
		c := capsOf(t, s)
		if c.Mode != "node" {
			t.Errorf("mode: %q want node", c.Mode)
		}
		if c.Features.Hub || c.Features.Fleet {
			t.Error("hub reported without a hub")
		}
		if c.Features.Gateway {
			t.Error("gateway reported without a gateway")
		}
		if c.Features.Dashboard {
			t.Error("dashboard reported with Dashboard off")
		}
		if c.Features.Workflows {
			t.Error("workflows reported without a workflow registry")
		}
		if c.Features.Metrics {
			t.Error("metrics reported without obs.Metrics")
		}
		if c.Features.Passthrough {
			t.Error("passthrough reported with no target")
		}
		if !c.Features.Agents || !c.Features.Runs || !c.Features.Streaming {
			t.Errorf("core features missing: %+v", c.Features)
		}
		if contains(c.Routes, "/fleet") {
			t.Error("routes offers /fleet in node mode")
		}
		if !contains(c.Routes, "/api/agents") {
			t.Errorf("routes missing /api/agents: %v", c.Routes)
		}
	})

	t.Run("fleet mode follows the mounted hub", func(t *testing.T) {
		s := newTestServer(t)
		s.Hub = newTestHub(t, s)
		c := capsOf(t, s)
		if c.Mode != "fleet" {
			t.Errorf("mode: %q want fleet", c.Mode)
		}
		if !c.Features.Hub || !c.Features.Fleet {
			t.Errorf("hub features: %+v", c.Features)
		}
		if !contains(c.Routes, "/fleet") {
			t.Errorf("routes missing /fleet: %v", c.Routes)
		}
	})

	t.Run("dashboard and version reported", func(t *testing.T) {
		s := newTestServer(t)
		s.Dashboard = true
		s.DashboardFS = testBundle()
		s.Version = "1.2.3"
		s.Metrics = obs.NewMetrics()
		s.Passthrough = "http://127.0.0.1:9999"
		c := capsOf(t, s)
		if !c.Features.Dashboard || !c.Features.DashboardBundle {
			t.Errorf("dashboard features: %+v", c.Features)
		}
		if !c.Features.Metrics || !c.Features.Passthrough {
			t.Errorf("metrics/passthrough: %+v", c.Features)
		}
		if c.Version != "1.2.3" {
			t.Errorf("version: %q", c.Version)
		}
	})

	t.Run("placeholder bundle is reported as such", func(t *testing.T) {
		s := newTestServer(t)
		s.Dashboard = true
		s.DashboardFS = fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}
		c := capsOf(t, s)
		if !c.Features.Dashboard {
			t.Error("dashboard off")
		}
		if c.Features.DashboardBundle {
			t.Error("a placeholder-only tree must not claim a built bundle")
		}
	})

	t.Run("reserved prefixes are published", func(t *testing.T) {
		c := capsOf(t, newTestServer(t))
		if len(c.ReservedPrefixes) != len(web.ReservedPrefixes()) {
			t.Fatalf("reserved prefixes: %v", c.ReservedPrefixes)
		}
		for _, want := range []string{"/api", "/metrics", "/fleet"} {
			if !contains(c.ReservedPrefixes, want) {
				t.Errorf("reserved prefixes missing %q: %v", want, c.ReservedPrefixes)
			}
		}
	})
}

func TestCapabilitiesIsReadScoped(t *testing.T) {
	s := newTestServer(t)
	if w := do(t, s, "GET", "/api/capabilities", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d want 401", w.Code)
	}
	if w := do(t, s, "GET", "/api/capabilities", "", "t-nope"); w.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: %d want 401", w.Code)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// newTestHub builds a minimal hub over the test server's store.
func newTestHub(t *testing.T, s *Server) *hub.Hub {
	t.Helper()
	secrets := hub.NewSecrets()
	secrets.Add("acme", "YOUR_ENROLL_SECRET_HERE") // obvious fake, never a real credential
	h, err := hub.New(hub.NewMemoryRegistry(), secrets, s.Tokens)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
