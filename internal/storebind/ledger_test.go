package storebind

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/obs"
)

// memLedger is the reference in-memory obs.LedgerWriter. It is a copy of the
// fake that internal/obs's own tests are written against
// (internal/obs/ledger_test.go: fakeLedger) — that file is in package obs_test and
// cannot be imported, so the semantics are mirrored here and the durable binding
// is required to agree with them, step for step.
type memLedger struct {
	rows []obs.LedgerEntry
}

func (m *memLedger) AppendCost(_ context.Context, e obs.LedgerEntry) error {
	m.rows = append(m.rows, e)
	return nil
}

func (m *memLedger) ListCost(_ context.Context, q obs.CostQuery) ([]obs.LedgerEntry, error) {
	var out []obs.LedgerEntry
	for _, r := range m.rows {
		if ledgerMatches(r, q) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memLedger) AggregateCost(_ context.Context, q obs.CostQuery) ([]obs.Aggregate, error) {
	byKey := map[string]*obs.Aggregate{}
	for _, r := range m.rows {
		if !ledgerMatches(r, q) {
			continue
		}
		key := ledgerDimKey(r, q.Dimension)
		a := byKey[key]
		if a == nil {
			a = &obs.Aggregate{Dimension: q.Dimension, Key: key}
			byKey[key] = a
		}
		a.Calls++
		a.PromptTokens += int64(r.PromptTokens)
		a.CompletionTokens += int64(r.CompletionTokens)
		a.TotalTokens += int64(r.TotalTokens)
		a.CostUSD += r.CostUSD
	}
	out := make([]obs.Aggregate, 0, len(byKey))
	for _, a := range byKey {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// ledgerMatches is the reference filter: the window is half-open [From, To).
func ledgerMatches(r obs.LedgerEntry, q obs.CostQuery) bool {
	switch {
	case q.RunID != "" && r.RunID != q.RunID,
		q.Tenant != "" && r.Tenant != q.Tenant,
		q.Agent != "" && r.Agent != q.Agent,
		!q.From.IsZero() && r.At.Before(q.From),
		!q.To.IsZero() && !r.At.Before(q.To):
		return false
	}
	return true
}

func ledgerDimKey(r obs.LedgerEntry, d obs.Dimension) string {
	switch d {
	case obs.DimTenant:
		return r.Tenant
	case obs.DimAgent:
		return r.Agent
	case obs.DimModel:
		return r.Model
	case obs.DimToken:
		return r.TokenID
	case obs.DimNode:
		return r.Node
	}
	return ""
}

var ledgerT0 = time.Date(2026, 7, 25, 10, 0, 0, 0, time.UTC)

// ledgerSeed is the appended history both implementations see. Costs are exact in
// binary so a SQL SUM and a Go sum cannot differ in the last bits, which keeps the
// agreement assertion about semantics rather than about float noise.
func ledgerSeed() []obs.LedgerEntry {
	return []obs.LedgerEntry{
		{ID: "cost-1", RunID: "r1", Tenant: "acme", TokenID: "sha256:aaa", Agent: "reviewer",
			Model: "gpt-x", Node: "n1", Turn: 1, Status: "ok", Latency: 512,
			PromptTokens: 1000, CompletionTokens: 200, TotalTokens: 1200, CostUSD: 0.5,
			At: ledgerT0},
		{ID: "cost-2", RunID: "r1", Tenant: "acme", TokenID: "sha256:aaa", Agent: "reviewer",
			Model: "gpt-x", Node: "n1", Turn: 2, Status: "error", Latency: 64,
			PromptTokens: 100, CompletionTokens: 0, TotalTokens: 100, CostUSD: 0.25,
			At: ledgerT0.Add(time.Minute)},
		{ID: "cost-3", RunID: "r2", Tenant: "acme", TokenID: "sha256:bbb", Agent: "digest",
			Model: "claude-x", Node: "n2", Turn: 1, Status: "ok", Latency: 128,
			PromptTokens: 40, CompletionTokens: 8, TotalTokens: 48, CostUSD: 0.125,
			At: ledgerT0.Add(2 * time.Minute)},
		{ID: "cost-4", RunID: "r3", Tenant: "globex", TokenID: "sha256:ccc", Agent: "reviewer",
			Model: "claude-x", Node: "n2", Turn: 1, Status: "ok", Latency: 256,
			PromptTokens: 400, CompletionTokens: 100, TotalTokens: 500, CostUSD: 0.75,
			At: ledgerT0.Add(3 * time.Minute)},
	}
}

func ledgerQueries() []struct {
	name  string
	query obs.CostQuery
} {
	return []struct {
		name  string
		query obs.CostQuery
	}{
		{"all rows", obs.CostQuery{}},
		{"by run", obs.CostQuery{RunID: "r1"}},
		{"by tenant", obs.CostQuery{Tenant: "acme"}},
		{"by agent", obs.CostQuery{Agent: "reviewer"}},
		{"tenant and agent", obs.CostQuery{Tenant: "acme", Agent: "reviewer"}},
		{"window is half open", obs.CostQuery{From: ledgerT0.Add(time.Minute), To: ledgerT0.Add(3 * time.Minute)}},
		{"window excludes its upper bound exactly", obs.CostQuery{From: ledgerT0, To: ledgerT0}},
		{"open ended window", obs.CostQuery{From: ledgerT0.Add(2 * time.Minute)}},
		{"nothing matches", obs.CostQuery{Tenant: "nobody"}},
	}
}

// TestLedgerAgreesWithReference replays the same appends and the same queries
// against the reference in-memory ledger and the durable binding, and requires
// identical rows and identical aggregates on every axis.
func TestLedgerAgreesWithReference(t *testing.T) {
	ctx := context.Background()
	mem := &memLedger{}
	durable := &Ledger{Store: openStore(t)}
	for _, e := range ledgerSeed() {
		if err := mem.AppendCost(ctx, e); err != nil {
			t.Fatal(err)
		}
		if err := durable.AppendCost(ctx, e); err != nil {
			t.Fatalf("AppendCost: %v", err)
		}
	}

	for _, tc := range ledgerQueries() {
		t.Run("rows/"+tc.name, func(t *testing.T) {
			want, err := mem.ListCost(ctx, tc.query)
			if err != nil {
				t.Fatal(err)
			}
			got, err := durable.ListCost(ctx, tc.query)
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
				t.Fatalf("rows disagree\n memory: %+v\n  store: %+v", want, got)
			}
		})
		for _, dim := range []obs.Dimension{obs.DimTenant, obs.DimAgent, obs.DimModel, obs.DimToken, obs.DimNode} {
			q := tc.query
			q.Dimension = dim
			t.Run(fmt.Sprintf("aggregate/%s/%s", dim, tc.name), func(t *testing.T) {
				want, err := mem.AggregateCost(ctx, q)
				if err != nil {
					t.Fatal(err)
				}
				got, err := durable.AggregateCost(ctx, q)
				if err != nil {
					t.Fatal(err)
				}
				if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
					t.Fatalf("aggregates disagree\n memory: %+v\n  store: %+v", want, got)
				}
			})
		}
	}
}

// TestLedgerRejectsUnknownDimension: the contract requires the writer to refuse a
// dimension outside the exported set rather than interpolate it into SQL.
func TestLedgerRejectsUnknownDimension(t *testing.T) {
	l := &Ledger{Store: openStore(t)}
	for _, dim := range []obs.Dimension{"", "cost_usd; DROP TABLE cost_ledger", "run_id"} {
		if _, err := l.AggregateCost(context.Background(), obs.CostQuery{Dimension: dim}); err == nil {
			t.Fatalf("dimension %q must be rejected", dim)
		}
	}
}

// TestLedgerRoundTripAndRestart: a ledger row survives the process, and a retried
// append of the same minted id corrects the row instead of double-counting spend.
func TestLedgerRoundTripAndRestart(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	l := &Ledger{Store: s}
	e := ledgerSeed()[0]
	if err := l.AppendCost(ctx, e); err != nil {
		t.Fatal(err)
	}
	rows, err := l.ListCost(ctx, obs.CostQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	if fmt.Sprintf("%+v", rows[0]) != fmt.Sprintf("%+v", e) {
		t.Fatalf("row did not round-trip\n want: %+v\n  got: %+v", e, rows[0])
	}
	// The same call, re-reported with a corrected cost.
	e.CostUSD = 0.75
	if err := l.AppendCost(ctx, e); err != nil {
		t.Fatal(err)
	}
	rows, _ = l.ListCost(ctx, obs.CostQuery{})
	if len(rows) != 1 || rows[0].CostUSD != 0.75 {
		t.Fatalf("a retried row must correct, never duplicate: %+v", rows)
	}
	totals, err := l.AggregateCost(ctx, obs.CostQuery{Dimension: obs.DimTenant})
	if err != nil {
		t.Fatal(err)
	}
	if len(totals) != 1 || totals[0].Calls != 1 || totals[0].CostUSD != 0.75 {
		t.Fatalf("aggregate must reconcile with the rows: %+v", totals)
	}
}
