package cli

// Inspection verbs (M2 tasks 4.1 and 4.2): `agents` and `runs` show, from a
// terminal, exactly what the dashboard renders — the same fields the API's
// /api/agents and /api/runs responses carry, so a `--json` pipeline and a
// browser never disagree about what a run's verdict was.
//
// Both read LOCALLY (the project's folders and its database) rather than through
// the API: inspection has to work before a server exists, and on a machine where
// nobody has configured a token. `logs` is the deliberate exception — a live
// stream only exists inside a running server.

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// agentSummary mirrors the API's agent list item field-for-field. Duplicating
// the shape here (rather than importing internal/server) keeps the CLI usable
// without assembling a server, at the cost of one struct that has to track the
// API — which is why the field names and tags are copied verbatim.
type agentSummary struct {
	Name      string   `json:"name"`
	Does      string   `json:"does"`
	Model     string   `json:"model"`
	Provider  string   `json:"provider,omitempty"`
	Grounding []string `json:"grounding"`
}

// agentDetail mirrors the API's agent detail response (GET /api/agents/{name}).
// Schedule is the manifest type as the API marshals it, so the JSON keys are
// the Go field names (`Cron`, `Prompt`) in both faces.
type agentDetail struct {
	Agent     agentSummary             `json:"agent"`
	Dir       string                   `json:"dir"`
	SoulFiles []string                 `json:"soul_files"`
	Verify    string                   `json:"verify"`
	Schedule  []manifest.ScheduleEntry `json:"schedule"`
}

func summarizeEntry(e *discovery.Entry) agentSummary {
	m := e.Manifest
	g := []string{}
	if m.Grounding.Docs {
		g = append(g, "docs")
	}
	if m.Grounding.Code != "" {
		g = append(g, "code")
	}
	return agentSummary{
		Name: m.Name, Does: m.Does,
		Model: m.Model.Name, Provider: m.Model.Provider, Grounding: g,
	}
}

func detailEntry(e *discovery.Entry) agentDetail {
	soul := e.Compiled.SoulFiles
	if soul == nil {
		soul = []string{}
	}
	sched := e.Manifest.Schedule
	if sched == nil {
		sched = []manifest.ScheduleEntry{}
	}
	return agentDetail{
		Agent:     summarizeEntry(e),
		Dir:       e.Dir,
		SoulFiles: soul,
		Verify:    string(e.Manifest.Grounding.Verify),
		Schedule:  sched,
	}
}

// agentsCmd implements `agents [name] [--json]`.
func (a *App) agentsCmd(ctx context.Context, args []string) error {
	var asJSON bool
	positional, cfg, err := a.config("agents", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the agents as JSON")
	})
	if err != nil {
		return err
	}
	if len(positional) > 1 {
		return fmt.Errorf("usage: agentic-nexus agents [name] [--json]")
	}

	p, err := a.open(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	entries := p.registry.Agents()
	if len(positional) == 1 {
		name := positional[0]
		e, ok := p.registry.Get(name)
		if !ok {
			known := make([]string, 0, len(entries))
			for _, x := range entries {
				known = append(known, x.Name)
			}
			if len(known) == 0 {
				return fmt.Errorf("unknown agent %q: no agents discovered under %s", name, cfg.AgentsRoot())
			}
			return fmt.Errorf("unknown agent %q (discovered: %s)", name, strings.Join(known, ", "))
		}
		d := detailEntry(e)
		if asJSON {
			return writeJSONTo(a.Stdout, d)
		}
		a.printAgentDetail(d)
		return nil
	}

	out := make([]agentSummary, 0, len(entries))
	for _, e := range entries {
		out = append(out, summarizeEntry(e))
	}
	if asJSON {
		// An array, not an object: `agents --json | jq '.[].name'` is the point.
		return writeJSONTo(a.Stdout, out)
	}
	if len(out) == 0 {
		fmt.Fprintf(a.Stdout, "no agents in %s\n", cfg.AgentsRoot())
		return nil
	}
	for _, s := range out {
		fmt.Fprintf(a.Stdout, "%-20s %-24s %s\n", s.Name, modelLabel(s), s.Does)
	}
	return nil
}

func modelLabel(s agentSummary) string {
	switch {
	case s.Model == "" && s.Provider == "":
		return "(default model)"
	case s.Provider == "":
		return s.Model
	case s.Model == "":
		return s.Provider
	default:
		return s.Provider + "/" + s.Model
	}
}

func (a *App) printAgentDetail(d agentDetail) {
	fmt.Fprintf(a.Stdout, "agent %s\n", d.Agent.Name)
	fmt.Fprintf(a.Stdout, "  does:      %s\n", d.Agent.Does)
	fmt.Fprintf(a.Stdout, "  model:     %s\n", modelLabel(d.Agent))
	fmt.Fprintf(a.Stdout, "  dir:       %s\n", d.Dir)
	grounding := "none"
	if len(d.Agent.Grounding) > 0 {
		grounding = strings.Join(d.Agent.Grounding, ", ")
	}
	fmt.Fprintf(a.Stdout, "  grounding: %s (verify %s)\n", grounding, d.Verify)
	if len(d.SoulFiles) == 0 {
		fmt.Fprintln(a.Stdout, "  soul:      none")
	} else {
		fmt.Fprintf(a.Stdout, "  soul:      %s\n", strings.Join(d.SoulFiles, ", "))
	}
	if len(d.Schedule) == 0 {
		fmt.Fprintln(a.Stdout, "  schedule:  none")
		return
	}
	fmt.Fprintf(a.Stdout, "  schedule:  %d entr%s\n", len(d.Schedule), plural(len(d.Schedule), "y", "ies"))
	for _, sc := range d.Schedule {
		fmt.Fprintf(a.Stdout, "    %-16s %s\n", sc.Cron, sc.Prompt)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// runDetail mirrors the API's GET /api/runs/{id} response.
type runDetail struct {
	Run    store.Run     `json:"run"`
	Scores []store.Score `json:"scores"`
}

// runsCmd implements `runs [run-id] [--agent N] [--status S] [--limit N] [--json]`.
func (a *App) runsCmd(ctx context.Context, args []string) error {
	var asJSON bool
	var agent, status string
	var limit int
	positional, cfg, err := a.config("runs", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the runs as JSON")
		fs.StringVar(&agent, "agent", "", "only runs of this agent")
		fs.StringVar(&status, "status", "", "only runs in this status (running|succeeded|failed)")
		fs.IntVar(&limit, "limit", 0, "at most N runs (newest first)")
	})
	if err != nil {
		return err
	}
	if len(positional) > 1 {
		return fmt.Errorf("usage: agentic-nexus runs [run-id] [--agent NAME] [--status STATUS] [--limit N] [--json]")
	}

	st, err := a.openStore(cfg)
	if err != nil {
		return err
	}
	defer st.Close()

	if len(positional) == 1 {
		id := positional[0]
		run, err := st.GetRun(id)
		if err != nil {
			return fmt.Errorf("no run %q in %s: %w", id, cfg.DBPath(), err)
		}
		scores, err := st.ScoresByRun(run.ID)
		if err != nil {
			return err
		}
		if scores == nil {
			scores = []store.Score{}
		}
		d := runDetail{Run: run, Scores: scores}
		if asJSON {
			return writeJSONTo(a.Stdout, d)
		}
		a.printRunDetail(d)
		return nil
	}

	if status != "" {
		switch status {
		case store.RunRunning, store.RunSucceeded, store.RunFailed:
		default:
			return fmt.Errorf("--status %q: want %s, %s or %s",
				status, store.RunRunning, store.RunSucceeded, store.RunFailed)
		}
	}
	if limit < 0 {
		return fmt.Errorf("--limit must not be negative")
	}
	runs, err := st.ListRuns(store.RunFilter{Agent: agent, Status: status, Limit: limit})
	if err != nil {
		return err
	}
	if runs == nil {
		runs = []store.Run{}
	}
	if asJSON {
		// A JSON ARRAY of runs with their verdicts, per the cli spec scenario.
		return writeJSONTo(a.Stdout, runs)
	}
	if len(runs) == 0 {
		fmt.Fprintln(a.Stdout, "no runs match")
		return nil
	}
	for _, r := range runs {
		fmt.Fprintf(a.Stdout, "%-22s %-16s %-10s %-10s %s\n",
			r.ID, r.Agent, r.Status, verdictLabel(r.Verdict), oneLine(r.Prompt, 48))
	}
	return nil
}

func (a *App) printRunDetail(d runDetail) {
	r := d.Run
	fmt.Fprintf(a.Stdout, "run %s\n", r.ID)
	fmt.Fprintf(a.Stdout, "  agent:     %s\n", r.Agent)
	fmt.Fprintf(a.Stdout, "  status:    %s\n", r.Status)
	fmt.Fprintf(a.Stdout, "  verdict:   %s\n", verdictLabel(r.Verdict))
	fmt.Fprintf(a.Stdout, "  tokens:    %d in %d turn%s\n", r.Tokens, r.Turns, plural(r.Turns, "", "s"))
	fmt.Fprintf(a.Stdout, "  started:   %s\n", r.StartedAt.Format("2006-01-02 15:04:05Z07:00"))
	if r.FinishedAt != nil {
		fmt.Fprintf(a.Stdout, "  finished:  %s\n", r.FinishedAt.Format("2006-01-02 15:04:05Z07:00"))
	}
	fmt.Fprintf(a.Stdout, "  prompt:    %s\n", oneLine(r.Prompt, 120))
	if len(d.Scores) == 0 {
		fmt.Fprintln(a.Stdout, "  scores:    none")
	} else {
		fmt.Fprintf(a.Stdout, "  scores:    %d\n", len(d.Scores))
		for _, sc := range d.Scores {
			fmt.Fprintf(a.Stdout, "    %-14s %6.3f  %-8s %s\n",
				sc.Scorer, sc.Value, verdictLabel(sc.Verdict), oneLine(sc.Reason, 60))
		}
	}
	if r.Answer != "" {
		fmt.Fprintln(a.Stdout, "  answer:")
		for _, line := range strings.Split(r.Answer, "\n") {
			fmt.Fprintf(a.Stdout, "    %s\n", line)
		}
	}
}

// verdictLabel keeps an empty verdict legible: an ungrounded agent has no
// verdict, which is not the same thing as an unknown one.
func verdictLabel(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
	if max > 0 && len(s) > max {
		return s[:max-1] + "…"
	}
	return s
}
