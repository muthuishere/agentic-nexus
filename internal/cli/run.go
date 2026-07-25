package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"strings"

	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// runOnce executes a single turn and exits — this is what makes any CI a runner
// (ADR 0001 decision 6: run-anywhere).
func (a *App) runOnce(ctx context.Context, args []string) error {
	var asJSON bool
	positional, cfg, err := a.config("run", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the full run record as JSON")
	})
	if err != nil {
		return err
	}
	if len(positional) < 2 {
		return fmt.Errorf("usage: agentic-nexus run <agent> <prompt> [--json]")
	}
	agent := positional[0]
	prompt := strings.Join(positional[1:], " ")

	p, err := a.open(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	entry, ok := p.registry.Get(agent)
	if !ok {
		known := make([]string, 0, len(p.registry.Agents()))
		for _, e := range p.registry.Agents() {
			known = append(known, e.Name)
		}
		if len(known) == 0 {
			return fmt.Errorf("unknown agent %q: no agents discovered under %s", agent, cfg.AgentsRoot())
		}
		return fmt.Errorf("unknown agent %q (discovered: %s)", agent, strings.Join(known, ", "))
	}

	// Progress goes to stderr so stdout stays machine-readable.
	sink := func(ev executor.Event) {
		if ev.Type == "status" {
			a.logf("• %s", ev.Data)
		}
	}
	if asJSON {
		sink = nil
	}

	out, err := p.executor.Execute(ctx, entry, executor.NewRunID(), prompt, sink)
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(a.Stdout, out.Answer)
	}
	if out.Status != store.RunSucceeded {
		return fmt.Errorf("run %s %s", out.RunID, out.Status)
	}
	return nil
}
