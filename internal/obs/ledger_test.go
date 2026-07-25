package obs_test

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/muthuishere/agentic-nexus/internal/obs"
)

// fakeLedger is an in-memory LedgerWriter standing in for internal/store
// (which another agent owns). It implements the same aggregate semantics the
// real store must: group by one dimension, filtered by run/tenant/agent/window.
type fakeLedger struct {
	mu   sync.Mutex
	rows []obs.LedgerEntry
	err  error
}

func (f *fakeLedger) AppendCost(_ context.Context, e obs.LedgerEntry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.rows = append(f.rows, e)
	return nil
}

func (f *fakeLedger) ListCost(_ context.Context, q obs.CostQuery) ([]obs.LedgerEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []obs.LedgerEntry
	for _, r := range f.rows {
		if matches(r, q) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeLedger) AggregateCost(_ context.Context, q obs.CostQuery) ([]obs.Aggregate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	byKey := map[string]*obs.Aggregate{}
	for _, r := range f.rows {
		if !matches(r, q) {
			continue
		}
		key := dimKey(r, q.Dimension)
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

func matches(r obs.LedgerEntry, q obs.CostQuery) bool {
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

func dimKey(r obs.LedgerEntry, d obs.Dimension) string {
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

func TestLedgerCostAndDefaults(t *testing.T) {
	tests := []struct {
		name     string
		pricing  obs.Pricing
		entry    obs.LedgerEntry
		wantCost float64
	}{
		{
			name:     "priced model",
			pricing:  obs.Pricing{"gpt-x": {PromptUSDPerMTok: 3, CompletionUSDPerMTok: 15}},
			entry:    obs.LedgerEntry{Model: "gpt-x", PromptTokens: 1_000_000, CompletionTokens: 200_000},
			wantCost: 3 + 3,
		},
		{
			name:     "unpriced model costs zero, row still written",
			pricing:  obs.Pricing{},
			entry:    obs.LedgerEntry{Model: "mystery", PromptTokens: 10, CompletionTokens: 5},
			wantCost: 0,
		},
		{
			name:     "explicit cost is never recomputed",
			pricing:  obs.Pricing{"gpt-x": {PromptUSDPerMTok: 3, CompletionUSDPerMTok: 15}},
			entry:    obs.LedgerEntry{Model: "gpt-x", PromptTokens: 1_000_000, CostUSD: 0.42},
			wantCost: 0.42,
		},
		{
			name:     "default pricing applies to any model",
			pricing:  obs.Pricing{"*": {PromptUSDPerMTok: 1, CompletionUSDPerMTok: 2}},
			entry:    obs.LedgerEntry{Model: "whatever", PromptTokens: 1_000_000, CompletionTokens: 1_000_000},
			wantCost: 3,
		},
	}
	at := time.Date(2026, 7, 25, 10, 0, 0, 0, time.UTC)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &fakeLedger{}
			l := &obs.Ledger{Writer: w, Pricing: tc.pricing, Node: "node-1", Now: func() time.Time { return at }}
			if err := l.Record(context.Background(), tc.entry); err != nil {
				t.Fatalf("Record: %v", err)
			}
			if len(w.rows) != 1 {
				t.Fatalf("rows = %d, want 1", len(w.rows))
			}
			got := w.rows[0]
			if got.CostUSD != tc.wantCost {
				t.Errorf("CostUSD = %v, want %v", got.CostUSD, tc.wantCost)
			}
			if got.TotalTokens != tc.entry.PromptTokens+tc.entry.CompletionTokens {
				t.Errorf("TotalTokens = %d", got.TotalTokens)
			}
			if got.Node != "node-1" {
				t.Errorf("Node = %q, want the ledger's node default", got.Node)
			}
			if !got.At.Equal(at) {
				t.Errorf("At = %v, want the injected clock", got.At)
			}
			if got.ID == "" {
				t.Error("ID was not minted")
			}
		})
	}
}

func TestLedgerAggregatesByEveryDimension(t *testing.T) {
	w := &fakeLedger{}
	l := &obs.Ledger{
		Writer:  w,
		Pricing: obs.Pricing{"gpt-x": {PromptUSDPerMTok: 1, CompletionUSDPerMTok: 1}},
		Node:    "node-1",
	}
	ctx := context.Background()
	rows := []obs.LedgerEntry{
		{RunID: "r1", Tenant: "acme", Agent: "alpha", Model: "gpt-x", TokenID: "tok-a", PromptTokens: 1_000_000, CompletionTokens: 0},
		{RunID: "r1", Tenant: "acme", Agent: "alpha", Model: "gpt-x", TokenID: "tok-a", PromptTokens: 2_000_000, CompletionTokens: 0},
		{RunID: "r2", Tenant: "acme", Agent: "beta", Model: "gpt-x", TokenID: "tok-b", PromptTokens: 4_000_000, CompletionTokens: 0, Node: "node-2"},
	}
	for _, r := range rows {
		if err := l.Record(ctx, r); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	tests := []struct {
		dim  obs.Dimension
		want map[string]float64 // key → cost
	}{
		{obs.DimTenant, map[string]float64{"acme": 7}},
		{obs.DimAgent, map[string]float64{"alpha": 3, "beta": 4}},
		{obs.DimModel, map[string]float64{"gpt-x": 7}},
		{obs.DimToken, map[string]float64{"tok-a": 3, "tok-b": 4}},
		{obs.DimNode, map[string]float64{"node-1": 3, "node-2": 4}},
	}
	for _, tc := range tests {
		t.Run(string(tc.dim), func(t *testing.T) {
			aggs, err := l.By(ctx, obs.CostQuery{Dimension: tc.dim})
			if err != nil {
				t.Fatalf("By: %v", err)
			}
			if len(aggs) != len(tc.want) {
				t.Fatalf("groups = %d, want %d (%v)", len(aggs), len(tc.want), aggs)
			}
			for _, a := range aggs {
				want, ok := tc.want[a.Key]
				if !ok {
					t.Fatalf("unexpected group %q", a.Key)
				}
				if a.CostUSD != want {
					t.Errorf("%s=%s cost = %v, want %v", tc.dim, a.Key, a.CostUSD, want)
				}
				if a.TotalTokens != int64(want*1_000_000) {
					t.Errorf("%s=%s tokens = %d", tc.dim, a.Key, a.TotalTokens)
				}
			}
		})
	}

	// Aggregates reconcile with the per-run rows.
	perRun, err := l.Rows(ctx, obs.CostQuery{RunID: "r1"})
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	var sum int64
	for _, r := range perRun {
		sum += int64(r.TotalTokens)
	}
	byAgent, err := l.By(ctx, obs.CostQuery{Dimension: obs.DimAgent, Agent: "alpha"})
	if err != nil {
		t.Fatalf("By: %v", err)
	}
	if len(byAgent) != 1 || byAgent[0].TotalTokens != sum {
		t.Errorf("aggregate %v does not reconcile with per-run rows (%d)", byAgent, sum)
	}
	if byAgent[0].Calls != int64(len(perRun)) {
		t.Errorf("Calls = %d, want %d", byAgent[0].Calls, len(perRun))
	}
}

func TestLedgerRejectsUnknownDimension(t *testing.T) {
	l := &obs.Ledger{Writer: &fakeLedger{}}
	if _, err := l.By(context.Background(), obs.CostQuery{Dimension: obs.Dimension("secret")}); err == nil {
		t.Fatal("want an error for an unknown dimension")
	}
}

func TestLedgerNilWriterIsNoop(t *testing.T) {
	l := &obs.Ledger{}
	if err := l.Record(context.Background(), obs.LedgerEntry{Model: "m"}); err != nil {
		t.Fatalf("Record with no writer: %v", err)
	}
	if _, err := l.By(context.Background(), obs.CostQuery{Dimension: obs.DimAgent}); err != nil {
		t.Fatalf("By with no writer: %v", err)
	}
}

// TestBridgeWritesLedgerRowPerLLMCall proves the "every LLM call writes a row"
// requirement through the bridge, with the turn's identity carried on ctx.
func TestBridgeWritesLedgerRowPerLLMCall(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	w := &fakeLedger{}
	b := obs.NewBridge(tp)
	b.Ledger = &obs.Ledger{
		Writer:  w,
		Pricing: obs.Pricing{"gpt-x": {PromptUSDPerMTok: 1, CompletionUSDPerMTok: 1}},
		Node:    "node-1",
	}

	ctx, turn := b.StartTurn(context.Background(), obs.TurnInfo{
		Agent: "alpha", RunID: "r1", Tenant: "acme", TokenID: "tok-a",
	})
	for i := 1; i <= 2; i++ {
		b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: i})
		b.AfterLLM(ctx, obs.LLMEnd{Model: "gpt-x", Turn: i, Response: openaiUsage(1_000_000, 0)})
	}
	turn.End(obs.TurnOutcome{Turns: 2, Tokens: 2_000_000, Status: "succeeded"})

	if len(w.rows) != 2 {
		t.Fatalf("ledger rows = %d, want 2", len(w.rows))
	}
	for _, r := range w.rows {
		if r.Agent != "alpha" || r.RunID != "r1" || r.Tenant != "acme" || r.TokenID != "tok-a" || r.Node != "node-1" {
			t.Errorf("row not labelled from the turn: %+v", r)
		}
		if r.Model != "gpt-x" || r.PromptTokens != 1_000_000 || r.CostUSD != 1 {
			t.Errorf("row numbers wrong: %+v", r)
		}
	}
	aggs, err := b.Ledger.By(context.Background(), obs.CostQuery{Dimension: obs.DimAgent})
	if err != nil {
		t.Fatalf("By: %v", err)
	}
	if len(aggs) != 1 || aggs[0].CostUSD != 2 || aggs[0].Calls != 2 {
		t.Errorf("aggregate = %+v", aggs)
	}
}

// TestLedgerEntryCarriesNoSecret is a guard: the entry shape has no field that
// could hold a credential value, only an opaque token identifier.
func TestLedgerEntryCarriesNoSecret(t *testing.T) {
	for _, banned := range []string{"apikey", "api_key", "secret", "password", "authorization", "bearer"} {
		for _, f := range obs.LedgerEntryFields() {
			if strings.Contains(strings.ToLower(f), banned) {
				t.Errorf("LedgerEntry field %q looks like a credential holder", f)
			}
		}
	}
}
