// Package steps implements the workflow engine's step kinds against the rest of
// the platform: an agent step runs a real agent turn, a tool step calls a
// platform tool, an http step calls an endpoint, and a workflow step runs a
// sub-workflow on the same durable engine.
//
// It exists so internal/workflow stays a pure engine (testable with no provider,
// no server, no network) while the wiring lives in exactly one place.
package steps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/grounding"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// Runner invokes step kinds. Zero values are usable: a missing dependency makes
// the corresponding step kind fail with a clear message rather than panic.
type Runner struct {
	Agents    *discovery.Registry
	Executor  *executor.Executor
	Workflows *workflow.Registry
	// Engine runs sub-workflows. Set by Wire after the engine exists (the engine
	// needs the Runner, and the Runner needs the engine — one of them has to be
	// filled in second).
	Engine *workflow.Engine
	// HTTP is the client for http steps; nil ⇒ a 30s-timeout default.
	HTTP *http.Client
	// NewRunID mints sub-run ids; nil ⇒ executor.NewRunID.
	NewRunID func() string
	// MaxDepth bounds sub-workflow nesting (0 ⇒ 8).
	MaxDepth int
	// Root confines `file` steps. Empty ⇒ file steps are refused: a workflow
	// engine that reads arbitrary paths by default is a file-disclosure primitive,
	// so the capability has to be granted explicitly.
	Root string
	// MaxFileBytes caps a file step's read (0 ⇒ 8 MiB).
	MaxFileBytes int64
}

// Invoke is the workflow.Invoke the engine calls.
func (r *Runner) Invoke(ctx context.Context, kind workflow.StepKind, target string, in map[string]any) (map[string]any, error) {
	switch kind {
	case workflow.KindAgent:
		return r.runAgent(ctx, target, in)
	case workflow.KindTool:
		return r.runTool(ctx, target, in)
	case workflow.KindHTTP:
		return r.runHTTP(ctx, in)
	case workflow.KindFile:
		return r.runFile(in)
	case workflow.KindWorkflow:
		return r.runWorkflow(ctx, target, in)
	default:
		return nil, fmt.Errorf("unsupported step kind %q", kind)
	}
}

func (r *Runner) newRunID() string {
	if r.NewRunID != nil {
		return r.NewRunID()
	}
	return executor.NewRunID()
}

// runAgent executes one real agent turn, so a workflow step gets the same
// grounding, verifier gate, and run record an API-driven run gets.
func (r *Runner) runAgent(ctx context.Context, name string, in map[string]any) (map[string]any, error) {
	if r.Agents == nil || r.Executor == nil {
		return nil, fmt.Errorf("agent steps are not available in this context")
	}
	entry, ok := r.Agents.Get(name)
	if !ok {
		return nil, fmt.Errorf("unknown agent %q", name)
	}
	prompt, err := requireString(in, "prompt")
	if err != nil {
		return nil, err
	}
	// A step may hand the agent the material it should reason over (a diff read
	// by a file step, a page fetched by an http step). That material IS the
	// evidence for this run, so the verifier checks the answer against it instead
	// of reporting that nothing was retrieved.
	req := executor.Request{Prompt: prompt, Evidence: evidenceFrom(in["evidence"])}
	out, err := r.Executor.ExecuteRequest(ctx, entry, r.newRunID(), req, nil)
	if err != nil {
		return nil, err
	}
	sources := make([]any, 0, len(out.Sources))
	for _, p := range out.Sources {
		sources = append(sources, map[string]any{"source": p.Source, "text": p.Text})
	}
	return map[string]any{
		"run_id":  out.RunID,
		"agent":   out.Agent,
		"status":  out.Status,
		"answer":  out.Answer,
		"verdict": out.Verdict,
		"tokens":  out.Tokens,
		"turns":   out.Turns,
		"sources": sources,
	}, nil
}

// runTool calls a platform tool built for the named agent's toolkit. `tool:`
// steps address tools as `agent.tool` so the tool runs with that agent's
// scoping (an agent's cron tools manage that agent's schedules, not another's).
func (r *Runner) runTool(ctx context.Context, target string, in map[string]any) (map[string]any, error) {
	agentName, toolName, ok := strings.Cut(target, ".")
	if !ok {
		return nil, fmt.Errorf("tool step target %q must be <agent>.<tool>", target)
	}
	if r.Agents == nil {
		return nil, fmt.Errorf("tool steps are not available in this context")
	}
	entry, found := r.Agents.Get(agentName)
	if !found {
		return nil, fmt.Errorf("unknown agent %q in tool step %q", agentName, target)
	}
	for _, tool := range entry.Compiled.Tools() {
		if tool.Name != toolName {
			continue
		}
		res, err := tool.Execute(in, nil)
		if err != nil {
			return nil, fmt.Errorf("tool %q: %w", target, err)
		}
		if res.IsError {
			return nil, fmt.Errorf("tool %q: %s", target, res.Output)
		}
		return map[string]any{"answer": res.Output, "text": res.Output}, nil
	}
	return nil, fmt.Errorf("agent %q has no tool %q", agentName, toolName)
}

// runHTTP performs one HTTP request. Inputs: url (required), method, body,
// headers. The response body is returned raw and, when it is JSON, parsed —
// so a following step can reference either.
func (r *Runner) runHTTP(ctx context.Context, in map[string]any) (map[string]any, error) {
	url, err := requireString(in, "url")
	if err != nil {
		return nil, err
	}
	method := strings.ToUpper(optString(in, "method"))
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if raw, ok := in["body"]; ok && raw != nil {
		switch t := raw.(type) {
		case string:
			body = strings.NewReader(t)
		default:
			encoded, err := json.Marshal(t)
			if err != nil {
				return nil, fmt.Errorf("encode http body: %w", err)
			}
			body = bytes.NewReader(encoded)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	if headers, ok := in["headers"].(map[string]any); ok {
		for k, v := range headers {
			req.Header.Set(k, fmt.Sprint(v))
		}
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"status": resp.StatusCode, "body": string(raw)}
	var parsed any
	if json.Unmarshal(raw, &parsed) == nil {
		out["json"] = parsed
	}
	// A non-2xx is a step failure, so retry/continue policies can act on it.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("http %s %s: status %d", method, url, resp.StatusCode)
	}
	return out, nil
}

// runFile reads a file from inside the project root. This is what lets a CI
// workflow feed a diff, a log, or a report to an agent without an HTTP hop.
//
// The path is confined to Root: no absolute paths, no "..", and no symlink that
// resolves outside — the same discipline the self-extension tools use, for the
// same reason (a workflow file is data someone may have written without thinking
// about what it can reach).
func (r *Runner) runFile(in map[string]any) (map[string]any, error) {
	if r.Root == "" {
		return nil, fmt.Errorf("file steps are not available in this context (no project root configured)")
	}
	rel, err := requireString(in, "path")
	if err != nil {
		return nil, err
	}
	full, err := r.resolveInRoot(rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("file step path %q is a directory", rel)
	}
	limit := r.MaxFileBytes
	if limit <= 0 {
		limit = 8 << 20
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("file step path %q is %d bytes, over the %d-byte limit", rel, info.Size(), limit)
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"path": rel, "bytes": len(raw), "text": string(raw)}
	// A step whose output is text is verifiable like any other, so expose it
	// under the key the grounding gate reads.
	out["answer"] = string(raw)
	var parsed any
	if json.Unmarshal(raw, &parsed) == nil {
		out["json"] = parsed
	}
	return out, nil
}

// resolveInRoot turns a workflow-supplied relative path into an absolute path
// proven to sit inside Root, following symlinks before deciding.
func (r *Runner) resolveInRoot(rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("file step path is empty or contains a NUL byte")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "~") {
		return "", fmt.Errorf("file step path %q must be relative to the project", rel)
	}
	root, err := filepath.EvalSymlinks(r.Root)
	if err != nil {
		return "", err
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		// A path that does not exist yet cannot be read anyway; report the plain
		// error rather than leaking whether an ancestor exists.
		return "", err
	}
	relCheck, err := filepath.Rel(root, resolved)
	if err != nil {
		return "", err
	}
	if relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("file step path %q escapes the project root", rel)
	}
	return resolved, nil
}

// runWorkflow runs a sub-workflow as its own durable run and returns its outputs.
func (r *Runner) runWorkflow(ctx context.Context, name string, in map[string]any) (map[string]any, error) {
	if r.Workflows == nil || r.Engine == nil {
		return nil, fmt.Errorf("sub-workflow steps are not available in this context")
	}
	depth := depthFrom(ctx)
	max := r.MaxDepth
	if max <= 0 {
		max = 8
	}
	if depth >= max {
		return nil, fmt.Errorf("sub-workflow nesting exceeded %d levels at %q", max, name)
	}
	g, ok := r.Workflows.Get(name)
	if !ok {
		return nil, fmt.Errorf("unknown workflow %q", name)
	}
	runID := r.newRunID()
	outputs, err := r.Engine.Start(withDepth(ctx, depth+1), g, runID, in)
	if err != nil {
		return nil, fmt.Errorf("workflow %q (run %s): %w", name, runID, err)
	}
	steps := make(map[string]any, len(outputs))
	for id, out := range outputs {
		steps[id] = out
	}
	return map[string]any{"run_id": runID, "workflow": name, "steps": steps}, nil
}

type depthKey struct{}

func withDepth(ctx context.Context, d int) context.Context {
	return context.WithValue(ctx, depthKey{}, d)
}

func depthFrom(ctx context.Context) int {
	d, _ := ctx.Value(depthKey{}).(int)
	return d
}

// evidenceFrom accepts a string, a list of strings, or a list of
// {source, text} objects — whichever shape a previous step's output produced.
func evidenceFrom(v any) []grounding.Passage {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		if t == "" {
			return nil
		}
		return []grounding.Passage{{Source: "step-input", Text: t}}
	case []any:
		var out []grounding.Passage
		for _, item := range t {
			switch e := item.(type) {
			case string:
				if e != "" {
					out = append(out, grounding.Passage{Source: "step-input", Text: e})
				}
			case map[string]any:
				text, _ := e["text"].(string)
				if text == "" {
					continue
				}
				source, _ := e["source"].(string)
				if source == "" {
					source = "step-input"
				}
				out = append(out, grounding.Passage{Source: source, Text: text})
			}
		}
		return out
	default:
		return nil
	}
}

func requireString(in map[string]any, key string) (string, error) {
	v, ok := in[key]
	if !ok {
		return "", fmt.Errorf("step input %q is required", key)
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return "", fmt.Errorf("step input %q must be a non-empty string", key)
	}
	return s, nil
}

func optString(in map[string]any, key string) string {
	s, _ := in[key].(string)
	return s
}
