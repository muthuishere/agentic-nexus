package grounding

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/runtime"
)

// codeVerbs are the ctx-optimize verbs the tool exposes.
var codeVerbs = map[string]bool{"query": true, "card": true, "affected": true}

const codeToolTimeout = 30 * time.Second

// CommandRunner runs the ctx-optimize CLI; injectable for tests.
type CommandRunner func(ctx context.Context, dir string, args ...string) (string, error)

// defaultRunner shells out to the real binary.
func defaultRunner(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "ctx-optimize", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		if _, lookErr := exec.LookPath("ctx-optimize"); lookErr != nil {
			return "", fmt.Errorf("ctx-optimize is not installed (not on PATH)")
		}
		return "", fmt.Errorf("ctx-optimize %s failed: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// CodeTool builds the grounding_code tool: a thin wrapper over the
// ctx-optimize CLI aimed at repoDir (the manifest's grounding.code). The CLI
// is shelled out to, never linked — it is a separate product; a missing
// binary degrades to a clear tool error (design D6). runner nil ⇒ real CLI.
func CodeTool(repoDir string, runner CommandRunner) runtime.Tool {
	if runner == nil {
		runner = defaultRunner
	}
	return runtime.Tool{
		Name:        "grounding_code",
		Description: "Query the pre-built ctx-optimize knowledge graph of the configured codebase. verb: query (search), card (symbol detail), affected (blast radius).",
		InputSchema: runtime.ObjectSchema(map[string]any{
			"verb":  map[string]any{"type": "string", "enum": []string{"query", "card", "affected"}},
			"query": map[string]any{"type": "string", "description": "search terms or symbol name"},
		}, []string{"verb", "query"}),
		Execute: func(args map[string]any, tc *runtime.ToolContext) (runtime.ToolResult, error) {
			verb, _ := args["verb"].(string)
			query, _ := args["query"].(string)
			if !codeVerbs[verb] {
				return runtime.ErrorResult(fmt.Sprintf("grounding_code: unknown verb %q (want query, card, or affected)", verb)), nil
			}
			if strings.TrimSpace(query) == "" {
				return runtime.ErrorResult("grounding_code: query is required"), nil
			}
			ctx := context.Background()
			if tc != nil && tc.Ctx != nil {
				ctx = tc.Ctx
			}
			ctx, cancel := context.WithTimeout(ctx, codeToolTimeout)
			defer cancel()
			out, err := runner(ctx, repoDir, verb, query)
			if err != nil {
				return runtime.ErrorResult("grounding_code: " + err.Error()), nil
			}
			return runtime.TextResult(out), nil
		},
	}
}
