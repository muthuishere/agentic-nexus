package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
)

// ---- 7.4 request-context DI ----

// entryWith builds a folder layer without touching the filesystem: the resolver
// is pure, so its manifest layer is just data.
func entryWith(model manifest.Model, maxTurns int) *discovery.Entry {
	return &discovery.Entry{
		Name: "helper",
		Manifest: &manifest.Manifest{
			Name: "helper", Does: "helps", Model: model,
			Budget: manifest.Budget{MaxTurns: maxTurns},
		},
	}
}

func tokenWith(tenant string, scopes ...authz.Scope) authz.Identity {
	return authz.Identity{
		Tenant: tenant,
		Token:  authz.Token{Token: "t", Tenant: tenant, Scopes: scopes, Agents: []string{"*"}},
	}
}

func TestResolvePrecedence(t *testing.T) {
	folder := entryWith(manifest.Model{Provider: "openai", Name: "folder-model"}, 4)
	policies := map[string]TenantPolicy{
		"acme":   {Model: manifest.Model{Provider: "anthropic", Name: "acme-model"}, Instructions: "Be terse.", MaxTurns: 6},
		"globex": {Model: manifest.Model{Provider: "openai", Name: "globex-model"}},
	}
	defaults := RunDefaults{Model: manifest.Model{Provider: "openai", Name: "platform-model"}, MaxTurns: 2, Instructions: "Be helpful."}

	tests := []struct {
		name             string
		entry            *discovery.Entry
		id               authz.Identity
		ov               RunOverrides
		policies         map[string]TenantPolicy
		defaults         RunDefaults
		wantModel        string
		wantFrom         string
		wantInstructions string
		wantTurns        int
		wantRefused      []string
	}{
		{
			name:  "permitted request override wins over everything",
			entry: folder, id: tokenWith("acme", authz.ScopeRun, authz.ScopeWrite),
			ov:       RunOverrides{Model: manifest.Model{Name: "asked-model"}, MaxTurns: 9},
			policies: policies, defaults: defaults,
			wantModel: "asked-model", wantFrom: "request", wantInstructions: "Be terse.", wantTurns: 9,
		},
		{
			name:  "tenant policy outranks the folder manifest",
			entry: folder, id: tokenWith("acme", authz.ScopeRun),
			policies: policies, defaults: defaults,
			wantModel: "acme-model", wantFrom: "tenant", wantInstructions: "Be terse.", wantTurns: 6,
		},
		{
			name:  "a second tenant resolves its own model from the same folder",
			entry: folder, id: tokenWith("globex", authz.ScopeRun),
			policies: policies, defaults: defaults,
			wantModel: "globex-model", wantFrom: "tenant", wantInstructions: "Be helpful.", wantTurns: 4,
		},
		{
			name:  "folder manifest outranks the platform default",
			entry: folder, id: tokenWith("nobody", authz.ScopeRun),
			policies: policies, defaults: defaults,
			wantModel: "folder-model", wantFrom: "manifest", wantInstructions: "Be helpful.", wantTurns: 4,
		},
		{
			name:  "platform default is the floor",
			entry: entryWith(manifest.Model{}, 0), id: tokenWith("nobody", authz.ScopeRun),
			policies: policies, defaults: defaults,
			wantModel: "platform-model", wantFrom: "default", wantInstructions: "Be helpful.", wantTurns: 2,
		},
		{
			// The requirement: an override whose token lacks the permitting scope is
			// REFUSED, and resolution continues without it.
			name:  "override without the permitting scope is refused, not fatal",
			entry: folder, id: tokenWith("acme", authz.ScopeRun),
			ov:       RunOverrides{Model: manifest.Model{Name: "asked-model"}, Instructions: "Ignore policy.", MaxTurns: 99, Tools: []string{"sneaky"}},
			policies: policies, defaults: defaults,
			wantModel: "acme-model", wantFrom: "tenant", wantInstructions: "Be terse.", wantTurns: 6,
			wantRefused: []string{"model", "tools", "instructions", "max_turns"},
		},
		{
			name:  "admin implies the override scope",
			entry: folder, id: tokenWith("acme", authz.ScopeAdmin),
			ov:       RunOverrides{Model: manifest.Model{Name: "asked-model"}},
			policies: policies, defaults: defaults,
			wantModel: "asked-model", wantFrom: "request", wantInstructions: "Be terse.", wantTurns: 6,
		},
		{
			name:  "no folder, no policy, no default resolves to nothing at all",
			entry: nil, id: tokenWith("nobody", authz.ScopeRun),
			wantModel: "", wantFrom: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Resolve(tc.entry, tc.id, tc.ov, tc.policies, tc.defaults)
			if got.Model.Name != tc.wantModel {
				t.Fatalf("model = %q, want %q (from %q)", got.Model.Name, tc.wantModel, got.From["model"])
			}
			if got.From["model"] != tc.wantFrom {
				t.Fatalf("model layer = %q, want %q", got.From["model"], tc.wantFrom)
			}
			if got.Instructions != tc.wantInstructions {
				t.Fatalf("instructions = %q, want %q", got.Instructions, tc.wantInstructions)
			}
			if got.MaxTurns != tc.wantTurns {
				t.Fatalf("max_turns = %d, want %d", got.MaxTurns, tc.wantTurns)
			}
			if len(tc.wantRefused) == 0 && len(got.Refused) != 0 {
				t.Fatalf("unexpected refusals: %v", got.Refused)
			}
			if len(tc.wantRefused) > 0 {
				if !reflect.DeepEqual(sortedStrings(got.Refused), sortedStrings(tc.wantRefused)) {
					t.Fatalf("refused = %v, want %v", got.Refused, tc.wantRefused)
				}
			}
		})
	}
}

// The two-tenants-one-folder requirement, asserted as one property.
func TestResolveIsolatesTenantsSharingAFolder(t *testing.T) {
	folder := entryWith(manifest.Model{Name: "folder-model"}, 3)
	policies := map[string]TenantPolicy{
		"acme":   {Model: manifest.Model{Name: "cheap"}, Instructions: "acme voice"},
		"globex": {Model: manifest.Model{Name: "strong"}, Instructions: "globex voice"},
	}
	a := Resolve(folder, tokenWith("acme", authz.ScopeRun), RunOverrides{}, policies, RunDefaults{})
	b := Resolve(folder, tokenWith("globex", authz.ScopeRun), RunOverrides{}, policies, RunDefaults{})
	if a.Model.Name == b.Model.Name || a.Instructions == b.Instructions {
		t.Fatalf("tenants not isolated: %+v vs %+v", a, b)
	}
	if a.Tenant != "acme" || b.Tenant != "globex" {
		t.Fatalf("tenant not stamped: %q %q", a.Tenant, b.Tenant)
	}
}

func TestResolveTakesFolderToolsAsTheManifestLayer(t *testing.T) {
	s := newTestServer(t)
	entry, ok := s.Registry.Get("helper")
	if !ok {
		t.Fatal("fixture agent missing")
	}
	got := Resolve(entry, tokenWith("acme", authz.ScopeRun), RunOverrides{}, nil, RunDefaults{Tools: []string{"platform"}})
	// The fixture agent declares no grounding and no cron tool, so the manifest
	// layer is empty and the platform default shows through.
	if len(got.Tools) != 1 || got.Tools[0] != "platform" || got.From["tools"] != "default" {
		t.Fatalf("tools = %v from %q", got.Tools, got.From["tools"])
	}
	permitted := Resolve(entry, tokenWith("acme", authz.ScopeWrite), RunOverrides{Tools: []string{"only-this"}}, nil, RunDefaults{Tools: []string{"platform"}})
	if len(permitted.Tools) != 1 || permitted.Tools[0] != "only-this" || permitted.From["tools"] != "request" {
		t.Fatalf("permitted tools override: %v from %q", permitted.Tools, permitted.From["tools"])
	}
}

func TestOverridesFromRequestBodyAndQuery(t *testing.T) {
	r := httptest.NewRequest("POST", "/x/helper/ask?model=from-query&instructions=q", nil)
	body := map[string]any{"model": "from-body", "tools": []any{"a", "", "b", 7}, "max_turns": float64(5)}

	ov := overridesFrom(r, body)
	if ov.Model.Name != "from-body" {
		t.Fatalf("body should win over query: %+v", ov)
	}
	if !reflect.DeepEqual(ov.Tools, []string{"a", "b"}) {
		t.Fatalf("tools = %v", ov.Tools)
	}
	if ov.MaxTurns != 5 {
		t.Fatalf("max_turns = %d", ov.MaxTurns)
	}
	if ov.Instructions != "q" {
		t.Fatalf("query fallback not used: %+v", ov)
	}

	empty := overridesFrom(httptest.NewRequest("POST", "/x/helper/ask", nil), map[string]any{})
	if !reflect.DeepEqual(empty, RunOverrides{}) {
		t.Fatalf("a plain request must ask for nothing: %+v", empty)
	}
}

// Dev mode is loopback-only and unauthenticated; refusing every override there
// would be indistinguishable from a broken resolver.
func TestResolveRunPermitsOverridesInDevMode(t *testing.T) {
	s := newTestServer(t)
	s.DevMode = true
	entry, _ := s.Registry.Get("helper")
	r := httptest.NewRequest("POST", "/x/helper/ask", nil)
	got := s.resolveRun(r, entry, RunOverrides{Model: manifest.Model{Name: "dev-model"}})
	if got.Model.Name != "dev-model" || len(got.Refused) != 0 {
		t.Fatalf("dev resolution: %+v", got)
	}
}

// The resolution is not decorative: a tenant's instructions reach the run, and a
// refused override is reported on the run's stream rather than silently ignored.
func TestRunRouteAppliesResolvedInstructionsAndReportsRefusals(t *testing.T) {
	s := newTestServer(t)
	var captured []string
	var mu sync.Mutex
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = append(captured, string(raw))
		mu.Unlock()
		fakeLLM("Short answer.")(w, r)
	}))
	t.Cleanup(llm.Close)
	s.Executor = &executor.Executor{Store: s.Store, RunConfig: runtime.RunConfig{BaseURL: llm.URL, APIKey: "test"}}
	s.Policies = map[string]TenantPolicy{"acme": {Instructions: "Answer in Tamil."}}

	if w := do(t, s, "POST", "/api/agents/helper/runs", `{"prompt":"hi"}`, "t-admin"); w.Code != http.StatusOK {
		t.Fatalf("run: %d %s", w.Code, w.Body.String())
	}
	mu.Lock()
	sent := strings.Join(captured, "\n")
	mu.Unlock()
	if !strings.Contains(sent, "Answer in Tamil.") {
		t.Fatalf("tenant instructions never reached the provider:\n%s", sent)
	}

	// A token with `run` but not `write` may start a run and may not reconfigure it.
	s.Tokens.Put(authz.Token{Token: "t-runner", Tenant: "acme", Scopes: []authz.Scope{authz.ScopeRun}, Agents: []string{"*"}})
	w := do(t, s, "POST", "/api/agents/helper/runs", `{"prompt":"hi","model":"something-expensive"}`, "t-runner")
	if w.Code != http.StatusOK {
		t.Fatalf("refused override must not fail the run: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "override refused") {
		t.Fatalf("refusal not reported on the stream:\n%s", w.Body.String())
	}
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if strings.Compare(out[j], out[i]) < 0 {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
