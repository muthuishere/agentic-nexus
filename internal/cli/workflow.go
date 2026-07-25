package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/steps"
	"github.com/muthuishere/agentic-nexus/internal/storebind"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// workflowCmd dispatches `agentic-nexus workflow <list|run>`.
func (a *App) workflowCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: agentic-nexus workflow <list|run> [...]")
	}
	switch args[0] {
	case "list":
		return a.workflowList(args[1:])
	case "run":
		return a.workflowRun(ctx, args[1:])
	default:
		return fmt.Errorf("unknown workflow subcommand %q (want list or run)", args[0])
	}
}

func (a *App) workflowList(args []string) error {
	_, cfg, err := a.config("workflow list", args, nil)
	if err != nil {
		return err
	}
	reg, err := workflow.LoadDir(cfg.WorkflowsRoot())
	if err != nil {
		return err
	}
	for _, le := range reg.Errors() {
		a.logf("workflow %s skipped: %v", le.File, le.Err)
	}
	names := reg.Names()
	if len(names) == 0 {
		fmt.Fprintf(a.Stdout, "no workflows in %s\n", cfg.WorkflowsRoot())
		return nil
	}
	for _, name := range names {
		g, _ := reg.Get(name)
		fmt.Fprintf(a.Stdout, "%s\t%d steps\t%s\n", name, len(g.Flow), reg.File(name))
	}
	return nil
}

// workflowRun executes a workflow to completion — the run-anywhere verb that
// makes any CI a runner (ADR 0001 decision 6).
func (a *App) workflowRun(ctx context.Context, args []string) error {
	var asJSON bool
	var resumeID, inputJSON, eventName string
	positional, cfg, err := a.config("workflow run", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the full run record as JSON")
		fs.StringVar(&resumeID, "resume", "", "resume an existing run by id")
		fs.StringVar(&inputJSON, "input", "", "run input as a JSON object")
		fs.StringVar(&eventName, "event", "", "with --resume: deliver this event name to a waiting step")
	})
	if err != nil {
		return err
	}

	input := map[string]any{}
	if inputJSON != "" {
		if err := json.Unmarshal([]byte(inputJSON), &input); err != nil {
			return fmt.Errorf("--input must be a JSON object: %w", err)
		}
	}

	p, err := a.open(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	// Workflows come from the project directory; a positional argument may also
	// name a file directly, so a workflow can be run from anywhere.
	reg, err := workflow.LoadDir(cfg.WorkflowsRoot())
	if err != nil {
		return err
	}
	for _, le := range reg.Errors() {
		a.logf("workflow %s skipped: %v", le.File, le.Err)
	}

	var g *workflow.Graph
	if len(positional) > 0 {
		target := positional[0]
		if looksLikeFile(target) {
			path := target
			if !filepath.IsAbs(path) {
				path = filepath.Join(a.Dir, target)
			}
			if g, err = workflow.LoadFile(path); err != nil {
				return err
			}
			reg.Add(g, path)
		} else {
			var ok bool
			if g, ok = reg.Get(target); !ok {
				known := reg.Names()
				if len(known) == 0 {
					return fmt.Errorf("unknown workflow %q: none found in %s", target, cfg.WorkflowsRoot())
				}
				return fmt.Errorf("unknown workflow %q (found: %s)", target, strings.Join(known, ", "))
			}
		}
	} else if resumeID == "" {
		return fmt.Errorf("usage: agentic-nexus workflow run <name|file> [--input JSON] [--json]")
	}

	bind := &storebind.WorkflowStore{Store: p.store}
	// Root confines `file` steps to the project directory.
	runner := &steps.Runner{Agents: p.registry, Executor: p.executor, Workflows: reg, Root: a.Dir}
	engine := workflow.NewEngine(bind, runner.Invoke)
	runner.Engine = engine

	// Resuming without naming a workflow: recover it from the run itself.
	if resumeID != "" && g == nil {
		name, _, _, err := bind.GetRun(resumeID)
		if err != nil {
			return err
		}
		var ok bool
		if g, ok = reg.Get(name); !ok {
			return fmt.Errorf("run %s belongs to workflow %q, which is not loaded", resumeID, name)
		}
	}

	runID := resumeID
	if runID == "" {
		runID = executor.NewRunID()
	}

	var outputs map[string]map[string]any
	switch {
	case resumeID != "" && eventName != "":
		outputs, err = engine.ResumeEvent(ctx, g, runID, eventName, input)
	case resumeID != "":
		outputs, err = engine.Resume(ctx, g, runID)
	default:
		outputs, err = engine.Start(ctx, g, runID, input)
	}

	_, status, _, statusErr := bind.GetRun(runID)
	if statusErr != nil {
		status = workflow.RunFailed
	}
	record := map[string]any{
		"run_id":   runID,
		"workflow": g.Name,
		"status":   string(status),
		"steps":    outputs,
	}
	if err != nil {
		record["error"] = err.Error()
	}

	if asJSON {
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(record); encErr != nil {
			return encErr
		}
	} else {
		fmt.Fprintf(a.Stdout, "workflow %s run %s: %s\n", g.Name, runID, status)
		for _, id := range sortedKeys(outputs) {
			fmt.Fprintf(a.Stdout, "  %s\n", id)
		}
	}

	// A suspended run is not a failure: it is waiting for a human or a webhook,
	// and a CI step that parks deliberately must not be reported as broken.
	if errors.Is(err, workflow.ErrSuspended) {
		fmt.Fprintf(a.Stdout, "suspended: resume with --resume %s --event <name>\n", runID)
		return nil
	}
	if err != nil {
		return err
	}
	if status != workflow.RunDone {
		return fmt.Errorf("workflow run %s %s", runID, status)
	}
	return nil
}

// looksLikeFile reports whether the argument names a workflow file rather than a
// registered workflow name.
func looksLikeFile(s string) bool {
	switch strings.ToLower(filepath.Ext(s)) {
	case ".yaml", ".yml", ".js":
		return true
	}
	return false
}

func sortedKeys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
