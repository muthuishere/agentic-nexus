package authz

import (
	"encoding/json"
	"net/http"
	"sync"
)

// Agent is a tenant-owned resource; identity is (Tenant, Name).
type Agent struct {
	Tenant string `json:"-"`
	Name   string `json:"name"`
}

// Agents is an in-memory agent registry, keyed by tenant.
type Agents struct {
	mu       sync.RWMutex
	byTenant map[string][]Agent
}

func NewAgents() *Agents {
	return &Agents{byTenant: make(map[string][]Agent)}
}

func (a *Agents) Put(ag Agent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, cur := range a.byTenant[ag.Tenant] {
		if cur.Name == ag.Name {
			a.byTenant[ag.Tenant][i] = ag
			return
		}
	}
	a.byTenant[ag.Tenant] = append(a.byTenant[ag.Tenant], ag)
}

// ListVisible returns the tenant's agents further filtered by the token's
// allowlist — a token sees only what it may touch.
func (a *Agents) ListVisible(id Identity) []Agent {
	a.mu.RLock()
	defer a.mu.RUnlock()
	visible := []Agent{}
	for _, ag := range a.byTenant[id.Tenant] {
		if id.Token.AllowsAgent(ag.Name) {
			visible = append(visible, ag)
		}
	}
	return visible
}

// Get resolves an agent within one tenant only — cross-tenant names simply
// don't exist from the caller's point of view.
func (a *Agents) Get(tenant, name string) (Agent, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, ag := range a.byTenant[tenant] {
		if ag.Name == name {
			return ag, true
		}
	}
	return Agent{}, false
}

// NewServer wires the demo routes with per-route Authorize middleware:
//
//	GET  /agents             read   — list agents visible to the token
//	POST /agents/{name}/run  run    — per-agent ACL enforced from the path
//	PUT  /agents/{name}      write  — per-agent ACL enforced from the path
//	POST /admin/tokens       admin  — mint a token (into the caller's tenant)
func NewServer(store *Store, agents *Agents) http.Handler {
	mux := http.NewServeMux()

	handle := func(pattern string, scope Scope, agentFromPath bool, h http.HandlerFunc) {
		mux.Handle(pattern, Authorize(store, scope, agentFromPath)(h))
	}

	handle("GET /agents", ScopeRead, false, func(w http.ResponseWriter, r *http.Request) {
		id, _ := IdentityFrom(r.Context())
		writeJSON(w, http.StatusOK, agents.ListVisible(id))
	})

	handle("POST /agents/{name}/run", ScopeRun, true, func(w http.ResponseWriter, r *http.Request) {
		id, _ := IdentityFrom(r.Context())
		name := r.PathValue("name")
		if _, ok := agents.Get(id.Tenant, name); !ok {
			http.Error(w, "no such agent", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"tenant": id.Tenant, "agent": name, "status": "started",
		})
	})

	handle("PUT /agents/{name}", ScopeWrite, true, func(w http.ResponseWriter, r *http.Request) {
		id, _ := IdentityFrom(r.Context())
		name := r.PathValue("name")
		agents.Put(Agent{Tenant: id.Tenant, Name: name})
		writeJSON(w, http.StatusOK, map[string]string{
			"tenant": id.Tenant, "agent": name, "status": "updated",
		})
	})

	handle("POST /admin/tokens", ScopeAdmin, false, func(w http.ResponseWriter, r *http.Request) {
		id, _ := IdentityFrom(r.Context())
		var req struct {
			Token  string   `json:"token"`
			Scopes []Scope  `json:"scopes"`
			Agents []string `json:"agents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
			http.Error(w, "bad token request", http.StatusBadRequest)
			return
		}
		// Minted tokens are pinned to the minter's tenant — an admin cannot
		// issue credentials for another tenant.
		store.Put(Token{Token: req.Token, Tenant: id.Tenant, Scopes: req.Scopes, Agents: req.Agents})
		writeJSON(w, http.StatusCreated, map[string]string{"tenant": id.Tenant, "token": req.Token})
	})

	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
