package store

import (
	"testing"
	"time"
)

func costCases() []storeCase {
	return []storeCase{
		{"cost ledger row per call", caseCostLedgerRowPerCall},
		{"cost aggregates by every dimension", caseCostAggregatesByDimension},
		{"cost aggregate filters", caseCostAggregateFilters},
		{"cost aggregates reconcile with rows", caseCostReconciles},
		{"cost dimension is validated", caseCostDimensionValidated},
		{"cost row round-trips call metadata", caseCostRowMetadata},
		{"cost entry id is idempotent", caseCostEntryIDIdempotent},
	}
}

func costSeed() []CostEntry {
	t0 := time.Date(2026, 7, 24, 15, 0, 0, 0, time.UTC)
	return []CostEntry{
		{Tenant: "acme", TokenID: "tok-a", Agent: "reviewer", Model: "gpt-x", Node: "n1", RunID: "r1",
			PromptTokens: 1000, CompletionTokens: 200, CostUSD: 0.5, At: t0},
		{Tenant: "acme", TokenID: "tok-a", Agent: "digest", Model: "gpt-x", Node: "n1", RunID: "r2",
			PromptTokens: 100, CompletionTokens: 50, CostUSD: 0.25, At: t0.Add(time.Minute)},
		{Tenant: "globex", TokenID: "tok-b", Agent: "reviewer", Model: "claude-x", Node: "n2", RunID: "r3",
			PromptTokens: 400, CompletionTokens: 100, CostUSD: 1.0, At: t0.Add(2 * time.Minute)},
		{Tenant: "globex", TokenID: "tok-b", Agent: "reviewer", Model: "claude-x", Node: "n2", RunID: "r4",
			PromptTokens: 400, CompletionTokens: 100, CostUSD: 0, CacheHit: true, At: t0.Add(3 * time.Minute)},
	}
}

func caseCostLedgerRowPerCall(t *testing.T, f *fixture) {
	s := f.open(t)
	seed := costSeed()
	for i, e := range seed {
		id, err := s.AppendCost(e)
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		if id == 0 {
			t.Fatalf("append %d: no id", i)
		}
	}
	got, err := s.ListCost(CostFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(seed) {
		t.Fatalf("want %d ledger rows, got %d", len(seed), len(got))
	}
	// Newest first; the cache hit is a real row with zero cost.
	if !got[0].CacheHit || got[0].CostUSD != 0 || got[0].RunID != "r4" {
		t.Fatalf("cache-hit row: %+v", got[0])
	}
	last := got[len(got)-1]
	if last.Tenant != "acme" || last.TokenID != "tok-a" || last.Agent != "reviewer" ||
		last.Model != "gpt-x" || last.Node != "n1" || last.PromptTokens != 1000 ||
		last.CompletionTokens != 200 || last.CostUSD != 0.5 {
		t.Fatalf("first call row: %+v", last)
	}
	if !last.At.Equal(seed[0].At) {
		t.Fatalf("timestamp: %v", last.At)
	}
}

func caseCostAggregatesByDimension(t *testing.T, f *fixture) {
	s := f.open(t)
	for _, e := range costSeed() {
		if _, err := s.AppendCost(e); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		dim  CostDimension
		want map[string]CostTotal
	}{
		{CostByTenant, map[string]CostTotal{
			"acme":   {Calls: 2, PromptTokens: 1100, CompletionTokens: 250, CostUSD: 0.75},
			"globex": {Calls: 2, PromptTokens: 800, CompletionTokens: 200, CostUSD: 1.0},
		}},
		{CostByToken, map[string]CostTotal{
			"tok-a": {Calls: 2, PromptTokens: 1100, CompletionTokens: 250, CostUSD: 0.75},
			"tok-b": {Calls: 2, PromptTokens: 800, CompletionTokens: 200, CostUSD: 1.0},
		}},
		{CostByAgent, map[string]CostTotal{
			"reviewer": {Calls: 3, PromptTokens: 1800, CompletionTokens: 400, CostUSD: 1.5},
			"digest":   {Calls: 1, PromptTokens: 100, CompletionTokens: 50, CostUSD: 0.25},
		}},
		{CostByModel, map[string]CostTotal{
			"gpt-x":    {Calls: 2, PromptTokens: 1100, CompletionTokens: 250, CostUSD: 0.75},
			"claude-x": {Calls: 2, PromptTokens: 800, CompletionTokens: 200, CostUSD: 1.0},
		}},
		{CostByNode, map[string]CostTotal{
			"n1": {Calls: 2, PromptTokens: 1100, CompletionTokens: 250, CostUSD: 0.75},
			"n2": {Calls: 2, PromptTokens: 800, CompletionTokens: 200, CostUSD: 1.0},
		}},
	}
	for _, tc := range cases {
		t.Run(string(tc.dim), func(t *testing.T) {
			got, err := s.CostByDimension(tc.dim, CostFilter{})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d groups, want %d: %+v", len(got), len(tc.want), got)
			}
			for _, g := range got {
				want, ok := tc.want[g.Key]
				if !ok {
					t.Fatalf("unexpected group %q", g.Key)
				}
				if g.Calls != want.Calls || g.PromptTokens != want.PromptTokens ||
					g.CompletionTokens != want.CompletionTokens || g.CostUSD != want.CostUSD {
					t.Fatalf("group %q: got %+v want %+v", g.Key, g, want)
				}
			}
			// Ordered by spend, biggest first — the ops view reads it that way.
			for i := 1; i < len(got); i++ {
				if got[i-1].CostUSD < got[i].CostUSD {
					t.Fatalf("groups not ordered by cost: %+v", got)
				}
			}
		})
	}
}

func caseCostAggregateFilters(t *testing.T, f *fixture) {
	s := f.open(t)
	seed := costSeed()
	for _, e := range seed {
		if _, err := s.AppendCost(e); err != nil {
			t.Fatal(err)
		}
	}
	t0 := seed[0].At
	cases := []struct {
		name      string
		filter    CostFilter
		wantGroup int
		wantCost  float64
	}{
		{"unfiltered", CostFilter{}, 2, 1.75},
		{"one tenant", CostFilter{Tenant: "acme"}, 1, 0.75},
		{"one agent", CostFilter{Agent: "reviewer"}, 2, 1.5},
		{"one model", CostFilter{Model: "claude-x"}, 1, 1.0},
		{"one node", CostFilter{Node: "n1"}, 1, 0.75},
		{"one token", CostFilter{TokenID: "tok-a"}, 1, 0.75},
		{"since skips the earliest", CostFilter{Since: t0.Add(time.Minute)}, 2, 1.25},
		{"until skips the latest", CostFilter{Until: t0.Add(time.Minute)}, 1, 0.75},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.CostByDimension(CostByTenant, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tc.wantGroup {
				t.Fatalf("got %d groups, want %d: %+v", len(got), tc.wantGroup, got)
			}
			var total float64
			for _, g := range got {
				total += g.CostUSD
			}
			if total != tc.wantCost {
				t.Fatalf("total=%v want %v", total, tc.wantCost)
			}
			sum, err := s.CostTotal(tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if sum.CostUSD != tc.wantCost {
				t.Fatalf("CostTotal=%v want %v", sum.CostUSD, tc.wantCost)
			}
		})
	}
}

// caseCostReconciles is the observability requirement: aggregates must equal the
// rows they summarise.
func caseCostReconciles(t *testing.T, f *fixture) {
	s := f.open(t)
	for _, e := range costSeed() {
		if _, err := s.AppendCost(e); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListCost(CostFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var cost float64
	var prompt, completion int
	for _, r := range rows {
		cost += r.CostUSD
		prompt += r.PromptTokens
		completion += r.CompletionTokens
	}
	total, err := s.CostTotal(CostFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total.Calls != len(rows) || total.CostUSD != cost ||
		total.PromptTokens != prompt || total.CompletionTokens != completion {
		t.Fatalf("total %+v does not reconcile with %d rows (cost %v, prompt %d, completion %d)",
			total, len(rows), cost, prompt, completion)
	}
	for _, dim := range []CostDimension{CostByTenant, CostByToken, CostByAgent, CostByModel, CostByNode} {
		groups, err := s.CostByDimension(dim, CostFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var gc float64
		var calls int
		for _, g := range groups {
			gc += g.CostUSD
			calls += g.Calls
		}
		if gc != cost || calls != len(rows) {
			t.Fatalf("%s groups sum to (%v, %d), rows are (%v, %d)", dim, gc, calls, cost, len(rows))
		}
	}
}

func caseCostDimensionValidated(t *testing.T, f *fixture) {
	s := f.open(t)
	if _, err := s.CostByDimension(CostDimension("cost_usd; DROP TABLE cost_ledger"), CostFilter{}); err == nil {
		t.Fatal("an unknown cost dimension must be rejected, never interpolated")
	}
	if _, err := s.CostByDimension(CostDimension(""), CostFilter{}); err == nil {
		t.Fatal("an empty cost dimension must be rejected")
	}
}

// caseCostRowMetadata pins the per-call metadata the ledger's consumer
// (internal/obs) persists alongside the counts: the writer-minted row id, the
// turn, the outcome and the observed latency, plus a provider-reported total that
// is NOT prompt+completion.
func caseCostRowMetadata(t *testing.T, f *fixture) {
	s := f.open(t)
	at := time.Date(2026, 7, 24, 15, 0, 0, 0, time.UTC)
	e := CostEntry{EntryID: "cost-abc", Tenant: "acme", TokenID: "tok-a", Agent: "reviewer",
		Model: "gpt-x", Node: "n1", RunID: "r1", Turn: 3, Status: "error", LatencyMS: 812,
		PromptTokens: 1000, CompletionTokens: 200, TotalTokens: 1500, CostUSD: 0.5, At: at}
	if _, err := s.AppendCost(e); err != nil {
		t.Fatalf("append: %v", err)
	}
	got, err := s.ListCost(CostFilter{RunID: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 row, got %d", len(got))
	}
	r := got[0]
	if r.EntryID != "cost-abc" || r.Turn != 3 || r.Status != "error" || r.LatencyMS != 812 ||
		r.TotalTokens != 1500 {
		t.Fatalf("metadata did not round-trip: %+v", r)
	}
	// The aggregate sums the provider total too, so a reconciliation cannot be
	// silently wrong by re-deriving it.
	groups, err := s.CostByDimension(CostByTenant, CostFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].TotalTokens != 1500 {
		t.Fatalf("aggregate totals: %+v", groups)
	}
	total, err := s.CostTotal(CostFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total.TotalTokens != 1500 {
		t.Fatalf("CostTotal totals: %+v", total)
	}
}

// caseCostEntryIDIdempotent: a writer that retries the same minted row id must
// not double-count spend, while a row without one is always an append.
func caseCostEntryIDIdempotent(t *testing.T, f *fixture) {
	s := f.open(t)
	at := time.Date(2026, 7, 24, 15, 0, 0, 0, time.UTC)
	e := CostEntry{EntryID: "cost-1", Tenant: "acme", Model: "gpt-x", RunID: "r1",
		PromptTokens: 10, CompletionTokens: 5, CostUSD: 0.1, At: at}
	first, err := s.AppendCost(e)
	if err != nil {
		t.Fatal(err)
	}
	e.CostUSD = 0.2 // a corrected retry of the SAME call
	second, err := s.AppendCost(e)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("same entry id must reuse the row: %d then %d", first, second)
	}
	rows, err := s.ListCost(CostFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].CostUSD != 0.2 {
		t.Fatalf("retry must update, never duplicate: %+v", rows)
	}
	// Two rows with no entry id are two calls.
	for i := 0; i < 2; i++ {
		if _, err := s.AppendCost(CostEntry{Tenant: "acme", Model: "gpt-x", CostUSD: 0.05, At: at}); err != nil {
			t.Fatal(err)
		}
	}
	rows, _ = s.ListCost(CostFilter{})
	if len(rows) != 3 {
		t.Fatalf("un-ided rows must append: %d rows", len(rows))
	}
}
