package server

// Cost ledger API (M2). The M1 ledger already answers every question the ops
// view asks — spend and tokens by agent, model, token and node, plus the budget
// counters — but it had no HTTP projection, so none of it could be rendered.
// This file is that projection, and nothing more: it maps query parameters onto
// store.CostFilter and returns what the store returns.
//
// Two rules are load-bearing here:
//
//  1. THE DIMENSION SET IS CLOSED. `/api/cost/by/{dimension}` resolves the path
//     value through an allowlist and answers 400 for anything else. The store
//     enforces the same thing; keeping it at the edge means an unknown dimension
//     never even reaches a query builder.
//  2. TENANT SCOPING IS NOT OPTIONAL. A caller with a tenant sees that tenant's
//     rows and no others, and asking for someone else's slice is a 404 — never a
//     403, which would confirm the other tenant exists (the visibleRun rule in
//     workflow.go).
//
// No pricing lives here. A model with no price produces a zero-cost row, and the
// row is still reported: "we spent nothing on this call" is an answer the ops
// view has to be able to give.

import (
	"net/http"
	"strconv"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/store"
)

const (
	// defaultCostLimit is how many ledger ROWS a request returns by default. The
	// totals and aggregates are never limited — they always cover the whole
	// filtered slice, which is what makes them reconcile.
	defaultCostLimit = 100
	// maxCostLimit clamps an over-eager client rather than letting one request
	// stream the whole ledger.
	maxCostLimit = 1000
)

// costDimensions is the HTTP-edge allowlist for /api/cost/by/{dimension}.
// "token" is accepted as the friendly spelling of the ledger's token_id column;
// the response always echoes the canonical store dimension.
var costDimensions = map[string]store.CostDimension{
	"tenant":   store.CostByTenant,
	"token":    store.CostByToken,
	"token_id": store.CostByToken,
	"agent":    store.CostByAgent,
	"model":    store.CostByModel,
	"node":     store.CostByNode,
}

// costFilterEcho is the filter as the response reports it back, so a client can
// see exactly which slice it is looking at (including the tenant the server
// imposed on it).
type costFilterEcho struct {
	Tenant  string `json:"tenant,omitempty"`
	TokenID string `json:"token_id,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Model   string `json:"model,omitempty"`
	Node    string `json:"node,omitempty"`
	RunID   string `json:"run_id,omitempty"`
	Since   string `json:"since,omitempty"`
	Until   string `json:"until,omitempty"`
	Limit   int    `json:"limit"`
}

func echoOf(f store.CostFilter) costFilterEcho {
	e := costFilterEcho{
		Tenant: f.Tenant, TokenID: f.TokenID, Agent: f.Agent,
		Model: f.Model, Node: f.Node, RunID: f.RunID, Limit: f.Limit,
	}
	if !f.Since.IsZero() {
		e.Since = f.Since.UTC().Format(time.RFC3339Nano)
	}
	if !f.Until.IsZero() {
		e.Until = f.Until.UTC().Format(time.RFC3339Nano)
	}
	return e
}

// costReady reports whether the ledger is readable. A half-wired server answers
// 503; it never panics on a nil store.
func (s *Server) costReady(w http.ResponseWriter) bool {
	if s.Store == nil {
		http.Error(w, "cost ledger not configured", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// costFilter parses the query into a store.CostFilter. It returns the HTTP
// status the caller should answer with when the request is not answerable:
// 400 for a malformed parameter, 404 for another tenant's slice.
func (s *Server) costFilter(r *http.Request) (store.CostFilter, int, string) {
	q := r.URL.Query()
	f := store.CostFilter{
		TokenID: q.Get("token"),
		Agent:   q.Get("agent"),
		Model:   q.Get("model"),
		Node:    q.Get("node"),
		RunID:   q.Get("run"),
		Limit:   defaultCostLimit,
	}
	if f.TokenID == "" {
		// The ledger column is token_id; accept its own name too.
		f.TokenID = q.Get("token_id")
	}
	if f.RunID == "" {
		f.RunID = q.Get("run_id")
	}

	// Tenant scoping. A caller WITH a tenant is pinned to it; a request naming a
	// different tenant is not found, because that slice does not exist for this
	// caller. A caller without a tenant (dev mode) reads what it asks for.
	asked := q.Get("tenant")
	switch caller := s.callerTenant(r); {
	case caller == "":
		f.Tenant = asked
	case asked != "" && asked != caller:
		return f, http.StatusNotFound, ""
	default:
		f.Tenant = caller
	}

	for _, p := range []struct {
		name string
		dest *time.Time
	}{{"since", &f.Since}, {"until", &f.Until}} {
		raw := q.Get(p.name)
		if raw == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return f, http.StatusBadRequest, p.name + " must be an RFC3339 timestamp (e.g. 2026-07-24T15:00:00Z)"
		}
		*p.dest = t
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return f, http.StatusBadRequest, "limit must be a non-negative integer"
		}
		if n == 0 || n > maxCostLimit {
			n = maxCostLimit
		}
		f.Limit = n
	}
	return f, 0, ""
}

// listCost returns the totals for the filtered slice AND the rows beneath them.
// The total is computed over the WHOLE slice, not over the returned page, so the
// two always reconcile even when `limit` truncates the rows.
func (s *Server) listCost(w http.ResponseWriter, r *http.Request) {
	if !s.costReady(w) {
		return
	}
	f, code, msg := s.costFilter(r)
	if code != 0 {
		s.costRefuse(w, r, code, msg)
		return
	}
	total, err := s.Store.CostTotal(f)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	entries, err := s.Store.ListCost(f)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if entries == nil {
		entries = []store.CostEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total": total, "entries": entries, "filter": echoOf(f),
	})
}

// costByDimension groups the filtered slice by ONE allowlisted dimension.
func (s *Server) costByDimension(w http.ResponseWriter, r *http.Request) {
	if !s.costReady(w) {
		return
	}
	dim, ok := costDimensions[r.PathValue("dimension")]
	if !ok {
		http.Error(w, "unknown cost dimension (want one of tenant, token, agent, model, node)", http.StatusBadRequest)
		return
	}
	f, code, msg := s.costFilter(r)
	if code != 0 {
		s.costRefuse(w, r, code, msg)
		return
	}
	groups, err := s.Store.CostByDimension(dim, f)
	if err != nil {
		// The store owns the same allowlist; a rejection here is a 400, not a 500.
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if groups == nil {
		groups = []store.CostGroup{}
	}
	total, err := s.Store.CostTotal(f)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dimension": string(dim), "groups": groups, "total": total, "filter": echoOf(f),
	})
}

// budgetView is one budget counter plus the two derived numbers the ops view
// renders: whether it is over, and how much of it is burnt.
type budgetView struct {
	store.Budget
	// Over is Budget.Exceeded() materialised for a JSON client.
	Over bool `json:"exceeded"`
	// Burn is spent/limit, clamped to 0 for an unlimited counter (a zero limit
	// must never render as +Inf, which is not even valid JSON).
	Burn float64 `json:"burn"`
	// WindowSeconds restates Window, which marshals as a nanosecond integer.
	WindowSeconds int64 `json:"window_seconds"`
}

// listBudgets reports the gateway budget counters — the "budget burn" half of
// the ops view. Tenant-scoped like every other read: a caller with a tenant sees
// only its own counters.
func (s *Server) listBudgets(w http.ResponseWriter, r *http.Request) {
	if !s.costReady(w) {
		return
	}
	budgets, err := s.Store.ListBudgets()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	caller := s.callerTenant(r)
	out := make([]budgetView, 0, len(budgets))
	for _, b := range budgets {
		if caller != "" && b.Tenant != "" && b.Tenant != caller {
			continue
		}
		v := budgetView{Budget: b, Over: b.Exceeded(), WindowSeconds: int64(b.Window / time.Second)}
		if b.LimitUSD > 0 {
			v.Burn = b.SpentUSD / b.LimitUSD
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"budgets": out})
}

// costRefuse renders a refusal from costFilter: 404 carries no body detail on
// purpose (the resource simply is not there for this caller).
func (s *Server) costRefuse(w http.ResponseWriter, r *http.Request, code int, msg string) {
	if code == http.StatusNotFound {
		http.NotFound(w, r)
		return
	}
	http.Error(w, msg, code)
}
