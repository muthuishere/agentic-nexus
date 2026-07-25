package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/store"
)

// seedCost writes ledger rows straight into the project's database, which is
// what the gateway does at runtime.
func seedCost(t *testing.T, a *App) {
	t.Helper()
	cfg, err := Resolve(a.Dir, Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := a.openStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	at := time.Date(2026, 7, 25, 12, 0, 0, 0, time.UTC)
	rows := []store.CostEntry{
		{Tenant: "acme", TokenID: "tok-a", Agent: "reviewer", Model: "gpt-x", Node: "n1",
			PromptTokens: 1000, CompletionTokens: 200, CostUSD: 0.5, At: at},
		{Tenant: "acme", TokenID: "tok-a", Agent: "digest", Model: "gpt-x", Node: "n1",
			PromptTokens: 100, CompletionTokens: 50, CostUSD: 0.25, At: at.Add(time.Minute)},
		{Tenant: "globex", TokenID: "tok-b", Agent: "reviewer", Model: "claude-x", Node: "n2",
			PromptTokens: 400, CompletionTokens: 100, CostUSD: 1.0, CacheHit: true, At: at.Add(2 * time.Minute)},
	}
	for _, r := range rows {
		if _, err := st.AppendCost(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCostVerb(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, out, _ := newApp(t)
	scaffold(t, a, llm)
	seedCost(t, a)

	t.Run("totals as json reconcile with the rows", func(t *testing.T) {
		out.Reset()
		if code := a.Main(context.Background(), []string{"cost", "--json"}); code != 0 {
			t.Fatalf("exit %d", code)
		}
		var got struct {
			Total   store.CostTotal   `json:"total"`
			Entries []store.CostEntry `json:"entries"`
		}
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("not JSON: %s", out.String())
		}
		if got.Total.Calls != 3 || got.Total.CostUSD != 1.75 {
			t.Fatalf("total = %+v", got.Total)
		}
		var sum float64
		for _, e := range got.Entries {
			sum += e.CostUSD
		}
		if sum != got.Total.CostUSD {
			t.Fatalf("rows sum to %v but total says %v", sum, got.Total.CostUSD)
		}
	})

	t.Run("aggregate by every dimension", func(t *testing.T) {
		for _, dim := range costDimensionNames() {
			out.Reset()
			if code := a.Main(context.Background(), []string{"cost", "by", dim, "--json"}); code != 0 {
				t.Fatalf("cost by %s: exit %d", dim, code)
			}
			var got struct {
				Dimension string            `json:"dimension"`
				Groups    []store.CostGroup `json:"groups"`
				Total     store.CostTotal   `json:"total"`
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("cost by %s is not JSON: %s", dim, out.String())
			}
			if len(got.Groups) == 0 {
				t.Fatalf("cost by %s returned no groups", dim)
			}
			// Groups must reconcile with the total, on every dimension.
			var sum float64
			calls := 0
			for _, g := range got.Groups {
				sum += g.CostUSD
				calls += g.Calls
			}
			if sum != got.Total.CostUSD || calls != got.Total.Calls {
				t.Fatalf("cost by %s: groups (%v, %d) vs total (%v, %d)",
					dim, sum, calls, got.Total.CostUSD, got.Total.Calls)
			}
		}
	})

	t.Run("filters", func(t *testing.T) {
		out.Reset()
		if code := a.Main(context.Background(), []string{"cost", "--agent", "reviewer", "--json"}); code != 0 {
			t.Fatalf("exit %d", code)
		}
		var got struct {
			Total store.CostTotal `json:"total"`
		}
		_ = json.Unmarshal(out.Bytes(), &got)
		if got.Total.Calls != 2 || got.Total.CostUSD != 1.5 {
			t.Fatalf("filtered total = %+v", got.Total)
		}
	})

	t.Run("human output shows a cache hit and a total", func(t *testing.T) {
		out.Reset()
		if code := a.Main(context.Background(), []string{"cost"}); code != 0 {
			t.Fatalf("exit %d", code)
		}
		if !strings.Contains(out.String(), "$1.75") || !strings.Contains(out.String(), "hit") {
			t.Fatalf("stdout: %q", out.String())
		}
	})

	t.Run("bad input", func(t *testing.T) {
		cases := [][]string{
			{"cost", "by"},                           // no dimension
			{"cost", "by", "cost_usd; DROP TABLE x"}, // closed set, never interpolated
			{"cost", "--since", "yesterday"},         // not RFC3339
		}
		for _, args := range cases {
			out.Reset()
			if code := a.Main(context.Background(), args); code == 0 {
				t.Fatalf("%v should have failed", args)
			}
		}
	})
}

func TestCostVerbOnAnEmptyProject(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, out, _ := newApp(t)
	scaffold(t, a, llm)
	out.Reset()
	if code := a.Main(context.Background(), []string{"cost"}); code != 0 {
		t.Fatalf("no metered calls is not an error: exit %d", code)
	}
	if !strings.Contains(out.String(), "no metered calls") {
		t.Fatalf("stdout: %q", out.String())
	}
}
