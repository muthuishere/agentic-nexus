package gateway

import (
	"context"
	"sync"
	"time"
)

// SubjectKind is the dimension a budget is charged against.
type SubjectKind string

const (
	SubjectToken SubjectKind = "token"
	SubjectAgent SubjectKind = "agent"
)

// BudgetSubject identifies one budgeted actor.
type BudgetSubject struct {
	Kind   SubjectKind
	Tenant string
	// ID is the token value for SubjectToken and the agent name for SubjectAgent.
	ID string
}

// BudgetLimit is a ceiling over a reset window. A zero Max* field means that
// dimension is unlimited. Window must be > 0.
type BudgetLimit struct {
	MaxRequests int
	MaxTokens   int
	MaxCostUSD  float64
	Window      time.Duration
}

// windowStart truncates now to the limit's reset window. The gateway — not the
// store — owns this arithmetic, so the store only ever sees a counter keyed by
// (subject, window_start): reset semantics are a new row, never a sweeper.
func (l BudgetLimit) windowStart(now time.Time) time.Time {
	if l.Window <= 0 {
		return time.Time{}
	}
	return now.UTC().Truncate(l.Window)
}

// BudgetUsage is what has been charged to a subject inside one window.
type BudgetUsage struct {
	Requests int
	Tokens   int
	CostUSD  float64
}

// exceeds reports whether usage already meets or passes any set ceiling.
func (l BudgetLimit) exceeds(u BudgetUsage) bool {
	if l.MaxRequests > 0 && u.Requests >= l.MaxRequests {
		return true
	}
	if l.MaxTokens > 0 && u.Tokens >= l.MaxTokens {
		return true
	}
	if l.MaxCostUSD > 0 && u.CostUSD >= l.MaxCostUSD {
		return true
	}
	return false
}

// BudgetStore holds per-subject, per-window counters.
//
// internal/store implements this over the budgets table with PK
// (kind, tenant, id, window_start). Charge must be atomic (UPSERT ... SET
// requests = requests + ?) — the gateway calls it concurrently.
type BudgetStore interface {
	// Usage returns the counters charged to subj in the window beginning at
	// windowStart (zero value when nothing has been charged yet).
	Usage(ctx context.Context, subj BudgetSubject, windowStart time.Time) (BudgetUsage, error)
	// Charge adds delta to subj's counters for that window.
	Charge(ctx context.Context, subj BudgetSubject, windowStart time.Time, delta BudgetUsage) error
}

// MemoryBudgets is an in-memory BudgetStore (dev mode + tests).
type MemoryBudgets struct {
	mu sync.Mutex
	by map[budgetKey]BudgetUsage
}

type budgetKey struct {
	kind        SubjectKind
	tenant      string
	id          string
	windowStart int64
}

func NewMemoryBudgets() *MemoryBudgets {
	return &MemoryBudgets{by: make(map[budgetKey]BudgetUsage)}
}

func key(subj BudgetSubject, windowStart time.Time) budgetKey {
	return budgetKey{kind: subj.Kind, tenant: subj.Tenant, id: subj.ID, windowStart: windowStart.UnixNano()}
}

func (m *MemoryBudgets) Usage(_ context.Context, subj BudgetSubject, windowStart time.Time) (BudgetUsage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.by[key(subj, windowStart)], nil
}

func (m *MemoryBudgets) Charge(_ context.Context, subj BudgetSubject, windowStart time.Time, delta BudgetUsage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := key(subj, windowStart)
	cur := m.by[k]
	cur.Requests += delta.Requests
	cur.Tokens += delta.Tokens
	cur.CostUSD += delta.CostUSD
	m.by[k] = cur
	return nil
}
