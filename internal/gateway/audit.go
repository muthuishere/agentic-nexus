package gateway

import (
	"context"
	"time"
)

// Outcome classifies a gateway call for the audit + cost ledger.
type Outcome string

const (
	// OutcomeOK — an upstream call happened and returned a non-5xx status.
	OutcomeOK Outcome = "ok"
	// OutcomeDenied — policy refused the call; no upstream call was made.
	OutcomeDenied Outcome = "denied"
	// OutcomeCacheHit — served from the response cache; no upstream call.
	OutcomeCacheHit Outcome = "cache_hit"
	// OutcomeError — every candidate failed (5xx / timeout / misconfiguration).
	OutcomeError Outcome = "error"
)

// Machine-readable denial/error reasons. These are contract: clients switch on
// them and they are persisted in the audit row, so they never change casually.
const (
	ReasonModelMissing        = "model_missing"
	ReasonModelNotAllowed     = "model_not_allowed"
	ReasonBudgetExceeded      = "budget_exceeded"
	ReasonAgentNotPermitted   = "agent_not_permitted"
	ReasonNoPolicy            = "no_gateway_policy"
	ReasonBadRequest          = "bad_request"
	ReasonProviderKeyMissing  = "provider_key_missing"
	ReasonUpstreamUnavailable = "upstream_unavailable"
	ReasonUpstreamError       = "upstream_error"
)

// Usage is the token accounting parsed out of a provider response.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Total returns TotalTokens when the provider reported it, else prompt+completion.
func (u Usage) Total() int {
	if u.TotalTokens > 0 {
		return u.TotalTokens
	}
	return u.PromptTokens + u.CompletionTokens
}

// merge overlays non-zero fields of v onto u (used to accumulate streamed usage
// arriving across several SSE frames).
func (u Usage) merge(v Usage) Usage {
	if v.PromptTokens > 0 {
		u.PromptTokens = v.PromptTokens
	}
	if v.CompletionTokens > 0 {
		u.CompletionTokens = v.CompletionTokens
	}
	if v.TotalTokens > 0 {
		u.TotalTokens = v.TotalTokens
	}
	return u
}

// Attempt is one upstream try inside a fallback chain.
type Attempt struct {
	Model      string `json:"model"`
	Status     int    `json:"status"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// AuditRow is exactly one gateway call — including denials and cache hits.
//
// It never carries a provider credential: the only credential-shaped field is
// Token, the CALLER's platform token (the attribution key the spec requires).
type AuditRow struct {
	At      time.Time `json:"at"`
	Tenant  string    `json:"tenant"`
	Token   string    `json:"token"`
	Agent   string    `json:"agent,omitempty"`
	Node    string    `json:"node,omitempty"`
	Dialect string    `json:"dialect"`
	Path    string    `json:"path"`

	// RequestedModel is what the caller asked for; Model is what actually served
	// the call (they differ when a fallback candidate won).
	RequestedModel string `json:"requested_model"`
	Model          string `json:"model,omitempty"`

	Status  int     `json:"status"`
	Outcome Outcome `json:"outcome"`
	// Reason is a machine-readable code, "" on the happy path.
	Reason string `json:"reason,omitempty"`
	// BudgetSubject names which budget denied the call ("token" / "agent").
	BudgetSubject string `json:"budget_subject,omitempty"`

	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	CostUSD          float64 `json:"cost_usd"`

	CacheHit bool   `json:"cache_hit"`
	CacheKey string `json:"cache_key,omitempty"`
	Streamed bool   `json:"streamed"`

	Attempts   []Attempt `json:"attempts,omitempty"`
	DurationMS int64     `json:"duration_ms"`
}

// LedgerRow is the cost-ledger projection of a call: one row per LLM call,
// aggregatable by tenant, token, agent, model, or node (ADR 0002 / D9).
type LedgerRow struct {
	At               time.Time `json:"at"`
	Tenant           string    `json:"tenant"`
	Token            string    `json:"token"`
	Agent            string    `json:"agent,omitempty"`
	Node             string    `json:"node,omitempty"`
	Model            string    `json:"model,omitempty"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	CacheHit         bool      `json:"cache_hit"`
	Outcome          Outcome   `json:"outcome"`
}

// AuditWriter persists audit rows (internal/store: gateway_audit).
type AuditWriter interface {
	WriteAudit(ctx context.Context, row AuditRow) error
}

// LedgerWriter persists cost-ledger rows (internal/store: cost ledger).
type LedgerWriter interface {
	WriteCost(ctx context.Context, row LedgerRow) error
}

// ledger derives the cost-ledger row from an audit row.
func (row AuditRow) ledger() LedgerRow {
	return LedgerRow{
		At: row.At, Tenant: row.Tenant, Token: row.Token, Agent: row.Agent,
		Node: row.Node, Model: row.Model,
		PromptTokens: row.PromptTokens, CompletionTokens: row.CompletionTokens,
		CostUSD: row.CostUSD, CacheHit: row.CacheHit, Outcome: row.Outcome,
	}
}
