package workflow

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

const goodYAML = `
name: review
defs:
  lint:
    uses: agent:linter
    with: {prompt: "lint ${item}"}
  notify:
    uses: http
    with: {url: "https://example.invalid/hook"}
flow:
  - id: fetch
    uses: http
    with: {url: "https://example.invalid/pr"}
  - id: triage
    uses: agent:triage
    with: {prompt: "${steps.fetch.output.body}"}
    verify: annotate
    on_error: retry
    retries: 2
  - foreach: {items: "steps.fetch.output.files", step: lint}
  - parallel: [lint, notify]
  - branch:
      - if: {ref: "steps.triage.output.kind", equals: bug}
        then: notify
  - id: gate
    wait: approval
`

// ---- 2.1 / 2.2 graph model, strict decode, validation ----

func TestCompileYAMLAcceptsTheFullFlowVocabulary(t *testing.T) {
	g, err := CompileYAML([]byte(goodYAML))
	if err != nil {
		t.Fatal(err)
	}
	if g.Name != "review" || len(g.Flow) != 6 || len(g.Defs) != 2 {
		t.Fatalf("graph = %+v", g)
	}
	if kind, target := g.Flow[1].Step().Kind(); kind != KindAgent || target != "triage" {
		t.Fatalf("kind/target = %v/%v", kind, target)
	}
	if g.Flow[1].Verify != manifest.VerifyAnnotate || g.Flow[1].OnError != PolicyRetry || g.Flow[1].Retries != 2 {
		t.Fatalf("step options lost: %+v", g.Flow[1])
	}
	if g.Flow[5].Wait != "approval" {
		t.Fatalf("wait node = %+v", g.Flow[5])
	}
}

func TestCompileYAMLRejectsBadGraphs(t *testing.T) {
	tests := []struct {
		name, src, want string
	}{
		{"no name", "flow:\n  - id: a\n    uses: http\n", "name is required"},
		{"no flow", "name: w\n", "no flow"},
		{"unknown key", "name: w\nflwo: []\n", "field flwo not found"},
		{"two kinds", "name: w\nflow:\n  - id: a\n    uses: http\n    wait: x\n", "exactly one of"},
		{"no kind", "name: w\nflow:\n  - id: a\n", "exactly one of"},
		{"step without id", "name: w\nflow:\n  - uses: http\n", "needs an id"},
		{
			"duplicate id",
			"name: w\nflow:\n  - id: a\n    uses: http\n  - id: a\n    uses: http\n",
			`duplicate step id "a"`,
		},
		{
			"undefined parallel ref",
			"name: w\nflow:\n  - parallel: [nope]\n",
			`undefined step "nope"`,
		},
		{
			"undefined branch ref",
			"name: w\nflow:\n  - branch:\n      - if: {ref: x, equals: y}\n        then: nope\n",
			`undefined step "nope"`,
		},
		{
			"branch without ref",
			"name: w\ndefs:\n  a: {uses: http}\nflow:\n  - branch:\n      - if: {equals: y}\n        then: a\n",
			"needs an if.ref",
		},
		{
			"undefined foreach step",
			"name: w\nflow:\n  - foreach: {items: x, step: nope}\n",
			`undefined step "nope"`,
		},
		{
			"foreach without items",
			"name: w\ndefs:\n  a: {uses: http}\nflow:\n  - foreach: {step: a}\n",
			"items is required",
		},
		{"unknown step kind", "name: w\nflow:\n  - id: a\n    uses: magic:thing\n", "unknown step kind"},
		{"agent without target", "name: w\nflow:\n  - id: a\n    uses: agent\n", "needs a target"},
		{"http with target", "name: w\nflow:\n  - id: a\n    uses: http:thing\n", "takes no target"},
		{
			"self-recursive workflow",
			"name: w\nflow:\n  - id: a\n    uses: workflow:w\n",
			"runs itself (cycle)",
		},
		{
			"retry without count",
			"name: w\nflow:\n  - id: a\n    uses: http\n    on_error: retry\n",
			"retries >= 1",
		},
		{
			"retries without retry policy",
			"name: w\nflow:\n  - id: a\n    uses: http\n    retries: 3\n",
			"retries set without",
		},
		{"unknown on_error", "name: w\nflow:\n  - id: a\n    uses: http\n    on_error: explode\n", "unknown on_error"},
		{"unknown verify", "name: w\nflow:\n  - id: a\n    uses: http\n    verify: vibes\n", "unknown verify"},
		{"bad def", "name: w\ndefs:\n  a: {uses: nonsense}\nflow:\n  - parallel: [a]\n", "unknown step kind"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompileYAML([]byte(tc.src))
			if err == nil {
				t.Fatalf("want an error containing %q, got none", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestLoadFileChoosesTierAndDefaultsName(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "release.yaml")
	if err := os.WriteFile(yamlPath, []byte("flow:\n  - id: a\n    uses: http\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g, err := LoadFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if g.Name != "release" {
		t.Fatalf("name should default to the file name, got %q", g.Name)
	}

	jsPath := filepath.Join(dir, "review.js")
	if err := os.WriteFile(jsPath, []byte(`workflow("").step("a", "http", {})`), 0o644); err != nil {
		t.Fatal(err)
	}
	g, err = LoadFile(jsPath)
	if err != nil {
		t.Fatal(err)
	}
	if g.Name != "review" {
		t.Fatalf("js name should default to the file name, got %q", g.Name)
	}

	if err := os.WriteFile(filepath.Join(dir, "x.txt"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(filepath.Join(dir, "x.txt")); err == nil {
		t.Fatal("unsupported extension must fail")
	}
}

// ---- 2.3 ref resolution ----

func newScope() *Scope {
	return &Scope{
		Outputs: map[string]map[string]any{
			"fetch": {"body": "hello", "files": []any{"a.go", "b.go"}, "count": 2},
		},
		Input:  map[string]any{"pr": 42},
		Getenv: func(name string) string { return map[string]string{"TOKEN_NAME": "value-from-env"}[name] },
	}
}

func TestResolveWith(t *testing.T) {
	tests := []struct {
		name string
		with map[string]any
		want map[string]any
	}{
		{
			name: "whole-string ref keeps the raw type",
			with: map[string]any{"files": "${steps.fetch.output.files}", "n": "${steps.fetch.output.count}"},
			want: map[string]any{"files": []any{"a.go", "b.go"}, "n": 2},
		},
		{
			name: "embedded refs interpolate",
			with: map[string]any{"msg": "body=${steps.fetch.output.body} pr=${run.input.pr}"},
			want: map[string]any{"msg": "body=hello pr=42"},
		},
		{
			name: "nested maps and lists recurse",
			with: map[string]any{"o": map[string]any{"k": "${run.input.pr}"}, "l": []any{"${steps.fetch.output.body}"}},
			want: map[string]any{"o": map[string]any{"k": 42}, "l": []any{"hello"}},
		},
		{
			name: "literals pass through",
			with: map[string]any{"s": "plain", "b": true, "f": 1.5},
			want: map[string]any{"s": "plain", "b": true, "f": 1.5},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := newScope().ResolveWith(tc.with)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestResolveRejectsUnresolvableRefsInsteadOfEmptyString(t *testing.T) {
	tests := []struct {
		name, ref, want string
	}{
		{"unknown step", "${steps.nope.output.x}", "has no recorded output"},
		{"unknown output field", "${steps.fetch.output.nope}", "has no field"},
		{"malformed steps ref", "${steps.fetch.body}", "want steps.<id>.output.<field>"},
		{"unknown input field", "${run.input.nope}", "run input has no field"},
		{"malformed run ref", "${run.nope}", "want run.input.<field>"},
		{"item outside foreach", "${item}", "outside foreach"},
		{"unset env", "${env.NEXUS_DEFINITELY_UNSET}", "is not set"},
		{"malformed env ref", "${env}", "want env.<NAME>"},
		{"unknown root", "${nonsense.x}", "unsupported ref"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := newScope().ResolveWith(map[string]any{"k": tc.ref})
			if err == nil {
				t.Fatalf("want an error, got value %#v", got)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestForeachItemRefs(t *testing.T) {
	s := newScope()
	s.HasItem, s.Item = true, map[string]any{"path": "a.go"}
	got, err := s.ResolveWith(map[string]any{"p": "${item.path}", "whole": "${item}"})
	if err != nil {
		t.Fatal(err)
	}
	if got["p"] != "a.go" || !reflect.DeepEqual(got["whole"], map[string]any{"path": "a.go"}) {
		t.Fatalf("item refs = %#v", got)
	}

	s.Item = "scalar"
	if _, err := s.ResolveWith(map[string]any{"p": "${item.path}"}); err == nil {
		t.Fatal("field access on a scalar item must fail")
	}
}

// TestEnvRefsAreTrackedForRedaction is the secret-safety requirement: an env
// value may be USED as step input but its name must be recorded so the engine
// never writes the value into the durable step snapshot.
func TestEnvRefsAreTrackedForRedaction(t *testing.T) {
	s := newScope()
	got, err := s.ResolveWith(map[string]any{"auth": "Bearer ${env.TOKEN_NAME}"})
	if err != nil {
		t.Fatal(err)
	}
	if got["auth"] != "Bearer value-from-env" {
		t.Fatalf("env ref not resolved: %#v", got)
	}
	if !s.Redacted() || len(s.EnvUsed) != 1 || s.EnvUsed[0] != "TOKEN_NAME" {
		t.Fatalf("env use not tracked: redacted=%v used=%v", s.Redacted(), s.EnvUsed)
	}

	clean := newScope()
	if _, err := clean.ResolveWith(map[string]any{"k": "${run.input.pr}"}); err != nil {
		t.Fatal(err)
	}
	if clean.Redacted() {
		t.Fatal("a resolution with no env ref must not be marked redacted")
	}
}

// ---- 2.9 goja tier: same graph as yaml ----

func TestJSTierProducesTheSameGraphAsYAML(t *testing.T) {
	yamlSrc := `
name: review
defs:
  lint: {uses: "agent:linter", with: {prompt: "lint ${item}"}}
  notify: {uses: http, with: {url: "https://example.invalid/hook"}}
flow:
  - {id: fetch, uses: http, with: {url: "https://example.invalid/pr"}}
  - {id: triage, uses: "agent:triage", with: {prompt: "${steps.fetch.output.body}"}, verify: annotate, on_error: retry, retries: 2}
  - {foreach: {items: "steps.fetch.output.files", step: lint}}
  - {parallel: [lint, notify]}
  - {branch: [{if: {ref: "steps.triage.output.kind", equals: bug}, then: notify}]}
  - {id: gate, wait: approval}
`
	jsSrc := `
workflow("review")
  .def("lint", "agent:linter", {prompt: "lint ${item}"})
  .def("notify", "http", {url: "https://example.invalid/hook"})
  .step("fetch", "http", {url: "https://example.invalid/pr"})
  .then("triage", "agent:triage", {prompt: "${steps.fetch.output.body}"}, {verify: "annotate", on_error: "retry", retries: 2})
  .foreach("steps.fetch.output.files", "lint")
  .parallel("lint", "notify")
  .branch({ref: "steps.triage.output.kind", equals: "bug", then: "notify"})
  .wait("gate", "approval")
`
	fromYAML, err := CompileYAML([]byte(yamlSrc))
	if err != nil {
		t.Fatal(err)
	}
	fromJS, err := CompileJS([]byte(jsSrc), "unused")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromYAML, fromJS) {
		t.Fatalf("tiers diverged:\nyaml: %#v\njs:   %#v", fromYAML, fromJS)
	}
}

func TestJSTierIsSandboxedAndValidated(t *testing.T) {
	tests := []struct {
		name, src, want string
	}{
		{"no workflow call", `var x = 1;`, "never called workflow"},
		{"syntax error", `workflow("w").step(`, "eval workflow.js"},
		{"invalid graph still rejected", `workflow("w").step("a", "magic:x", {})`, "unknown step kind"},
		{"no filesystem binding", `workflow("w"); require("fs")`, "eval workflow.js"},
		{"no process binding", `workflow("w").step("a", process.env.HOME, {})`, "eval workflow.js"},
		{"no network binding", `workflow("w"); fetch("https://example.invalid")`, "eval workflow.js"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompileJS([]byte(tc.src), "w")
			if err == nil {
				t.Fatalf("want an error containing %q, got none", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}
