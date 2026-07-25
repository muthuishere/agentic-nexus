package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeWorkflow puts a workflow file in the project's workflows/ directory.
func writeWorkflow(t *testing.T, dir, name, body string) string {
	t.Helper()
	wfDir := filepath.Join(dir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(wfDir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWorkflowListReportsWorkflowsAndBrokenFiles(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, out, errBuf := newApp(t)
	scaffold(t, a, llm)

	writeWorkflow(t, a.Dir, "triage.yaml", "flow:\n  - {id: ask, uses: \"agent:example\", with: {prompt: \"hello\"}}\n")
	writeWorkflow(t, a.Dir, "broken.yaml", "flow:\n  - {id: a, uses: \"magic:thing\"}\n")

	if code := a.Main(context.Background(), []string{"workflow", "list"}); code != 0 {
		t.Fatalf("list exit %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "triage") {
		t.Fatalf("stdout: %q", out.String())
	}
	// A broken workflow is reported and isolated, exactly like a broken agent.
	if !strings.Contains(errBuf.String(), "broken.yaml") || !strings.Contains(errBuf.String(), "unknown step kind") {
		t.Fatalf("broken workflow not reported: %q", errBuf.String())
	}
}

func TestWorkflowRunExecutesAgentStepsAndPersists(t *testing.T) {
	llm := fakeLLMServer(t, "Reset your password in Settings.")
	a, out, errBuf := newApp(t)
	scaffold(t, a, llm)
	writeWorkflow(t, a.Dir, "triage.yaml", `
flow:
  - {id: ask, uses: "agent:example", with: {prompt: "how do I reset my password?"}}
  - {id: again, uses: "agent:example", with: {prompt: "restate: ${steps.ask.output.answer}"}}
`)

	out.Reset()
	if code := a.Main(context.Background(), []string{"workflow", "run", "triage", "--json"}); code != 0 {
		t.Fatalf("run exit %d: %s", code, errBuf.String())
	}
	var rec struct {
		RunID    string                    `json:"run_id"`
		Workflow string                    `json:"workflow"`
		Status   string                    `json:"status"`
		Steps    map[string]map[string]any `json:"steps"`
	}
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("stdout is not JSON: %s", out.String())
	}
	if rec.Workflow != "triage" || rec.Status != "done" || rec.RunID == "" {
		t.Fatalf("record: %+v", rec)
	}
	if len(rec.Steps) != 2 {
		t.Fatalf("want 2 step outputs, got %d: %+v", len(rec.Steps), rec.Steps)
	}
	// The agent step really ran an agent turn: it carries a run id and a verdict.
	ask := rec.Steps["ask"]
	if ask["run_id"] == "" || ask["verdict"] == nil || !strings.Contains(ask["answer"].(string), "Settings") {
		t.Fatalf("agent step output: %#v", ask)
	}
	// And the second step consumed the first one's answer.
	if !strings.Contains(rec.Steps["again"]["answer"].(string), "Settings") {
		t.Fatalf("second step did not see the first: %#v", rec.Steps["again"])
	}
}

func TestWorkflowRunFromAFilePathAnywhere(t *testing.T) {
	llm := fakeLLMServer(t, "ok")
	a, out, _ := newApp(t)
	scaffold(t, a, llm)
	path := filepath.Join(a.Dir, "adhoc.yaml")
	if err := os.WriteFile(path, []byte("flow:\n  - {id: ask, uses: \"agent:example\", with: {prompt: \"hi\"}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := a.Main(context.Background(), []string{"workflow", "run", "adhoc.yaml"}); code != 0 {
		t.Fatal("running a workflow file directly must work")
	}
	if !strings.Contains(out.String(), "adhoc") {
		t.Fatalf("stdout: %q", out.String())
	}
}

func TestWorkflowRunSuspendsAndResumesAcrossProcesses(t *testing.T) {
	llm := fakeLLMServer(t, "drafted")
	a, out, _ := newApp(t)
	scaffold(t, a, llm)
	writeWorkflow(t, a.Dir, "hitl.yaml", `
flow:
  - {id: draft, uses: "agent:example", with: {prompt: "draft it"}}
  - {id: gate, wait: approval}
  - {id: publish, uses: "agent:example", with: {prompt: "publish, approved by ${steps.gate.output.by}"}}
`)

	out.Reset()
	// First invocation parks on the gate — and exits 0, because waiting for a
	// human is not a failure.
	if code := a.Main(context.Background(), []string{"workflow", "run", "hitl"}); code != 0 {
		t.Fatalf("a suspended run must not be reported as failed (exit %d)", code)
	}
	if !strings.Contains(out.String(), "suspended") {
		t.Fatalf("stdout: %q", out.String())
	}
	// The id is printed twice; take it from the resume hint, where it stands
	// alone (the status line suffixes it with a colon).
	runID := ""
	for _, field := range strings.Fields(out.String()) {
		if strings.HasPrefix(field, "run-") {
			runID = strings.TrimSuffix(field, ":")
			break
		}
	}
	if runID == "" {
		t.Fatalf("no run id in output: %q", out.String())
	}

	// A SECOND App — a separate process, sharing only the database — resumes it.
	out2 := &strings.Builder{}
	b := &App{Dir: a.Dir, Stdout: out2, Stderr: &strings.Builder{}}
	code := b.Main(context.Background(), []string{
		"workflow", "run", "hitl", "--resume", runID, "--event", "approval", "--input", `{"by":"muthu"}`,
	})
	if code != 0 {
		t.Fatalf("resume exit %d: %s", code, out2.String())
	}
	if !strings.Contains(out2.String(), "done") {
		t.Fatalf("resumed run should complete: %q", out2.String())
	}
}

func TestWorkflowRunExitCodes(t *testing.T) {
	llm := fakeLLMServer(t, "ok")
	tests := []struct {
		name string
		args []string
		wf   string
	}{
		{"unknown workflow", []string{"workflow", "run", "nope"}, ""},
		{"no argument", []string{"workflow", "run"}, ""},
		{"unknown subcommand", []string{"workflow", "frobnicate"}, ""},
		{"bad input json", []string{"workflow", "run", "wf", "--input", "not-json"}, "flow:\n  - {id: a, uses: \"agent:example\", with: {prompt: \"x\"}}\n"},
		{"failing step", []string{"workflow", "run", "wf"}, "flow:\n  - {id: a, uses: \"agent:missing\", with: {prompt: \"x\"}}\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, _, errBuf := newApp(t)
			scaffold(t, a, llm)
			if tc.wf != "" {
				writeWorkflow(t, a.Dir, "wf.yaml", tc.wf)
			}
			if code := a.Main(context.Background(), tc.args); code == 0 {
				t.Fatalf("want a non-zero exit; stderr=%q", errBuf.String())
			}
		})
	}
}
