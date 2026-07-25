package selfext

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// operator builds a project with NO manager agent and an operator session over
// it — the shape the HTTP write routes use: authorization happened at the
// platform's write scope, so the session carries no `manage:` capabilities.
func operator(t *testing.T) (root string, mgr *Manager, s *Session) {
	t.Helper()
	root, mgr, _ = project(t, "")
	return root, mgr, mgr.OperatorSession("token-abc", "req-1")
}

func TestOperatorSessionCreatesAndEditsAgentFolders(t *testing.T) {
	root, _, s := operator(t)

	mut, err := s.CreateAgent("triage", "does: triages incoming tickets\nmanaged: ui\n")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if mut.Path != "agents/triage/agent.yaml" {
		t.Fatalf("path: %q", mut.Path)
	}
	if mut.Kind != "agent_create" || mut.RunID != "req-1" || mut.Agent != "token-abc" {
		t.Fatalf("mutation provenance: %+v", mut)
	}
	if mut.Diff == "" {
		t.Fatal("no diff recorded")
	}
	// The folder is REAL: the file is on disk where discovery will find it.
	onDisk, err := os.ReadFile(filepath.Join(root, "agents", "triage", "agent.yaml"))
	if err != nil {
		t.Fatalf("agent folder not written: %v", err)
	}
	if !strings.Contains(string(onDisk), "triages incoming tickets") {
		t.Fatalf("file content: %q", onDisk)
	}

	// Editing replaces the manifest.
	if _, err := s.EditAgent("triage", "does: triages and routes tickets\nmanaged: ui\n"); err != nil {
		t.Fatalf("edit: %v", err)
	}
	onDisk, _ = os.ReadFile(filepath.Join(root, "agents", "triage", "agent.yaml"))
	if !strings.Contains(string(onDisk), "triages and routes tickets") {
		t.Fatalf("edit did not apply: %q", onDisk)
	}
	if len(s.Mutations()) != 2 {
		t.Fatalf("mutations recorded: %+v", s.Mutations())
	}
}

// TestOperatorRefusalsAreClassified is what lets the HTTP layer pick a status
// code with a switch instead of matching strings.
func TestOperatorRefusalsAreClassified(t *testing.T) {
	root, mgr, s := operator(t)
	writeAgent(t, filepath.Join(root, "agents"), "owned", "does: owned by the repo\nmanaged: code\n")
	writeAgent(t, filepath.Join(root, "agents"), "editable", "does: editable\n")
	writeAgent(t, filepath.Join(root, "agents"), "broken", "does:\n  - not a string\n")
	_ = mgr

	cases := []struct {
		name string
		run  func() error
		want Reason
	}{
		{"create an existing agent", func() error {
			_, err := s.CreateAgent("editable", "does: x\n")
			return err
		}, ReasonExists},
		{"edit a missing agent", func() error {
			_, err := s.EditAgent("ghost", "does: x\n")
			return err
		}, ReasonNotFound},
		{"edit a code-managed agent", func() error {
			_, err := s.EditAgent("owned", "does: hijacked\n")
			return err
		}, ReasonCodeManaged},
		{"skill into a code-managed agent", func() error {
			_, err := s.WriteSkill("owned", "greet/SKILL.md", "# hi\n")
			return err
		}, ReasonCodeManaged},
		{"invalid manifest", func() error {
			_, err := s.CreateAgent("nodoes", "name: nodoes\n")
			return err
		}, ReasonInvalid},
		{"unknown managed value", func() error {
			_, err := s.CreateAgent("weird", "does: x\nmanaged: terraform\n")
			return err
		}, ReasonInvalid},
		{"empty manifest", func() error {
			_, err := s.CreateAgent("empty", "")
			return err
		}, ReasonInvalid},
		{"traversal in the name", func() error {
			_, err := s.CreateAgent("../escape", "does: x\n")
			return err
		}, ReasonInvalid},
		{"hidden name", func() error {
			_, err := s.CreateAgent(".git", "does: x\n")
			return err
		}, ReasonInvalid},
		{"no change", func() error {
			_, err := s.EditAgent("editable", "does: editable\n")
			return err
		}, ReasonNoChange},
		{"a folder that does not parse is fixable, not protected", func() error {
			_, err := s.EditAgent("broken", "does: repaired\n")
			return err
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("want success, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want reason %q, got no error", tc.want)
			}
			if got := ReasonOf(err); got != tc.want {
				t.Fatalf("reason = %q, want %q (%v)", got, tc.want, err)
			}
		})
	}

	// The code-managed folder is untouched on disk — refusal means refusal.
	raw, err := os.ReadFile(filepath.Join(root, "agents", "owned", "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "owned by the repo") {
		t.Fatalf("code-managed folder was modified: %q", raw)
	}
}

// TestUnclassifiedErrorIsInternal: an error this package did not classify must
// never look like a caller mistake.
func TestUnclassifiedErrorIsInternal(t *testing.T) {
	if got := ReasonOf(os.ErrPermission); got != ReasonInternal {
		t.Fatalf("reason = %q, want %q", got, ReasonInternal)
	}
	if got := ReasonOf(nil); got != "" {
		t.Fatalf("nil error reason = %q", got)
	}
}

// TestAgentToolsInheritTheCodeManagedGuard: the guard lives in the pipeline, so
// a managing AGENT cannot rewrite a code-owned folder either.
func TestAgentToolsInheritTheCodeManagedGuard(t *testing.T) {
	root, mgr, m := project(t, "manage: [agents, skills]\n")
	writeAgent(t, filepath.Join(root, "agents"), "owned", "does: owned by the repo\nmanaged: code\n")
	s := mgr.Session(m, "run-1")

	res := call(t, findTool(t, s.Tools(), "agent_edit"), map[string]any{
		"name": "owned", "manifest": "does: hijacked\n",
	})
	if !res.IsError || !strings.Contains(res.Output, "managed: code") {
		t.Fatalf("agent_edit on a code-managed folder: %+v", res)
	}
	res = call(t, findTool(t, s.Tools(), "skill_write"), map[string]any{
		"agent": "owned", "path": "greet/SKILL.md", "content": "# hi\n",
	})
	if !res.IsError || !strings.Contains(res.Output, "managed: code") {
		t.Fatalf("skill_write into a code-managed folder: %+v", res)
	}
}
