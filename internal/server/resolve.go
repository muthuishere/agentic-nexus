package server

// Request-context dependency injection (task 7.4, design D5).
//
// One folder serves many tenants, so "which model, which tools, which extra
// instructions" is not a property of the folder — it is resolved per request
// from the authenticated identity plus the request itself. Precedence is fixed:
//
//	permitted request overrides > tenant policy > folder manifest > platform default
//
// Resolve is PURE: no HTTP, no globals, no clock, no I/O. Every layer is an
// argument, which is what makes the precedence table testable directly.

import (
	"net/http"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

// OverrideScope is the scope a token must carry for a per-request override to be
// honored. Changing the model, tools or instructions of a run is a configuration
// change, so it takes `write` (admin implies it). A token with only `run` may
// start runs but never re-configure them.
const OverrideScope = authz.ScopeWrite

// RunLayer names where a resolved field came from. It is recorded on every
// resolution so an operator can answer "why did this run use that model?".
type RunLayer string

const (
	LayerRequest  RunLayer = "request"
	LayerTenant   RunLayer = "tenant"
	LayerManifest RunLayer = "manifest"
	LayerDefault  RunLayer = "default"
	LayerNone     RunLayer = ""
)

// RunOverrides is what one request asks for. A zero field asks for nothing.
type RunOverrides struct {
	Model        manifest.Model
	Tools        []string
	Instructions string
	MaxTurns     int
}

// TenantPolicy is one tenant's standing configuration. It outranks the folder
// manifest, so the same folder can serve a tenant pinned to a cheap model and a
// tenant pinned to a strong one.
type TenantPolicy struct {
	Model        manifest.Model
	Tools        []string
	Instructions string
	MaxTurns     int
}

// RunDefaults is the platform floor — the last layer, always present.
type RunDefaults struct {
	Model        manifest.Model
	Tools        []string
	Instructions string
	MaxTurns     int
}

// RunSpec is the effective configuration for ONE run.
type RunSpec struct {
	Model        manifest.Model    `json:"model"`
	Tools        []string          `json:"tools,omitempty"`
	Instructions string            `json:"instructions,omitempty"`
	MaxTurns     int               `json:"max_turns,omitempty"`
	Tenant       string            `json:"tenant,omitempty"`
	Agent        string            `json:"agent,omitempty"`
	From         map[string]string `json:"from,omitempty"`
	// Refused lists the overrides dropped because the token lacked
	// OverrideScope. A refused override is NOT an error: resolution continues
	// with the next layer, and the refusal is reported.
	Refused []string `json:"refused,omitempty"`
}

// Resolve computes the effective run configuration. entry may be nil (a workflow
// step or a folderless call); policies and defaults may be zero.
func Resolve(entry *discovery.Entry, id authz.Identity, ov RunOverrides, policies map[string]TenantPolicy, defaults RunDefaults) RunSpec {
	spec := RunSpec{Tenant: id.Tenant, From: map[string]string{}}
	policy := policies[id.Tenant]
	mayOverride := id.Token.HasScope(OverrideScope)

	var (
		manifestModel manifest.Model
		manifestTools []string
		manifestTurns int
	)
	if entry != nil {
		spec.Agent = entry.Name
		if entry.Manifest != nil {
			manifestModel = entry.Manifest.Model
			manifestTurns = entry.Manifest.Budget.MaxTurns
		}
		if entry.Compiled != nil {
			for _, t := range entry.Compiled.Tools() {
				manifestTools = append(manifestTools, t.Name)
			}
		}
	}
	// ---- model ----
	// A model override is a single value: provider and name travel together, so a
	// half-override cannot mix one tenant's provider with another's model name.
	spec.Model, spec.From["model"] = resolveModel(ov.Model, mayOverride, &spec, policy.Model, manifestModel, defaults.Model)

	// ---- tools ----
	switch {
	case len(ov.Tools) > 0 && mayOverride:
		spec.Tools, spec.From["tools"] = ov.Tools, string(LayerRequest)
	case len(ov.Tools) > 0:
		spec.refuse("tools")
		fallthrough
	default:
		switch {
		case len(policy.Tools) > 0:
			spec.Tools, spec.From["tools"] = policy.Tools, string(LayerTenant)
		case len(manifestTools) > 0:
			spec.Tools, spec.From["tools"] = manifestTools, string(LayerManifest)
		case len(defaults.Tools) > 0:
			spec.Tools, spec.From["tools"] = defaults.Tools, string(LayerDefault)
		}
	}

	// ---- instructions ----
	// The folder's own SOUL is applied by the runtime; this layer carries the
	// EXTRA instructions a tenant or a request adds on top of it.
	switch {
	case ov.Instructions != "" && mayOverride:
		spec.Instructions, spec.From["instructions"] = ov.Instructions, string(LayerRequest)
	case ov.Instructions != "":
		spec.refuse("instructions")
		fallthrough
	default:
		switch {
		case policy.Instructions != "":
			spec.Instructions, spec.From["instructions"] = policy.Instructions, string(LayerTenant)
		case defaults.Instructions != "":
			spec.Instructions, spec.From["instructions"] = defaults.Instructions, string(LayerDefault)
		}
	}

	// ---- turn budget ----
	switch {
	case ov.MaxTurns > 0 && mayOverride:
		spec.MaxTurns, spec.From["max_turns"] = ov.MaxTurns, string(LayerRequest)
	case ov.MaxTurns > 0:
		spec.refuse("max_turns")
		fallthrough
	default:
		switch {
		case policy.MaxTurns > 0:
			spec.MaxTurns, spec.From["max_turns"] = policy.MaxTurns, string(LayerTenant)
		case manifestTurns > 0:
			spec.MaxTurns, spec.From["max_turns"] = manifestTurns, string(LayerManifest)
		case defaults.MaxTurns > 0:
			spec.MaxTurns, spec.From["max_turns"] = defaults.MaxTurns, string(LayerDefault)
		}
	}
	return spec
}

// resolveModel picks the model layer and records the refusal, if any.
func resolveModel(want manifest.Model, mayOverride bool, spec *RunSpec, layers ...manifest.Model) (manifest.Model, string) {
	if want.Name != "" || want.Provider != "" {
		if mayOverride {
			return want, string(LayerRequest)
		}
		spec.refuse("model")
	}
	names := []RunLayer{LayerTenant, LayerManifest, LayerDefault}
	for i, m := range layers {
		if m.Name != "" || m.Provider != "" {
			return m, string(names[i])
		}
	}
	return manifest.Model{}, string(LayerNone)
}

func (s *RunSpec) refuse(field string) { s.Refused = append(s.Refused, field) }

// overridesFrom reads the per-request overrides off an HTTP request. Keeping the
// wire format OUT of Resolve is the point: the resolver stays pure and the
// transport stays replaceable.
func overridesFrom(r *http.Request, body map[string]any) RunOverrides {
	var ov RunOverrides
	get := func(key string) string {
		if v, ok := body[key].(string); ok {
			return v
		}
		return r.URL.Query().Get(key)
	}
	ov.Model.Name = get("model")
	ov.Model.Provider = get("provider")
	ov.Instructions = get("instructions")
	if raw, ok := body["tools"].([]any); ok {
		for _, t := range raw {
			if name, ok := t.(string); ok && name != "" {
				ov.Tools = append(ov.Tools, name)
			}
		}
	}
	if turns, ok := body["max_turns"].(float64); ok && turns > 0 {
		ov.MaxTurns = int(turns)
	}
	return ov
}

// resolveRun is the HTTP-side wrapper: identity from the request context, the
// server's configured policy layers, and the pure resolver.
func (s *Server) resolveRun(r *http.Request, entry *discovery.Entry, ov RunOverrides) RunSpec {
	id, _ := authz.IdentityFrom(r.Context())
	if s.DevMode {
		// Dev mode has no identity to resolve from, and refusing every override
		// there would be indistinguishable from a broken resolver. Dev is already
		// loopback-only and unauthenticated, so overrides are simply permitted.
		id.Token.Scopes = append(id.Token.Scopes, OverrideScope)
	}
	return Resolve(entry, id, ov, s.Policies, s.Defaults)
}
