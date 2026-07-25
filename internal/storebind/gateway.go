package storebind

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/muthuishere/agentic-nexus/internal/gateway"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// SECURITY CONTRACT for this file — read before adding a field.
//
// The gateway hands these bindings the CALLER's platform token VALUE
// (gateway.AuditRow.Token, gateway.BudgetSubject.ID for a token subject) because
// that is the attribution key it authenticated with. A value is not a durable
// identifier: nothing below ever writes it. Every persisted subject/attribution
// key is tokenID(value) — a sha256 digest — which is stable, joinable across the
// audit trail and the budget counters, and useless to an attacker who reads the
// database. Provider credentials never reach this package at all: the gateway
// injects them from the process environment at call time.

// tokenID derives the durable, non-reversible identifier of a platform token.
// It is the ONLY way a token reaches a column in this package.
func tokenID(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ---- audit ----

// GatewayAudit implements gateway.AuditWriter over the gateway_audit partition:
// one row per call, including denials and cache hits (design D4).
type GatewayAudit struct {
	Store *store.Store
}

var _ gateway.AuditWriter = (*GatewayAudit)(nil)

func (g *GatewayAudit) WriteAudit(_ context.Context, row gateway.AuditRow) error {
	attempts := ""
	if len(row.Attempts) > 0 {
		raw, err := json.Marshal(row.Attempts)
		if err != nil {
			return fmt.Errorf("encode fallback attempts: %w", err)
		}
		attempts = string(raw)
	}
	_, err := g.Store.AppendGatewayAudit(store.GatewayAudit{
		Tenant: row.Tenant, TokenID: tokenID(row.Token), Agent: row.Agent, Node: row.Node,
		Dialect: row.Dialect, Path: row.Path, RequestedModel: row.RequestedModel,
		Model: row.Model, Outcome: string(row.Outcome), Reason: row.Reason,
		StatusCode: row.Status, Attempts: attempts, BudgetSubject: row.BudgetSubject,
		PromptTokens: row.PromptTokens, CompletionTokens: row.CompletionTokens,
		TotalTokens: row.TotalTokens, CostUSD: row.CostUSD, CacheHit: row.CacheHit,
		Streamed: row.Streamed, LatencyMS: row.DurationMS, At: row.At,
	})
	return err
}

// GatewayLedger implements gateway.LedgerWriter over the cost ledger: the
// per-call cost projection of an audit row (design D9), which gateway.New
// requires — a gateway that holds provider keys never runs unmetered.
type GatewayLedger struct {
	Store *store.Store
}

var _ gateway.LedgerWriter = (*GatewayLedger)(nil)

func (g *GatewayLedger) WriteCost(_ context.Context, row gateway.LedgerRow) error {
	// A gateway ledger row carries no provider-reported total, so the total is
	// derived here rather than stored as zero — an aggregate on total_tokens must
	// not silently read empty.
	_, err := g.Store.AppendCost(store.CostEntry{
		Tenant: row.Tenant, TokenID: tokenID(row.Token), Agent: row.Agent,
		Model: row.Model, Node: row.Node, Status: string(row.Outcome),
		PromptTokens: row.PromptTokens, CompletionTokens: row.CompletionTokens,
		TotalTokens: row.PromptTokens + row.CompletionTokens, CostUSD: row.CostUSD,
		CacheHit: row.CacheHit, At: row.At,
	})
	return err
}

// ---- budgets ----

// GatewayBudgets implements gateway.BudgetStore over the gateway_budget_usage
// partition. The gateway owns the window arithmetic and passes the window it
// computed, so a reset is a different key — never a sweeper, and never a forgiven
// charge.
type GatewayBudgets struct {
	Store *store.Store
}

var _ gateway.BudgetStore = (*GatewayBudgets)(nil)

// budgetScopes is the closed map from subject kind to the store's scope. A kind
// outside it is rejected rather than persisted as a new, unaudited dimension.
var budgetScopes = map[gateway.SubjectKind]string{
	gateway.SubjectToken: store.BudgetScopeToken,
	gateway.SubjectAgent: store.BudgetScopeAgent,
}

// subjectKey turns a budget subject into (scope, identifier). An agent subject is
// its NAME — readable in the ops view; a token subject is the DIGEST of the token
// the caller presented, never the token itself.
func subjectKey(subj gateway.BudgetSubject) (string, string, error) {
	scope, ok := budgetScopes[subj.Kind]
	if !ok {
		return "", "", fmt.Errorf("storebind: unknown budget subject kind %q", subj.Kind)
	}
	if subj.Kind == gateway.SubjectToken {
		return scope, tokenID(subj.ID), nil
	}
	return scope, subj.ID, nil
}

func (g *GatewayBudgets) Usage(_ context.Context, subj gateway.BudgetSubject, windowStart time.Time) (gateway.BudgetUsage, error) {
	scope, subject, err := subjectKey(subj)
	if err != nil {
		return gateway.BudgetUsage{}, err
	}
	u, ok, err := g.Store.GatewayBudgetUsage(scope, subj.Tenant, subject, windowStart)
	if err != nil || !ok {
		// An uncharged window is the zero usage, exactly as the in-memory store
		// reports it — a first call is not an error.
		return gateway.BudgetUsage{}, err
	}
	return gateway.BudgetUsage{Requests: u.Requests, Tokens: u.Tokens, CostUSD: u.CostUSD}, nil
}

func (g *GatewayBudgets) Charge(_ context.Context, subj gateway.BudgetSubject, windowStart time.Time, delta gateway.BudgetUsage) error {
	scope, subject, err := subjectKey(subj)
	if err != nil {
		return err
	}
	return g.Store.ChargeGatewayBudget(scope, subj.Tenant, subject, windowStart,
		store.GatewayUsage{Requests: delta.Requests, Tokens: delta.Tokens, CostUSD: delta.CostUSD})
}

// ---- response cache ----

// GatewayCache implements gateway.ResponseCache over the llm_cache partition.
// Expiry is enforced on the READ against the caller's clock, so a missed sweep can
// never serve stale data.
type GatewayCache struct {
	Store *store.Store
}

var _ gateway.ResponseCache = (*GatewayCache)(nil)

func (g *GatewayCache) Get(_ context.Context, key string, now time.Time) (gateway.CachedResponse, bool, error) {
	e, ok, err := g.Store.GetLLMCacheAt(key, now)
	if err != nil || !ok {
		return gateway.CachedResponse{}, false, err
	}
	return gateway.CachedResponse{
		Model: e.Model, Status: e.Status, ContentType: e.ContentType,
		Body: []byte(e.Response), PromptTokens: e.PromptTokens,
		CompletionTokens: e.CompletionTokens, TotalTokens: e.TotalTokens,
		StoredAt: e.CreatedAt, ExpiresAt: e.ExpiresAt,
	}, true, nil
}

func (g *GatewayCache) Put(_ context.Context, key string, entry gateway.CachedResponse) error {
	// The cache column is TEXT in both dialects (one schema, two drivers), so a
	// non-UTF-8 body is refused rather than silently mangled on the way in. Only
	// JSON provider responses are cacheable, so this is a guard, not a limitation.
	if !utf8.Valid(entry.Body) {
		return fmt.Errorf("storebind: refusing to cache a non-UTF-8 response body for key %s", key)
	}
	return g.Store.PutLLMCache(store.CacheEntry{
		Key: key, Model: entry.Model, Response: string(entry.Body), Status: entry.Status,
		ContentType: entry.ContentType, PromptTokens: entry.PromptTokens,
		CompletionTokens: entry.CompletionTokens, TotalTokens: entry.TotalTokens,
		CreatedAt: entry.StoredAt, ExpiresAt: entry.ExpiresAt,
	})
}
