package obs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"reflect"
	"time"
)

// Dimension names one grouping axis of the cost ledger.
type Dimension string

// The five axes the M2 ops view renders.
const (
	DimTenant Dimension = "tenant"
	DimAgent  Dimension = "agent"
	DimModel  Dimension = "model"
	DimToken  Dimension = "token"
	DimNode   Dimension = "node"
)

// dimensions is the closed set of legal grouping axes. A query outside it is an
// error, never a silent full-table group.
var dimensions = map[Dimension]bool{
	DimTenant: true, DimAgent: true, DimModel: true, DimToken: true, DimNode: true,
}

// LedgerEntry is one row per LLM call — the atom every cost and token number in
// the platform is derived from.
//
// TokenID is an opaque identifier for the API token that authorised the call
// (a database id or a hash prefix). It is NEVER the token value: no field on
// this struct may hold a credential.
type LedgerEntry struct {
	ID      string    `json:"id"`
	RunID   string    `json:"run_id"`
	Tenant  string    `json:"tenant"`
	TokenID string    `json:"token_id"`
	Agent   string    `json:"agent"`
	Model   string    `json:"model"`
	Node    string    `json:"node"`
	Turn    int       `json:"turn"`
	Status  string    `json:"status"`
	Latency int64     `json:"latency_ms"`
	At      time.Time `json:"at"`

	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

// CostQuery selects and groups ledger rows. Dimension is required for
// aggregates and ignored for row listings; the rest are optional filters, and
// the window is half-open [From, To).
type CostQuery struct {
	Dimension Dimension
	RunID     string
	Tenant    string
	Agent     string
	From      time.Time
	To        time.Time
}

// Aggregate is one grouped total.
type Aggregate struct {
	Dimension        Dimension `json:"dimension"`
	Key              string    `json:"key"`
	Calls            int64     `json:"calls"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	TotalTokens      int64     `json:"total_tokens"`
	CostUSD          float64   `json:"cost_usd"`
}

// LedgerWriter is the persistence seam this package needs — implemented by
// internal/store's cost-ledger partition and by a fake in tests. Kept
// deliberately narrow: append one row, list rows, group rows.
type LedgerWriter interface {
	// AppendCost persists one fully-populated ledger row.
	AppendCost(ctx context.Context, e LedgerEntry) error
	// ListCost returns the matching rows (Dimension ignored).
	ListCost(ctx context.Context, q CostQuery) ([]LedgerEntry, error)
	// AggregateCost groups the matching rows by q.Dimension. Implementations
	// MUST reject a dimension outside the exported Dim* set rather than
	// interpolating it into SQL.
	AggregateCost(ctx context.Context, q CostQuery) ([]Aggregate, error)
}

// ModelPrice is a model's price per million tokens, split by direction.
type ModelPrice struct {
	PromptUSDPerMTok     float64
	CompletionUSDPerMTok float64
}

// Pricing maps model name → price. The key "*" is the fallback for any model
// not listed; an unpriced model costs 0 (the row is still written, so tokens
// are never lost just because a price is missing).
type Pricing map[string]ModelPrice

// Cost prices one call deterministically.
func (p Pricing) Cost(model string, prompt, completion int) float64 {
	price, ok := p[model]
	if !ok {
		if price, ok = p["*"]; !ok {
			return 0
		}
	}
	return float64(prompt)/1e6*price.PromptUSDPerMTok +
		float64(completion)/1e6*price.CompletionUSDPerMTok
}

// Ledger writes cost rows and answers the aggregate questions. A nil Writer
// makes every method a successful no-op, so accounting is optional wiring
// rather than a branch at every call site.
type Ledger struct {
	Writer  LedgerWriter
	Pricing Pricing
	// Node labels rows that do not carry their own node (this process).
	Node string
	// Now is the injectable clock (nil ⇒ time.Now().UTC()).
	Now func() time.Time
}

// Record completes and persists one ledger row: mints an id, stamps the clock
// and node, derives TotalTokens, and prices the call when CostUSD is unset.
func (l *Ledger) Record(ctx context.Context, e LedgerEntry) error {
	if l == nil || l.Writer == nil {
		return nil
	}
	if e.ID == "" {
		e.ID = newLedgerID()
	}
	if e.At.IsZero() {
		e.At = l.now()
	}
	if e.Node == "" {
		e.Node = l.Node
	}
	if e.TotalTokens == 0 {
		e.TotalTokens = e.PromptTokens + e.CompletionTokens
	}
	if e.CostUSD == 0 {
		e.CostUSD = l.Pricing.Cost(e.Model, e.PromptTokens, e.CompletionTokens)
	}
	return l.Writer.AppendCost(ctx, e)
}

// RecordCall writes the row for one completed LLM call, labelled from the
// turn's identity. Called by Bridge.AfterLLM.
func (l *Ledger) RecordCall(ctx context.Context, info TurnInfo, ev LLMEnd, prompt, completion int) error {
	status := "ok"
	if ev.Err != nil {
		status = "error"
	}
	model := ev.Model
	if model == "" {
		model = info.Model
	}
	return l.Record(ctx, LedgerEntry{
		RunID: info.RunID, Tenant: info.Tenant, TokenID: info.TokenID,
		Agent: info.Agent, Node: info.Node, Model: model, Turn: ev.Turn,
		Status: status, PromptTokens: prompt, CompletionTokens: completion,
	})
}

// By groups ledger rows along one dimension.
func (l *Ledger) By(ctx context.Context, q CostQuery) ([]Aggregate, error) {
	if !dimensions[q.Dimension] {
		return nil, fmt.Errorf("obs: unknown cost dimension %q", q.Dimension)
	}
	if l == nil || l.Writer == nil {
		return nil, nil
	}
	return l.Writer.AggregateCost(ctx, q)
}

// Rows returns the matching per-call rows (what an aggregate must reconcile
// with).
func (l *Ledger) Rows(ctx context.Context, q CostQuery) ([]LedgerEntry, error) {
	if l == nil || l.Writer == nil {
		return nil, nil
	}
	return l.Writer.ListCost(ctx, q)
}

func (l *Ledger) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now().UTC()
}

// newLedgerID mints a ledger row id.
func newLedgerID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("cost-%d", time.Now().UnixNano())
	}
	return "cost-" + hex.EncodeToString(b)
}

// LedgerEntryFields lists the row's field names — used by the guard test that
// asserts no field could ever hold a credential value.
func LedgerEntryFields() []string {
	t := reflect.TypeOf(LedgerEntry{})
	out := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		out = append(out, t.Field(i).Name)
	}
	return out
}
