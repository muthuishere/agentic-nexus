package cli

import (
	"fmt"
	"os"
	"path/filepath"
)

const scaffoldConfig = `# agentic-nexus project config. Every value is optional — the defaults below
# are what the platform uses when the key is absent (flags and NEXUS_* env win).
agents: agents
db: .nexus/nexus.db
host: 127.0.0.1
port: 4321

provider:
  base_url: https://api.openai.com/v1
  # NAME of the environment variable holding the key — never the key itself.
  api_key_env: OPENAI_API_KEY

# Enterprise hub (optional — a project with no hub: block is fully local).
# "agentic-nexus join <hub-url>" fills url/node in and stores the per-node token
# in token_file (mode 0600). enroll_secret_env is the NAME of the variable
# holding the shared enrollment secret — never the secret itself.
# hub:
#   url: https://nexus.corp
#   node: my-laptop
#   enroll_secret_env: NEXUS_ENROLL_SECRET
#   token_file: .nexus/hub.json

# serve mode requires at least one token; values come from the environment.
# tokens:
#   - env: NEXUS_TOKEN_CI
#     tenant: default
#     scopes: [read, run]
#     agents: ["*"]
#     # LLM-gateway policy for this token (hub mode only). An absent models:
#     # list FAILS CLOSED — the token cannot call the gateway at all.
#     models: ["gpt-4o-mini"]
#     cache_ttl: 5m
#     budget_usd: 10
#     budget_window: 24h

# Hub mode: serve enrollment, the fleet view and the LLM gateway for other nodes.
# hub_mode: true
# enroll_secrets:
#   - env: NEXUS_ENROLL_SECRET     # NAME of the variable, never the secret
#     tenant: default
# gateway:
#   enabled: true
#   anthropic_base_url: https://api.anthropic.com/v1
#   anthropic_api_key_env: ANTHROPIC_API_KEY
`

const scaffoldAgent = `# An agent is a folder (ADR 0001 decision 2). This one is grounded in its own
# docs/ folder and its answers are checked against that evidence.
does: answers questions using only the documents in this agent's docs/ folder
model:
  name: gpt-4o-mini
grounding:
  docs: true
  verify: annotate
budget:
  maxTurns: 6
`

const scaffoldSoul = `# Example agent

You answer from the provided documents only.

- Search the docs before answering; quote what you find.
- If the documents do not contain the answer, say so plainly instead of guessing.
- Be brief.
`

const scaffoldDoc = `# Example knowledge

The agentic-nexus example agent is grounded: it answers from this folder, and
every answer is checked against the passages it retrieved. Replace this file
with your own documents (markdown, text) and the agent is yours.

To reset your password, open Settings and click Reset Password.
`

// initProject scaffolds nexus.yaml + agents/example/. It never overwrites.
func (a *App) initProject(args []string) error {
	fs, _, err := a.flags("init", args)
	if err != nil {
		return err
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := a.Dir
	if fs.NArg() > 0 {
		if target := fs.Arg(0); filepath.IsAbs(target) {
			dir = target
		} else {
			dir = filepath.Join(a.Dir, target)
		}
	}

	files := []struct{ path, content string }{
		{filepath.Join(dir, ConfigFileName), scaffoldConfig},
		{filepath.Join(dir, "agents", "example", "agent.yaml"), scaffoldAgent},
		{filepath.Join(dir, "agents", "example", "SOUL.md"), scaffoldSoul},
		{filepath.Join(dir, "agents", "example", "docs", "example.md"), scaffoldDoc},
	}

	// Refuse as a whole before writing anything: a half-scaffolded project is
	// worse than a refusal.
	for _, f := range files {
		if _, err := os.Stat(f.path); err == nil {
			rel, _ := filepath.Rel(dir, f.path)
			return fmt.Errorf("%s already exists in %s — nothing written", rel, dir)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(f.path, []byte(f.content), 0o644); err != nil {
			return err
		}
	}

	fmt.Fprintf(a.Stdout, "scaffolded agentic-nexus project in %s\n", dir)
	fmt.Fprintln(a.Stdout, "  nexus.yaml")
	fmt.Fprintln(a.Stdout, "  agents/example/{agent.yaml,SOUL.md,docs/}")
	fmt.Fprintln(a.Stdout, "\nnext: agentic-nexus dev   (then open the API on http://127.0.0.1:4321)")
	return nil
}
