package cli

// The `cost` verb (four-surface rule, ADR 0001 decision 8): the cost ledger the
// dashboard's ops view renders, from a terminal. Reads the project's database
// directly for the same reason `agents` and `runs` do — spend has to be
// answerable before a server exists and without a configured token.

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/store"
)

// costCmd dispatches `agentic-nexus cost [by <dimension>]`.
func (a *App) costCmd(_ context.Context, args []string) error {
	if len(args) > 0 && args[0] == "by" {
		if len(args) < 2 {
			return fmt.Errorf("usage: agentic-nexus cost by <%s>", strings.Join(costDimensionNames(), "|"))
		}
		return a.costBy(args[1], args[2:])
	}
	return a.costTotals(args)
}

// costDimensions maps the CLI's names onto the store's closed dimension set. The
// set stays closed here too: an unknown name is rejected, never passed through.
func costDimensions() map[string]store.CostDimension {
	return map[string]store.CostDimension{
		"tenant": store.CostByTenant,
		"token":  store.CostByToken,
		"agent":  store.CostByAgent,
		"model":  store.CostByModel,
		"node":   store.CostByNode,
	}
}

func costDimensionNames() []string {
	return []string{"tenant", "token", "agent", "model", "node"}
}

// costFilterFlags registers the filters both cost forms share.
func costFilterFlags(fs *flag.FlagSet, f *store.CostFilter, since, until *string) {
	fs.StringVar(&f.Agent, "agent", "", "only this agent")
	fs.StringVar(&f.Model, "model", "", "only this model")
	fs.StringVar(&f.TokenID, "token", "", "only this token id")
	// Not --node: that already means "this node's fleet name" for join/fleet, and
	// one flag with two meanings is worse than a longer name.
	fs.StringVar(&f.Node, "on-node", "", "only calls made by this node")
	fs.StringVar(&f.Tenant, "tenant", "", "only this tenant")
	fs.StringVar(&f.RunID, "run", "", "only this run")
	fs.StringVar(since, "since", "", "only calls at or after this RFC3339 time")
	fs.StringVar(until, "until", "", "only calls at or before this RFC3339 time")
	fs.IntVar(&f.Limit, "limit", 100, "maximum rows listed (aggregates cover everything)")
}

func applyCostTimes(f *store.CostFilter, since, until string) error {
	for _, tc := range []struct {
		name, val string
		dst       *time.Time
	}{{"since", since, &f.Since}, {"until", until, &f.Until}} {
		if tc.val == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, tc.val)
		if err != nil {
			return fmt.Errorf("--%s %q: want an RFC3339 time like 2026-07-26T00:00:00Z", tc.name, tc.val)
		}
		*tc.dst = t
	}
	return nil
}

func (a *App) costTotals(args []string) error {
	var asJSON bool
	var since, until string
	filter := store.CostFilter{}
	_, cfg, err := a.config("cost", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the record as JSON")
		costFilterFlags(fs, &filter, &since, &until)
	})
	if err != nil {
		return err
	}
	if err := applyCostTimes(&filter, since, until); err != nil {
		return err
	}
	st, err := a.openStore(cfg)
	if err != nil {
		return err
	}
	defer st.Close()

	// The total covers the whole filtered slice even when --limit truncates the
	// rows, so a listing and its total never disagree.
	total, err := st.CostTotal(filter)
	if err != nil {
		return err
	}
	rows, err := st.ListCost(filter)
	if err != nil {
		return err
	}
	if rows == nil {
		rows = []store.CostEntry{}
	}
	if asJSON {
		return writeJSONTo(a.Stdout, map[string]any{"total": total, "entries": rows})
	}
	fmt.Fprintf(a.Stdout, "%d call(s)  %d prompt + %d completion tokens  $%.4f\n",
		total.Calls, total.PromptTokens, total.CompletionTokens, total.CostUSD)
	if len(rows) == 0 {
		fmt.Fprintln(a.Stdout, "no metered calls yet")
		return nil
	}
	tw := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AT\tAGENT\tMODEL\tTOKENS\tCOST\tCACHE")
	for _, r := range rows {
		cache := ""
		if r.CacheHit {
			cache = "hit"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t$%.4f\t%s\n",
			r.At.UTC().Format(time.RFC3339), dash(r.Agent), dash(r.Model),
			r.PromptTokens+r.CompletionTokens, r.CostUSD, cache)
	}
	return tw.Flush()
}

func (a *App) costBy(dimension string, args []string) error {
	dim, ok := costDimensions()[dimension]
	if !ok {
		return fmt.Errorf("unknown cost dimension %q (want one of %s)", dimension, strings.Join(costDimensionNames(), ", "))
	}
	var asJSON bool
	var since, until string
	filter := store.CostFilter{}
	_, cfg, err := a.config("cost by", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the record as JSON")
		costFilterFlags(fs, &filter, &since, &until)
	})
	if err != nil {
		return err
	}
	if err := applyCostTimes(&filter, since, until); err != nil {
		return err
	}
	st, err := a.openStore(cfg)
	if err != nil {
		return err
	}
	defer st.Close()

	groups, err := st.CostByDimension(dim, filter)
	if err != nil {
		return err
	}
	if groups == nil {
		groups = []store.CostGroup{}
	}
	total, err := st.CostTotal(filter)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSONTo(a.Stdout, map[string]any{
			"dimension": string(dim), "groups": groups, "total": total,
		})
	}
	if len(groups) == 0 {
		fmt.Fprintln(a.Stdout, "no metered calls yet")
		return nil
	}
	tw := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "%s\tCALLS\tTOKENS\tCOST\n", strings.ToUpper(dimension))
	for _, g := range groups {
		fmt.Fprintf(tw, "%s\t%d\t%d\t$%.4f\n",
			dash(g.Key), g.Calls, g.PromptTokens+g.CompletionTokens, g.CostUSD)
	}
	fmt.Fprintf(tw, "TOTAL\t%d\t%d\t$%.4f\n",
		total.Calls, total.PromptTokens+total.CompletionTokens, total.CostUSD)
	return tw.Flush()
}

// dash renders an empty attribution as "-" rather than a blank column.
func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
