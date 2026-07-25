package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"encoding/json"
	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/selfext"
)

// writableServer wires a server whose agents/ tree is the one selfext manages,
// so a folder written over the API is the same folder discovery serves.
func writableServer(t *testing.T) (*Server, string) {
	t.Helper()
	s := newTestServer(t)
	root := t.TempDir()
	agentsRoot := filepath.Join(root, "agents")
	if err := os.MkdirAll(filepath.Join(agentsRoot, "helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsRoot, "helper", "agent.yaml"), []byte("does: helps people\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(agentsRoot, "codeowned"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsRoot, "codeowned", "agent.yaml"),
		[]byte("does: owned by the repository\nmanaged: code\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := discovery.NewRegistry(agentsRoot, nil)
	if _, _, _, err := reg.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Registry = reg
	mgr, err := selfext.NewManager(selfext.Config{Root: root, DisableGit: true})
	if err != nil {
		t.Fatal(err)
	}
	s.SelfExt = mgr
	return s, root
}

func TestCreateAgentWritesAFolder(t *testing.T) {
	s, root := writableServer(t)

	w := do(t, s, "POST", "/api/agents", `{"name":"triage","manifest":"does: triages tickets\nmanaged: ui\n"}`, "t-admin")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	body := decode(t, w)
	if body["name"] != "triage" {
		t.Fatalf("name: %v", body)
	}
	if body["path"] != "agents/triage/agent.yaml" {
		t.Fatalf("path: %v", body["path"])
	}
	if diff, _ := body["diff"].(string); diff == "" {
		t.Fatalf("no diff returned: %v", body)
	}
	if body["applied_at"] == nil {
		t.Fatalf("no applied_at: %v", body)
	}

	// ADR 0001 decision 2: the folder IS the source of truth.
	if _, err := os.Stat(filepath.Join(root, "agents", "triage", "agent.yaml")); err != nil {
		t.Fatalf("folder not on disk: %v", err)
	}
	// And the platform serves it immediately (the write rescans discovery).
	if body["discovered"] != true {
		t.Fatalf("new agent not discovered: %v", body)
	}
	agents, _ := decode(t, do(t, s, "GET", "/api/agents", "", "t-admin"))["agents"].([]any)
	found := false
	for _, raw := range agents {
		if a, _ := raw.(map[string]any); a["name"] == "triage" {
			found = true
			if a["does"] != "triages tickets" || a["managed"] != "ui" || a["editable"] != true {
				t.Fatalf("summary: %v", a)
			}
		}
	}
	if !found {
		t.Fatalf("created agent not listed: %v", agents)
	}
}

func TestEditAgentRewritesTheManifest(t *testing.T) {
	s, root := writableServer(t)

	w := do(t, s, "PUT", "/api/agents/helper", `{"manifest":"does: helps people faster\n"}`, "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", w.Code, w.Body.String())
	}
	raw, err := os.ReadFile(filepath.Join(root, "agents", "helper", "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "does: helps people faster\n" {
		t.Fatalf("file content: %q", raw)
	}
	detail := decode(t, do(t, s, "GET", "/api/agents/helper", "", "t-admin"))
	agent, _ := detail["agent"].(map[string]any)
	if agent["does"] != "helps people faster" {
		t.Fatalf("registry did not reload: %v", detail)
	}

	// An identical PUT is not an error: it is a no-op the client can see.
	w = do(t, s, "PUT", "/api/agents/helper", `{"manifest":"does: helps people faster\n"}`, "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("idempotent edit: %d %s", w.Code, w.Body.String())
	}
	if body := decode(t, w); body["unchanged"] != true {
		t.Fatalf("identical edit must report unchanged: %v", body)
	}
}

// TestCodeManagedAgentIsReadOnly is the M2 requirement: a folder the repository
// owns cannot be modified over the API, and the API says so out loud so the UI
// can render it without edit controls.
func TestCodeManagedAgentIsReadOnly(t *testing.T) {
	s, root := writableServer(t)

	w := do(t, s, "PUT", "/api/agents/codeowned", `{"manifest":"does: hijacked\n"}`, "t-admin")
	if w.Code != http.StatusConflict {
		t.Fatalf("code-managed edit: want 409, got %d %s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, "managed: code") {
		t.Fatalf("refusal must explain itself, got %q", body)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "agents", "codeowned", "agent.yaml"))
	if string(raw) != "does: owned by the repository\nmanaged: code\n" {
		t.Fatalf("code-managed folder was modified: %q", raw)
	}

	// The read surface reports the ownership so the UI knows before it tries.
	detail := decode(t, do(t, s, "GET", "/api/agents/codeowned", "", "t-admin"))
	agent, _ := detail["agent"].(map[string]any)
	if agent["managed"] != "code" || agent["editable"] != false {
		t.Fatalf("agent detail does not report code ownership: %v", detail)
	}
}

func TestAgentWriteRejectsBadInput(t *testing.T) {
	s, _ := writableServer(t)
	tests := []struct {
		name, method, path, body string
		want                     int
	}{
		{"bad json", "POST", "/api/agents", `{`, http.StatusBadRequest},
		{"no name", "POST", "/api/agents", `{"manifest":"does: x\n"}`, http.StatusBadRequest},
		{"no manifest", "POST", "/api/agents", `{"name":"x"}`, http.StatusBadRequest},
		{"invalid manifest", "POST", "/api/agents", `{"name":"nodoes","manifest":"name: nodoes\n"}`, http.StatusBadRequest},
		{"unknown managed value", "POST", "/api/agents", `{"name":"weird","manifest":"does: x\nmanaged: terraform\n"}`, http.StatusBadRequest},
		{"unknown key", "POST", "/api/agents", `{"name":"typo","manifest":"does: x\nbogus: 1\n"}`, http.StatusBadRequest},
		{"traversal in the name", "POST", "/api/agents", `{"name":"../escape","manifest":"does: x\n"}`, http.StatusBadRequest},
		{"hidden name", "POST", "/api/agents", `{"name":".git","manifest":"does: x\n"}`, http.StatusBadRequest},
		{"create over an existing agent", "POST", "/api/agents", `{"name":"helper","manifest":"does: x\n"}`, http.StatusConflict},
		{"edit a missing agent", "PUT", "/api/agents/ghost", `{"manifest":"does: x\n"}`, http.StatusNotFound},
		{"edit with bad json", "PUT", "/api/agents/helper", `{`, http.StatusBadRequest},
		{"edit with no manifest", "PUT", "/api/agents/helper", `{}`, http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, tc.method, tc.path, tc.body, "t-admin"); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}
	// Nothing above escaped the agents tree.
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.SelfExt.AgentsRoot()), "escape")); err == nil {
		t.Fatal("a traversal attempt created a folder outside the tree")
	}
}

func TestAgentWriteAuthMatrix(t *testing.T) {
	s, _ := writableServer(t)
	s.Tokens.Put(authz.Token{Token: "t-read", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})
	s.Tokens.Put(authz.Token{Token: "t-write", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeWrite}, Agents: []string{"*"}})
	s.Tokens.Put(authz.Token{Token: "t-other", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeWrite}, Agents: []string{"someone-else"}})

	tests := []struct {
		name, method, path, body, token string
		want                            int
	}{
		{"create without a token", "POST", "/api/agents", `{"name":"a1","manifest":"does: x\n"}`, "", http.StatusUnauthorized},
		{"create with an unknown token", "POST", "/api/agents", `{"name":"a1","manifest":"does: x\n"}`, "t-nope", http.StatusUnauthorized},
		{"create with read scope", "POST", "/api/agents", `{"name":"a1","manifest":"does: x\n"}`, "t-read", http.StatusForbidden},
		{"create outside the allowlist", "POST", "/api/agents", `{"name":"a1","manifest":"does: x\n"}`, "t-other", http.StatusForbidden},
		{"create with write scope", "POST", "/api/agents", `{"name":"a1","manifest":"does: x\n"}`, "t-write", http.StatusCreated},
		{"edit without a token", "PUT", "/api/agents/helper", `{"manifest":"does: y\n"}`, "", http.StatusUnauthorized},
		{"edit with read scope", "PUT", "/api/agents/helper", `{"manifest":"does: y\n"}`, "t-read", http.StatusForbidden},
		{"edit outside the allowlist", "PUT", "/api/agents/helper", `{"manifest":"does: y\n"}`, "t-other", http.StatusForbidden},
		{"edit with write scope", "PUT", "/api/agents/helper", `{"manifest":"does: y\n"}`, "t-write", http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, tc.method, tc.path, tc.body, tc.token); w.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, w.Code, w.Body.String())
			}
		})
	}

	// Dev mode bypasses auth here exactly as everywhere else.
	s.DevMode = true
	if w := do(t, s, "POST", "/api/agents", `{"name":"devmade","manifest":"does: x\n"}`, ""); w.Code != http.StatusCreated {
		t.Fatalf("dev mode create: %d %s", w.Code, w.Body.String())
	}
}

// TestAgentWriteWithoutSelfExt: a server with no managed tree answers 503 rather
// than pretending it wrote something.
func TestAgentWriteWithoutSelfExt(t *testing.T) {
	s := newTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/agents"},
		{"PUT", "/api/agents/helper"},
	} {
		if w := do(t, s, tc.method, tc.path, `{"name":"x","manifest":"does: x\n"}`, "t-admin"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s without selfext: want 503, got %d", tc.method, tc.path, w.Code)
		}
	}
}

func TestCapabilitiesReportsAgentWrite(t *testing.T) {
	if c := capsOf(t, newTestServer(t)); c.Features.AgentWrite {
		t.Fatal("agent_write reported without a managed tree")
	}
	s, _ := writableServer(t)
	if c := capsOf(t, s); !c.Features.AgentWrite {
		t.Fatal("agent_write not reported with a managed tree")
	}
}

// TestRawManifestRoundTripsEveryKey closes the gap the dashboard work found: PUT
// replaces the WHOLE manifest, so an editor that rebuilds one from the parsed
// summary silently deletes every key the summary does not carry. A round-trip has
// to start from the real bytes.
func TestRawManifestRoundTripsEveryKey(t *testing.T) {
	s, root := writableServer(t)

	// A manifest with the keys the parsed summary does NOT expose, plus a comment.
	full := `# owned by the platform team
does: helps people
manage: [wiki]
tools:
  cron: true
api:
  - path: /ask
    agent: helper
`
	if err := os.WriteFile(filepath.Join(root, "agents", "helper", "agent.yaml"), []byte(full), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.Registry.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}

	w := do(t, s, "GET", "/api/agents/helper/manifest", "", "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("raw manifest: %d %s", w.Code, w.Body.String())
	}
	got := decode(t, w)
	raw, _ := got["manifest"].(string)
	if raw != full {
		t.Fatalf("manifest must come back byte-for-byte:\n got %q\nwant %q", raw, full)
	}
	// Including the parts a parsed summary would have dropped.
	for _, key := range []string{"# owned by the platform team", "manage:", "tools:", "api:"} {
		if !strings.Contains(raw, key) {
			t.Fatalf("raw manifest lost %q", key)
		}
	}
	if got["editable"] != true {
		t.Fatalf("editable = %v", got["editable"])
	}

	// Editing with the raw bytes preserves everything; that is the whole point.
	edited := strings.Replace(full, "does: helps people", "does: helps people quickly", 1)
	body, err := json.Marshal(map[string]any{"manifest": edited})
	if err != nil {
		t.Fatal(err)
	}
	if w := do(t, s, "PUT", "/api/agents/helper", string(body), "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", w.Code, w.Body.String())
	}
	after, err := os.ReadFile(filepath.Join(root, "agents", "helper", "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"# owned by the platform team", "manage:", "tools:", "api:", "quickly"} {
		if !strings.Contains(string(after), key) {
			t.Fatalf("a raw-bytes round trip dropped %q:\n%s", key, after)
		}
	}
}

func TestRawManifestIsReadScopedAndScoped404(t *testing.T) {
	s, _ := writableServer(t)
	tests := []struct {
		name, path, token string
		want              int
	}{
		{"no token", "/api/agents/helper/manifest", "", http.StatusUnauthorized},
		{"read is enough", "/api/agents/helper/manifest", "t-admin", http.StatusOK},
		{"unknown agent", "/api/agents/nope/manifest", "t-admin", http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if w := do(t, s, "GET", tc.path, "", tc.token); w.Code != tc.want {
				t.Fatalf("want %d, got %d", tc.want, w.Code)
			}
		})
	}
}

// TestRawManifestStaysReadableWhenTheFolderStopsCompiling locks in the property
// that makes the raw-manifest route useful at the worst moment: after someone
// saves a manifest that does not parse. Discovery keeps the last-good entry, and
// the route reads current bytes from disk, so the editor can still load the
// broken text and fix it — rather than 404ing precisely when the folder needs
// repair through the surface meant to repair it.
func TestRawManifestStaysReadableWhenTheFolderStopsCompiling(t *testing.T) {
	s, root := writableServer(t)
	path := filepath.Join(root, "agents", "helper", "agent.yaml")

	broken := "does: helps people\nnonsense_key: true\n"
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	// The rescan rejects the folder — strict decode, unknown key.
	if _, _, _, err := s.Registry.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, le := range s.Registry.Errors() {
		if strings.Contains(le.Err.Error(), "nonsense_key") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected the broken folder to be reported: %+v", s.Registry.Errors())
	}

	// And yet the raw bytes are still readable, so the editor can fix them.
	w := do(t, s, "GET", "/api/agents/helper/manifest", "", "t-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("a non-compiling folder must stay loadable: %d %s", w.Code, w.Body.String())
	}
	if got := decode(t, w)["manifest"]; got != broken {
		t.Fatalf("manifest = %q, want the current (broken) bytes", got)
	}

	// Repairing it through the same surface works.
	fixed := "does: helps people\n"
	body, err := json.Marshal(map[string]any{"manifest": fixed})
	if err != nil {
		t.Fatal(err)
	}
	if w := do(t, s, "PUT", "/api/agents/helper", string(body), "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("repair: %d %s", w.Code, w.Body.String())
	}
	if _, _, _, err := s.Registry.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.Registry.Errors()) != 0 {
		t.Fatalf("folder should compile after the repair: %+v", s.Registry.Errors())
	}
}
