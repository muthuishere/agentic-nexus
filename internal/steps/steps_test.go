package steps

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fmt"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
	"os"
	"path/filepath"
)

func TestHTTPStep(t *testing.T) {
	var gotMethod, gotBody, gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotHeader = r.Method, r.Header.Get("X-Test")
		buf := make([]byte, r.ContentLength)
		if r.ContentLength > 0 {
			r.Body.Read(buf)
			gotBody = string(buf)
		}
		switch r.URL.Path {
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true,"n":2}`))
		case "/boom":
			http.Error(w, "nope", http.StatusInternalServerError)
		default:
			w.Write([]byte("plain"))
		}
	}))
	t.Cleanup(srv.Close)
	r := &Runner{HTTP: srv.Client()}
	ctx := context.Background()

	t.Run("json response is parsed and raw body kept", func(t *testing.T) {
		out, err := r.Invoke(ctx, workflow.KindHTTP, "", map[string]any{"url": srv.URL + "/json"})
		if err != nil {
			t.Fatal(err)
		}
		if out["status"] != 200 || !strings.Contains(out["body"].(string), `"ok":true`) {
			t.Fatalf("out = %#v", out)
		}
		parsed, ok := out["json"].(map[string]any)
		if !ok || parsed["n"] != float64(2) {
			t.Fatalf("json not parsed: %#v", out["json"])
		}
	})

	t.Run("method, body and headers are sent", func(t *testing.T) {
		_, err := r.Invoke(ctx, workflow.KindHTTP, "", map[string]any{
			"url":     srv.URL + "/plain",
			"method":  "post",
			"body":    map[string]any{"a": 1},
			"headers": map[string]any{"X-Test": "yes"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if gotMethod != "POST" || gotHeader != "yes" || !strings.Contains(gotBody, `"a":1`) {
			t.Fatalf("method=%q header=%q body=%q", gotMethod, gotHeader, gotBody)
		}
	})

	t.Run("non-2xx is a step failure", func(t *testing.T) {
		// A failed HTTP call must surface as an error so the step's retry or
		// continue policy can act on it.
		if _, err := r.Invoke(ctx, workflow.KindHTTP, "", map[string]any{"url": srv.URL + "/boom"}); err == nil {
			t.Fatal("want an error for a 500 response")
		}
	})

	t.Run("url is required", func(t *testing.T) {
		if _, err := r.Invoke(ctx, workflow.KindHTTP, "", map[string]any{}); err == nil {
			t.Fatal("want an error when url is missing")
		}
	})
}

func TestUnavailableDependenciesFailCleanly(t *testing.T) {
	// A zero-value Runner must explain itself, not panic — this is what a
	// context missing agents or workflows looks like.
	r := &Runner{}
	tests := []struct {
		kind   workflow.StepKind
		target string
		in     map[string]any
	}{
		{workflow.KindAgent, "support", map[string]any{"prompt": "hi"}},
		{workflow.KindTool, "support.cron_list", nil},
		{workflow.KindWorkflow, "other", nil},
		{workflow.StepKind("nonsense"), "", nil},
	}
	for _, tc := range tests {
		t.Run(string(tc.kind), func(t *testing.T) {
			if _, err := r.Invoke(context.Background(), tc.kind, tc.target, tc.in); err == nil {
				t.Fatal("want an error, got none")
			}
		})
	}
}

func TestToolTargetMustNameAnAgent(t *testing.T) {
	r := &Runner{}
	if _, err := r.Invoke(context.Background(), workflow.KindTool, "cron_list", nil); err == nil ||
		!strings.Contains(err.Error(), "<agent>.<tool>") {
		t.Fatalf("err = %v", err)
	}
}

func TestSubWorkflowNestingIsBounded(t *testing.T) {
	// A workflow calling another that calls back is legal per file, but must not
	// recurse without limit. (Direct self-reference is rejected at compile time;
	// this is the mutual case.)
	a, err := workflow.CompileYAML([]byte("name: a\nflow:\n  - {id: s, uses: \"workflow:b\"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := workflow.CompileYAML([]byte("name: b\nflow:\n  - {id: s, uses: \"workflow:a\"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	reg := &workflow.Registry{}
	reg.Add(a, "a.yaml")
	reg.Add(b, "b.yaml")

	ids := 0
	r := &Runner{Workflows: reg, MaxDepth: 3, NewRunID: func() string {
		ids++
		return "sub-" + string(rune('a'+ids))
	}}
	engine := workflow.NewEngine(newMemStore(), r.Invoke)
	r.Engine = engine

	_, err = engine.Start(context.Background(), a, "root", nil)
	if err == nil || !strings.Contains(err.Error(), "nesting exceeded") {
		t.Fatalf("want a nesting-bound error, got %v", err)
	}
}

// memStore is a minimal workflow.Store for the sub-workflow test.
type memStore struct {
	runs  map[string]string
	steps map[string]map[string]workflow.StepState
}

func newMemStore() *memStore {
	return &memStore{runs: map[string]string{}, steps: map[string]map[string]workflow.StepState{}}
}

func (m *memStore) CreateRun(runID, name string, _ map[string]any) error {
	m.runs[runID] = name
	m.steps[runID] = map[string]workflow.StepState{}
	return nil
}

func (m *memStore) GetRun(runID string) (string, workflow.RunStatus, map[string]any, error) {
	name, ok := m.runs[runID]
	if !ok {
		return "", "", nil, errNoRun
	}
	return name, workflow.RunRunning, nil, nil
}

func (m *memStore) SetRunStatus(string, workflow.RunStatus) error { return nil }

func (m *memStore) SetStep(runID, stepID string, status workflow.StepStatus, out map[string]any, _ workflow.StepMeta) error {
	if m.steps[runID] == nil {
		m.steps[runID] = map[string]workflow.StepState{}
	}
	m.steps[runID][stepID] = workflow.StepState{Status: status, Output: out}
	return nil
}

func (m *memStore) LoadSteps(runID string) (map[string]workflow.StepState, error) {
	return m.steps[runID], nil
}

func (m *memStore) PutEvent(string, string, map[string]any) error { return nil }

func (m *memStore) GetEvent(string, string) (map[string]any, bool, error) { return nil, false, nil }

var errNoRun = errors.New("no such run")

func TestFileStep(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "diff.patch"), []byte("--- a\n+++ b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "data.json"), []byte(`{"n":3}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// A secret living outside the project, and a symlink pointing at it.
	outside := t.TempDir()
	secretPath := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("NOT-A-REAL-SECRET-VALUE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretPath, filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}

	r := &Runner{Root: root}
	ctx := context.Background()

	t.Run("reads a file and parses json", func(t *testing.T) {
		out, err := r.Invoke(ctx, workflow.KindFile, "", map[string]any{"path": "diff.patch"})
		if err != nil {
			t.Fatal(err)
		}
		if out["text"] != "--- a\n+++ b\n" || out["answer"] != out["text"] || out["bytes"] != 12 {
			t.Fatalf("out = %#v", out)
		}
		out, err = r.Invoke(ctx, workflow.KindFile, "", map[string]any{"path": "sub/data.json"})
		if err != nil {
			t.Fatal(err)
		}
		parsed, ok := out["json"].(map[string]any)
		if !ok || parsed["n"] != float64(3) {
			t.Fatalf("json = %#v", out["json"])
		}
	})

	t.Run("path escapes are refused", func(t *testing.T) {
		// Each of these would otherwise turn a workflow file into a
		// file-disclosure primitive.
		cases := []struct{ name, path string }{
			{"parent traversal", "../" + filepath.Base(outside) + "/secret.txt"},
			{"absolute path", secretPath},
			{"home relative", "~/.ssh/id_rsa"},
			{"symlink out of the project", "link.txt"},
			{"empty", ""},
			{"directory", "sub"},
			{"missing", "nope.txt"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				out, err := r.Invoke(ctx, workflow.KindFile, "", map[string]any{"path": tc.path})
				if err == nil {
					t.Fatalf("want a refusal, read %#v", out)
				}
				if out != nil && strings.Contains(fmt.Sprint(out), "NOT-A-REAL-SECRET-VALUE") {
					t.Fatal("outside content leaked into the step output")
				}
			})
		}
	})

	t.Run("size limit", func(t *testing.T) {
		big := &Runner{Root: root, MaxFileBytes: 4}
		if _, err := big.Invoke(ctx, workflow.KindFile, "", map[string]any{"path": "diff.patch"}); err == nil {
			t.Fatal("want an over-limit error")
		}
	})

	t.Run("no root configured means no file access", func(t *testing.T) {
		// The capability must be granted explicitly, not assumed.
		bare := &Runner{}
		if _, err := bare.Invoke(ctx, workflow.KindFile, "", map[string]any{"path": "diff.patch"}); err == nil {
			t.Fatal("a Runner without Root must refuse file steps")
		}
	})
}

func TestEvidenceFromAcceptsEveryShapeAPriorStepProduces(t *testing.T) {
	tests := []struct {
		name  string
		in    any
		want  int
		first string
	}{
		{"nil", nil, 0, ""},
		{"empty string", "", 0, ""},
		{"string", "a diff", 1, "step-input"},
		{"list of strings", []any{"one", "", "two"}, 2, "step-input"},
		{
			name:  "list of source/text objects (an agent step's sources)",
			in:    []any{map[string]any{"source": "faq.md", "text": "hello"}, map[string]any{"text": "no source"}},
			want:  2,
			first: "faq.md",
		},
		{"objects without text are skipped", []any{map[string]any{"source": "x"}}, 0, ""},
		{"unsupported shape", 42, 0, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := evidenceFrom(tc.in)
			if len(got) != tc.want {
				t.Fatalf("got %d passages, want %d: %+v", len(got), tc.want, got)
			}
			if tc.want > 0 && got[0].Source != tc.first {
				t.Fatalf("first source = %q, want %q", got[0].Source, tc.first)
			}
		})
	}
}
