// Package authz provides token-scope + per-agent ACL middleware for the
// platform server (S11 shape, ported; ADR 0002 decision 5).
//
// Shape under test:
//   - Token = {token, tenant, scopes ⊆ {read,write,run,admin}, agents
//     allowlist or "*"}; admin implies every scope;
//   - Authorize(store, scope, agentFromPath) is plain net/http middleware:
//     401 unknown/missing token, 403 wrong scope, 403 agent not allowlisted;
//   - on success the full Identity (tenant included) is stamped into the
//     request context, and handlers do tenant-scoped resource resolution
//     (an agent is (tenant, name), so cross-tenant names 404 even with "*").
package authz

import (
	"context"
	"net/http"
	"strings"
	"sync"
)

// Scope is one permission a token may carry.
type Scope string

const (
	ScopeRead  Scope = "read"
	ScopeWrite Scope = "write"
	ScopeRun   Scope = "run"
	ScopeAdmin Scope = "admin"
)

// Token is the credential record held by the store.
type Token struct {
	Token  string
	Tenant string
	Scopes []Scope
	// Agents is the allowlist of agent names this token may touch.
	// The single entry "*" means every agent of the token's tenant.
	Agents []string
}

// HasScope reports whether the token carries scope; admin implies all.
func (t Token) HasScope(s Scope) bool {
	for _, have := range t.Scopes {
		if have == s || have == ScopeAdmin {
			return true
		}
	}
	return false
}

// AllowsAgent reports whether the token's allowlist covers the agent name.
func (t Token) AllowsAgent(name string) bool {
	for _, a := range t.Agents {
		if a == "*" || a == name {
			return true
		}
	}
	return false
}

// Store is an in-memory token store.
type Store struct {
	mu     sync.RWMutex
	tokens map[string]Token
}

func NewStore() *Store {
	return &Store{tokens: make(map[string]Token)}
}

func (s *Store) Put(t Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[t.Token] = t
}

// Len reports how many tokens are loaded (serve mode refuses to start at 0).
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.tokens)
}

func (s *Store) Lookup(token string) (Token, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tokens[token]
	return t, ok
}

// Identity is what authorization stamps into the request context.
type Identity struct {
	Tenant string
	Token  Token
}

type ctxKey struct{}

// IdentityFrom returns the authenticated identity, if any.
func IdentityFrom(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	return id, ok
}

// TenantFrom returns the authenticated tenant ("" if unauthenticated).
func TenantFrom(ctx context.Context) string {
	id, _ := IdentityFrom(ctx)
	return id.Tenant
}

// Authorize wraps next with token authentication + authorization:
//
//	401 — no bearer token, or token unknown;
//	403 — token lacks scope (admin implies all);
//	403 — agentFromPath is set and r.PathValue("name") is not allowlisted.
//
// On success the Identity is stamped into the request context.
func Authorize(store *Store, scope Scope, agentFromPath bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, ok := bearerToken(r)
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer realm="agentic-nexus"`)
				http.Error(w, "missing bearer token", http.StatusUnauthorized)
				return
			}
			tok, ok := store.Lookup(raw)
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				http.Error(w, "unknown token", http.StatusUnauthorized)
				return
			}
			if !tok.HasScope(scope) {
				http.Error(w, "insufficient scope: need "+string(scope), http.StatusForbidden)
				return
			}
			if agentFromPath {
				if name := r.PathValue("name"); !tok.AllowsAgent(name) {
					http.Error(w, "agent not permitted for this token", http.StatusForbidden)
					return
				}
			}
			id := Identity{Tenant: tok.Tenant, Token: tok}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, id)))
		})
	}
}

func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	return h[len(prefix):], true
}
