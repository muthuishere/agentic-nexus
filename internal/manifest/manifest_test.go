package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeManifest(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadTable(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr string
		check   func(t *testing.T, m *Manifest)
	}{
		{
			name: "full manifest",
			yaml: `
name: support-bot
does: Answers support tickets
model:
  provider: anthropic
  name: claude-x
budget:
  maxTurns: 8
grounding:
  docs: true
  code: /repo
  verify: refuse
schedule:
  - cron: "0 9 * * *"
    prompt: Daily digest
tools:
  cron: true
`,
			check: func(t *testing.T, m *Manifest) {
				if m.Name != "support-bot" || m.Does != "Answers support tickets" {
					t.Fatalf("identity: %+v", m)
				}
				if m.Model.Provider != "anthropic" || m.Model.Name != "claude-x" {
					t.Fatalf("model: %+v", m.Model)
				}
				if m.Budget.MaxTurns != 8 {
					t.Fatalf("budget: %+v", m.Budget)
				}
				if !m.Grounding.Docs || m.Grounding.Code != "/repo" || m.Grounding.Verify != VerifyRefuse {
					t.Fatalf("grounding: %+v", m.Grounding)
				}
				if len(m.Schedule) != 1 || m.Schedule[0].Cron != "0 9 * * *" || m.Schedule[0].Prompt != "Daily digest" {
					t.Fatalf("schedule: %+v", m.Schedule)
				}
				if !m.Tools.Cron {
					t.Fatalf("tools: %+v", m.Tools)
				}
			},
		},
		{
			name: "name defaults to folder",
			yaml: "does: something\n",
			check: func(t *testing.T, m *Manifest) {
				if m.Name == "" {
					t.Fatal("name not defaulted")
				}
			},
		},
		{
			name: "verify defaults to annotate when docs on",
			yaml: "does: x\ngrounding:\n  docs: true\n",
			check: func(t *testing.T, m *Manifest) {
				if m.Grounding.Verify != VerifyAnnotate {
					t.Fatalf("verify default: %q", m.Grounding.Verify)
				}
			},
		},
		{
			name: "verify defaults to off without grounding",
			yaml: "does: x\n",
			check: func(t *testing.T, m *Manifest) {
				if m.Grounding.Verify != VerifyOff {
					t.Fatalf("verify default: %q", m.Grounding.Verify)
				}
			},
		},
		{
			name: "manage list",
			yaml: "does: x\nmanage: [agents, skills, wiki]\n",
			check: func(t *testing.T, m *Manifest) {
				if len(m.Manage) != 3 {
					t.Fatalf("manage: %+v", m.Manage)
				}
				for _, c := range []ManageCapability{ManageAgents, ManageSkills, ManageWiki} {
					if !m.Manages(c) {
						t.Fatalf("Manages(%q) false: %+v", c, m.Manage)
					}
				}
			},
		},
		{
			name: "manage absent means nothing managed",
			yaml: "does: x\n",
			check: func(t *testing.T, m *Manifest) {
				if len(m.Manage) != 0 {
					t.Fatalf("manage: %+v", m.Manage)
				}
				for _, c := range []ManageCapability{ManageAgents, ManageSkills, ManageWiki} {
					if m.Manages(c) {
						t.Fatalf("Manages(%q) true with no manage key", c)
					}
				}
			},
		},
		{name: "unknown manage capability", yaml: "does: x\nmanage: [everything]\n", wantErr: "manage"},
		{name: "duplicate manage capability", yaml: "does: x\nmanage: [wiki, wiki]\n", wantErr: "manage"},
		{name: "missing does", yaml: "name: x\n", wantErr: "does"},
		{name: "unknown top-level key", yaml: "does: x\nbogus: 1\n", wantErr: "bogus"},
		{name: "bad verify mode", yaml: "does: x\ngrounding:\n  docs: true\n  verify: shout\n", wantErr: "verify"},
		{name: "bad provider", yaml: "does: x\nmodel:\n  provider: banana\n", wantErr: "provider"},
		{name: "schedule missing prompt", yaml: "does: x\nschedule:\n  - cron: '* * * * *'\n", wantErr: "prompt"},
		{name: "schedule bad cron", yaml: "does: x\nschedule:\n  - cron: 'not a cron'\n    prompt: p\n", wantErr: "cron"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeManifest(t, tc.yaml)
			m, err := Load(dir)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			tc.check(t, m)
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(t.TempDir()); err == nil {
		t.Fatal("want error for missing agent.yaml")
	}
}

func TestHashChangesWithContent(t *testing.T) {
	d1 := writeManifest(t, "does: a\n")
	d2 := writeManifest(t, "does: b\n")
	m1, err := Load(d1)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := Load(d2)
	if err != nil {
		t.Fatal(err)
	}
	if m1.Hash == "" || m1.Hash == m2.Hash {
		t.Fatalf("hashes: %q vs %q", m1.Hash, m2.Hash)
	}
}
