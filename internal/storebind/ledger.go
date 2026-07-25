package storebind

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/obs"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// Ledger implements obs.LedgerWriter over the durable cost ledger (design D9).
//
// Nothing here holds a credential: TokenID is the platform token IDENTIFIER the
// caller already resolved, never a token value.
type Ledger struct {
	Store *store.Store
}

var _ obs.LedgerWriter = (*Ledger)(nil)

// costDimensions is the closed map from the observability dimension to the
// store's allowlisted grouping column. A dimension outside it is rejected — never
// interpolated into SQL.
var costDimensions = map[obs.Dimension]store.CostDimension{
	obs.DimTenant: store.CostByTenant,
	obs.DimAgent:  store.CostByAgent,
	obs.DimModel:  store.CostByModel,
	obs.DimToken:  store.CostByToken,
	obs.DimNode:   store.CostByNode,
}

func (l *Ledger) AppendCost(_ context.Context, e obs.LedgerEntry) error {
	_, err := l.Store.AppendCost(store.CostEntry{
		EntryID: e.ID, Tenant: e.Tenant, TokenID: e.TokenID, Agent: e.Agent,
		Model: e.Model, Node: e.Node, RunID: e.RunID, Turn: e.Turn, Status: e.Status,
		LatencyMS: e.Latency, PromptTokens: e.PromptTokens,
		CompletionTokens: e.CompletionTokens, TotalTokens: e.TotalTokens,
		CostUSD: e.CostUSD, At: e.At,
	})
	return err
}

func (l *Ledger) ListCost(_ context.Context, q obs.CostQuery) ([]obs.LedgerEntry, error) {
	rows, err := l.Store.ListCost(costFilter(q))
	if err != nil {
		return nil, err
	}
	// The store reads newest-first; the contract's rows are chronological (the
	// order they were appended in), which is what the in-memory reference returns.
	out := make([]obs.LedgerEntry, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		out = append(out, obs.LedgerEntry{
			ID: r.EntryID, RunID: r.RunID, Tenant: r.Tenant, TokenID: r.TokenID,
			Agent: r.Agent, Model: r.Model, Node: r.Node, Turn: r.Turn,
			Status: r.Status, Latency: r.LatencyMS, At: r.At,
			PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens,
			TotalTokens: r.TotalTokens, CostUSD: r.CostUSD,
		})
	}
	return out, nil
}

func (l *Ledger) AggregateCost(_ context.Context, q obs.CostQuery) ([]obs.Aggregate, error) {
	dim, ok := costDimensions[q.Dimension]
	if !ok {
		return nil, fmt.Errorf("storebind: unknown cost dimension %q", q.Dimension)
	}
	groups, err := l.Store.CostByDimension(dim, costFilter(q))
	if err != nil {
		return nil, err
	}
	out := make([]obs.Aggregate, 0, len(groups))
	for _, g := range groups {
		out = append(out, obs.Aggregate{
			Dimension: q.Dimension, Key: g.Key, Calls: int64(g.Calls),
			PromptTokens: int64(g.PromptTokens), CompletionTokens: int64(g.CompletionTokens),
			TotalTokens: int64(g.TotalTokens), CostUSD: g.CostUSD,
		})
	}
	// The store orders aggregates by spend; the contract's order is by key, so a
	// caller can diff two groupings.
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// costFilter maps a cost query onto the store filter. The query window is
// half-open [From, To) while the store's Until bound is inclusive, so To is
// stepped back one nanosecond — the resolution timestamps are stored at.
func costFilter(q obs.CostQuery) store.CostFilter {
	f := store.CostFilter{
		RunID: q.RunID, Tenant: q.Tenant, Agent: q.Agent, Since: q.From,
	}
	if !q.To.IsZero() {
		f.Until = q.To.Add(-time.Nanosecond)
	}
	return f
}
