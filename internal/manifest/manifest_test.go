package manifest

import (
	"encoding/json"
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
		{
			name: "managed ui",
			yaml: "does: x\nmanaged: ui\n",
			check: func(t *testing.T, m *Manifest) {
				if m.Managed != ManagedUI {
					t.Fatalf("managed: %q", m.Managed)
				}
				if m.CodeManaged() {
					t.Fatal("managed: ui must not be code-managed")
				}
				if !m.Editable() {
					t.Fatal("managed: ui must be editable")
				}
			},
		},
		{
			name: "managed code",
			yaml: "does: x\nmanaged: code\n",
			check: func(t *testing.T, m *Manifest) {
				if m.Managed != ManagedCode {
					t.Fatalf("managed: %q", m.Managed)
				}
				if !m.CodeManaged() {
					t.Fatal("managed: code must be code-managed")
				}
				if m.Editable() {
					t.Fatal("managed: code must not be editable")
				}
			},
		},
		{
			name: "managed absent means editable",
			yaml: "does: x\n",
			check: func(t *testing.T, m *Manifest) {
				if m.Managed != "" {
					t.Fatalf("absent managed must stay empty, got %q", m.Managed)
				}
				if m.CodeManaged() {
					t.Fatal("an absent managed key must not imply code ownership")
				}
				if !m.Editable() {
					t.Fatal("an absent managed key must be editable")
				}
			},
		},
		{name: "unknown managed value", yaml: "does: x\nmanaged: terraform\n", wantErr: "managed"},
		{name: "managed is case sensitive", yaml: "does: x\nmanaged: Code\n", wantErr: "managed"},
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

// ---- 7.5 folder-declared api: routes ----

func TestLoadAPIRoutes(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr string
		check   func(t *testing.T, m *Manifest)
	}{
		{
			name: "full route list",
			yaml: `
does: x
api:
  - path: /ask
    method: post
    agent: support
  - path: /triage
    workflow: triage
    auth: webhook
    secretEnv: NEXUS_HOOK_SECRET
    async: true
  - path: /status
    method: GET
    agent: support
    auth: public
    ratePerMinute: 30
`,
			check: func(t *testing.T, m *Manifest) {
				if len(m.API) != 3 {
					t.Fatalf("api: %+v", m.API)
				}
				if m.API[0].Method != "POST" {
					t.Fatalf("method not normalized: %+v", m.API[0])
				}
				if m.API[0].Auth != APIAuthToken {
					t.Fatalf("auth default: %+v", m.API[0])
				}
				if m.API[1].Auth != APIAuthWebhook || m.API[1].SecretEnv != "NEXUS_HOOK_SECRET" || !m.API[1].Async {
					t.Fatalf("webhook route: %+v", m.API[1])
				}
				if m.API[1].Method != "POST" {
					t.Fatalf("method default: %+v", m.API[1])
				}
				if m.API[2].Auth != APIAuthPublic || m.API[2].RatePerMinute != 30 {
					t.Fatalf("public route: %+v", m.API[2])
				}
			},
		},
		{
			name: "workflow resume route",
			yaml: "does: x\napi:\n  - {path: /approve, workflow: hitl, event: approval}\n",
			check: func(t *testing.T, m *Manifest) {
				if m.API[0].Event != "approval" || m.API[0].Workflow != "hitl" {
					t.Fatalf("resume route: %+v", m.API[0])
				}
			},
		},
		{name: "no api key", yaml: "does: x\n", check: func(t *testing.T, m *Manifest) {
			if len(m.API) != 0 {
				t.Fatalf("api: %+v", m.API)
			}
		}},
		{name: "missing path", yaml: "does: x\napi:\n  - {agent: a}\n", wantErr: "path"},
		{name: "relative path", yaml: "does: x\napi:\n  - {path: ask, agent: a}\n", wantErr: "path"},
		{name: "dot dot escape", yaml: "does: x\napi:\n  - {path: /../secret, agent: a}\n", wantErr: ".."},
		{name: "dot dot inside", yaml: "does: x\napi:\n  - {path: /a/../../b, agent: a}\n", wantErr: ".."},
		{name: "absolute url", yaml: "does: x\napi:\n  - {path: \"http://evil/x\", agent: a}\n", wantErr: "path"},
		{name: "double slash", yaml: "does: x\napi:\n  - {path: \"//evil\", agent: a}\n", wantErr: "path"},
		{name: "trailing slash", yaml: "does: x\napi:\n  - {path: /ask/, agent: a}\n", wantErr: "path"},
		{name: "wildcard pattern", yaml: "does: x\napi:\n  - {path: \"/ask/{id}\", agent: a}\n", wantErr: "path"},
		{name: "no target", yaml: "does: x\napi:\n  - {path: /ask}\n", wantErr: "agent"},
		{name: "two targets", yaml: "does: x\napi:\n  - {path: /ask, agent: a, workflow: w}\n", wantErr: "exactly one"},
		{name: "bad method", yaml: "does: x\napi:\n  - {path: /ask, method: TRACE, agent: a}\n", wantErr: "method"},
		{name: "bad auth", yaml: "does: x\napi:\n  - {path: /ask, agent: a, auth: none}\n", wantErr: "auth"},
		{name: "webhook without secret env", yaml: "does: x\napi:\n  - {path: /ask, agent: a, auth: webhook}\n", wantErr: "secretEnv"},
		{name: "secret env on token route", yaml: "does: x\napi:\n  - {path: /ask, agent: a, secretEnv: NEXUS_HOOK_SECRET}\n", wantErr: "secretEnv"},
		{name: "secret env is a name not a value", yaml: "does: x\napi:\n  - {path: /ask, agent: a, auth: webhook, secretEnv: \"not a name\"}\n", wantErr: "secretEnv"},
		{name: "rate on token route", yaml: "does: x\napi:\n  - {path: /ask, agent: a, ratePerMinute: 10}\n", wantErr: "ratePerMinute"},
		{name: "negative rate", yaml: "does: x\napi:\n  - {path: /ask, agent: a, auth: public, ratePerMinute: -1}\n", wantErr: "ratePerMinute"},
		{name: "event without workflow", yaml: "does: x\napi:\n  - {path: /ask, agent: a, event: approval}\n", wantErr: "event"},
		{name: "duplicate route", yaml: "does: x\napi:\n  - {path: /ask, agent: a}\n  - {path: /ask, method: POST, agent: a}\n", wantErr: "duplicate"},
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

// TestPublicAPITypesHaveJSONTags: manifest types cross the HTTP API (the agent
// detail route returns the schedule), so their JSON shape is a public contract.
// Without json tags Go marshals Go field names — the API returned {"Cron":…},
// which an SDK would then have to encode as a permanent wart.
func TestPublicAPITypesHaveJSONTags(t *testing.T) {
	raw, err := json.Marshal(ScheduleEntry{Cron: "*/5 * * * *", Prompt: "tick"})
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, `"cron"`) || !strings.Contains(got, `"prompt"`) {
		t.Fatalf("schedule entry must marshal with lower-case keys, got %s", got)
	}
	if strings.Contains(got, `"Cron"`) {
		t.Fatalf("Go field names leaked into the API shape: %s", got)
	}
}
