package gateway

import (
	"context"
	"sync"
	"time"
)

// Upstream is a provider endpoint. KeyEnv NAMES the environment variable holding
// the credential; the value is read at the moment of use and never stored.
type Upstream struct {
	BaseURL string
	KeyEnv  string
}

// Policy is the gateway-side policy for ONE platform token. Identity (tenant,
// scopes, agent allowlist) is NOT duplicated here — that stays in internal/authz;
// this record only carries what the gateway adds on top.
type Policy struct {
	// Token is the platform token this policy belongs to.
	Token string
	// Models is the model allowlist. The single entry "*" allows any model; an
	// empty allowlist fails closed (nothing is allowed).
	Models []string
	// Fallbacks maps a requested model to ordered alternates, tried only when an
	// attempt fails with an upstream 5xx or a timeout.
	Fallbacks map[string][]string
	// Routes optionally overrides the upstream for a specific model (same
	// dialect), so a fallback candidate can live at another provider.
	Routes map[string]Upstream
	// CacheTTL > 0 opts this token into the response cache.
	CacheTTL time.Duration
	// TokenBudget / AgentBudget are nil when that dimension is unlimited.
	TokenBudget *BudgetLimit
	AgentBudget *BudgetLimit
}

// AllowsModel reports whether model is allowlisted for this token.
func (p Policy) AllowsModel(model string) bool {
	if model == "" {
		return false
	}
	for _, m := range p.Models {
		if m == "*" || m == model {
			return true
		}
	}
	return false
}

// candidates returns the ordered attempt list for a requested model: the model
// itself followed by its allowlisted fallbacks.
func (p Policy) candidates(model string) []string {
	out := []string{model}
	for _, alt := range p.Fallbacks[model] {
		if alt != model && p.AllowsModel(alt) {
			out = append(out, alt)
		}
	}
	return out
}

// PolicyStore resolves the gateway policy for a token.
//
// internal/store implements this over the tokens/budgets tables; the gateway
// never caches the result, so a policy change takes effect on the next call.
type PolicyStore interface {
	Policy(ctx context.Context, tenant, token string) (Policy, bool, error)
}

// MemoryPolicies is an in-memory PolicyStore (dev mode + tests).
type MemoryPolicies struct {
	mu sync.RWMutex
	by map[string]Policy
}

// NewMemoryPolicies builds a policy store holding the given policies.
func NewMemoryPolicies(policies ...Policy) *MemoryPolicies {
	m := &MemoryPolicies{by: make(map[string]Policy, len(policies))}
	for _, p := range policies {
		m.Put(p)
	}
	return m
}

func (m *MemoryPolicies) Put(p Policy) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.by[p.Token] = p
}

func (m *MemoryPolicies) Policy(_ context.Context, _ string, token string) (Policy, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.by[token]
	return p, ok, nil
}
