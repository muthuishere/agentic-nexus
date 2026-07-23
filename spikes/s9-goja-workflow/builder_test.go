package gojawf

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	kernel "github.com/muthuishere/agentic-nexus/spikes/s8-workflow-kernel"
)

// The same workflow authored twice: workflow.js (goja) and workflow.yaml (S8).
// Both must compile to the identical internal graph and execute identically.

const workflowJS = `
workflow("review")
  .step("fetch", "fetch", {url: "https://example.test/doc"})
  .then("classify", "classify", {text: "${steps.fetch.output.body}"})
  .def("upper", "upper", {text: "${steps.fetch.output.body}"})
  .def("count", "count", {text: "${steps.fetch.output.body}"})
  .parallel("upper", "count")
  .def("notify", "notify", {msg: "big one"})
  .branch({ref: "${steps.classify.output.kind}", equals: "big", then: "notify"})
  .def("proc", "proc", {v: "${item}"})
  .foreach("${steps.fetch.output.items}", "proc")
  .wait("gate", "approval")
  .then("final", "finalize", {n: "${steps.count.output.n}", decision: "${steps.gate.output.decision}"})
`

const workflowYAML = `
name: review
defs:
  upper:
    uses: upper
    with:
      text: ${steps.fetch.output.body}
  count:
    uses: count
    with:
      text: ${steps.fetch.output.body}
  notify:
    uses: notify
    with:
      msg: big one
  proc:
    uses: proc
    with:
      v: ${item}
flow:
  - id: fetch
    uses: fetch
    with:
      url: https://example.test/doc
  - id: classify
    uses: classify
    with:
      text: ${steps.fetch.output.body}
  - parallel: [upper, count]
  - branch:
      - if:
          ref: ${steps.classify.output.kind}
          equals: big
        then: notify
  - foreach:
      items: ${steps.fetch.output.items}
      step: proc
  - id: gate
    wait: approval
  - id: final
    uses: finalize
    with:
      n: ${steps.count.output.n}
      decision: ${steps.gate.output.decision}
`

func testFuncs() kernel.Funcs {
	return kernel.Funcs{
		"fetch": func(_ context.Context, in map[string]any) (map[string]any, error) {
			return map[string]any{
				"body":  "hello world",
				"items": []any{"alpha", "beta"},
				"url":   in["url"],
			}, nil
		},
		"classify": func(_ context.Context, in map[string]any) (map[string]any, error) {
			text, _ := in["text"].(string)
			kind := "small"
			if len(text) > 5 {
				kind = "big"
			}
			return map[string]any{"kind": kind}, nil
		},
		"upper": func(_ context.Context, in map[string]any) (map[string]any, error) {
			return map[string]any{"text": strings.ToUpper(in["text"].(string))}, nil
		},
		"count": func(_ context.Context, in map[string]any) (map[string]any, error) {
			return map[string]any{"n": len(in["text"].(string))}, nil
		},
		"notify": func(_ context.Context, in map[string]any) (map[string]any, error) {
			return map[string]any{"sent": in["msg"]}, nil
		},
		"proc": func(_ context.Context, in map[string]any) (map[string]any, error) {
			return map[string]any{"v": fmt.Sprint(in["v"]) + "!"}, nil
		},
		"finalize": func(_ context.Context, in map[string]any) (map[string]any, error) {
			return map[string]any{"summary": fmt.Sprintf("%v/%v", in["n"], in["decision"])}, nil
		},
	}
}

// ---------- graph parity: JS compiles to the exact S8 graph ----------

func TestJSCompilesToSameGraphAsYAML(t *testing.T) {
	jsGraph, _, err := CompileJS(workflowJS)
	if err != nil {
		t.Fatalf("compile js: %v", err)
	}
	yamlGraph, err := kernel.CompileYAML([]byte(workflowYAML))
	if err != nil {
		t.Fatalf("compile yaml: %v", err)
	}
	if !reflect.DeepEqual(jsGraph, yamlGraph) {
		t.Fatalf("graphs differ:\njs   %#v\nyaml %#v", jsGraph, yamlGraph)
	}
}

func TestCompileJSErrors(t *testing.T) {
	tests := []struct {
		name    string
		script  string
		wantErr string
	}{
		{name: "syntax error", script: `workflow(`, wantErr: "eval workflow.js"},
		{name: "no workflow call", script: `1 + 1`, wantErr: "never called workflow"},
		{
			name:    "invalid graph caught by shared validation",
			script:  `workflow("x").parallel("ghost")`,
			wantErr: `undefined step "ghost"`,
		},
		{
			name:    "duplicate step id caught",
			script:  `workflow("x").step("a", "f", {}).step("a", "f", {})`,
			wantErr: "duplicate step id",
		},
		{
			name:    "sandbox: require is not defined",
			script:  `workflow("x"); require("fs")`,
			wantErr: "require is not defined",
		},
		{
			name:    "sandbox: no process",
			script:  `workflow("x"); process.exit(1)`,
			wantErr: "process is not defined",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := CompileJS(tt.script)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

// ---------- execution parity: same order + outputs on the S8 engine ----------

func runToCompletion(t *testing.T, name string, g *kernel.Graph) (map[string]map[string]any, []string) {
	t.Helper()
	store, err := kernel.OpenStore(filepath.Join(t.TempDir(), name+".db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	eng := kernel.NewEngine(store, testFuncs())
	runID := "run-" + name
	_, err = eng.Start(context.Background(), g, runID)
	if !errors.Is(err, kernel.ErrSuspended) {
		t.Fatalf("%s: want ErrSuspended at the gate, got %v", name, err)
	}
	outputs, err := eng.ResumeEvent(context.Background(), g, runID, "approval",
		map[string]any{"decision": "approved"})
	if err != nil {
		t.Fatalf("%s: resume event: %v", name, err)
	}
	return outputs, eng.ExecutionLog()
}

func TestJSAndYAMLExecuteIdentically(t *testing.T) {
	jsGraph, _, err := CompileJS(workflowJS)
	if err != nil {
		t.Fatalf("compile js: %v", err)
	}
	yamlGraph, err := kernel.CompileYAML([]byte(workflowYAML))
	if err != nil {
		t.Fatalf("compile yaml: %v", err)
	}

	jsOut, jsLog := runToCompletion(t, "js", jsGraph)
	yamlOut, yamlLog := runToCompletion(t, "yaml", yamlGraph)

	if !reflect.DeepEqual(jsOut, yamlOut) {
		t.Fatalf("outputs differ:\njs   %#v\nyaml %#v", jsOut, yamlOut)
	}
	wantFinal := map[string]any{"summary": "11/approved"}
	if !reflect.DeepEqual(jsOut["final"], wantFinal) {
		t.Fatalf("final output %#v, want %#v", jsOut["final"], wantFinal)
	}

	// same steps executed (parallel siblings may complete in either order,
	// so compare the sorted logs, then pin the sequential ordering)
	sortedJS := append([]string(nil), jsLog...)
	sortedYAML := append([]string(nil), yamlLog...)
	sort.Strings(sortedJS)
	sort.Strings(sortedYAML)
	if !reflect.DeepEqual(sortedJS, sortedYAML) {
		t.Fatalf("executed step sets differ:\njs   %v\nyaml %v", jsLog, yamlLog)
	}
	for _, log := range [][]string{jsLog, yamlLog} {
		idx := map[string]int{}
		for i, id := range log {
			idx[id] = i
		}
		order := [][2]string{
			{"fetch", "classify"},
			{"classify", "upper"}, {"classify", "count"},
			{"upper", "notify"}, {"count", "notify"},
			{"notify", "proc[0]"}, {"proc[0]", "proc[1]"},
			{"proc[1]", "gate"}, {"gate", "final"},
		}
		for _, p := range order {
			if idx[p[0]] >= idx[p[1]] {
				t.Errorf("log %v: %q should complete before %q", log, p[0], p[1])
			}
		}
	}
}

// ---------- goja eval cost ----------

func TestGojaEvalTime(t *testing.T) {
	const n = 20
	var total time.Duration
	var first time.Duration
	for i := 0; i < n; i++ {
		_, d, err := CompileJS(workflowJS)
		if err != nil {
			t.Fatalf("compile js: %v", err)
		}
		if i == 0 {
			first = d
		}
		total += d
	}
	avg := total / n
	t.Logf("goja compile of workflow.js: first=%v avg-of-%d=%v (fresh VM each time)", first, n, avg)
	if avg > 100*time.Millisecond {
		t.Errorf("goja eval averaged %v — above the 100ms negligibility bar", avg)
	}
}
