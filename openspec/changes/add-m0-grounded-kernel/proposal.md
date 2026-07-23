# Proposal: add-m0-grounded-kernel

## Why

ADR 0001 (Accepted) decision 10 defines M0 — the grounded kernel: the minimum platform
that turns "an agent is a folder" into a running, grounded, servable, persisted, and
schedulable reality on top of toolnexus. ADR 0002 (Accepted) proved every risky seam in
11 green spikes (S1–S11); nothing remains to de-risk, so M0 moves to spec + build now.

## What Changes

- **Agent-folder discovery + compiler**: `agents/<name>/` folders (`agent.yaml` +
  `SOUL.md` + `skills/` + `docs/` + `wiki/`) compile into toolnexus `agents.Spec` via
  `agents.ComposeSoul` + `agents.New` (S2 pattern, no fork). Hot reload in dev mode.
- **Platform server**: wraps (never replaces) toolnexus `Toolkit.Serve`; stdlib
  `net/http` REST+SSE — agents list/get, chat/run with resumable SSE streaming (S10
  ring-buffer pattern), runs history; A2A/MCP passthrough; token-auth seam with scopes +
  per-agent ACLs (S11 shapes).
- **Grounding adapters** (`GroundingSource` family): ctx-optimize CLI wrapper tool
  (codebase facts), citenexus folder-mode tool (cite-or-abstain over `docs/`), and the
  deterministic verifier gate (S4) — annotate mode by default, applied at the platform's
  Run boundary (AfterLLM is observe-only upstream; gating stays in our code).
- **SQLite store** (`modernc.org/sqlite`, pure Go): one database, domain partitions —
  conversations (implements toolnexus `ConversationStore`), stored-agents, runs, scores.
- **Basic scheduler**: `schedule:` cron entries in `agent.yaml` + an agent-callable
  `cron` tool (agents create their own jobs at runtime); schedules stored durably
  (S3/S8 SQLite patterns); ticks delivered as fresh turns.
- **CLI verbs**: `init` (scaffold a project + example agent), `dev` (serve + hot
  reload), `serve` (production server), `run` (one-shot agent run, `--json`).

## Capabilities

### New Capabilities
- `agent-folders`: discovery and compilation of agent folders into runnable toolnexus
  agents, including hot reload in dev.
- `platform-server`: REST+SSE HTTP API over registered agents/runs, resumable run
  streaming, A2A/MCP passthrough, token auth with scopes and per-agent ACLs.
- `grounding`: grounding adapter family — ctx-optimize tool, citenexus folder tool,
  deterministic verifier gate at the Run boundary (annotate default).
- `store`: SQLite persistence with domain partitions (conversations, stored-agents,
  runs, scores) implementing the toolnexus store seams.
- `scheduler`: durable cron scheduling from manifests plus the agent-callable cron
  tool.
- `cli`: the `agentic-nexus` CLI verbs init / dev / serve / run.

### Modified Capabilities
(none — `openspec/specs/` is empty; this is the first change)

## Impact

- New code: `internal/` packages (manifest, runtime, server, grounding, store,
  scheduler) + `cmd/agentic-nexus` CLI. No public Go library surface (ADR 0001
  decision 9): the HTTP API is the contract.
- New dependencies (each justified):
  - `github.com/muthuishere/toolnexus/golang` — the agent runtime we build ON (ADR
    0001 context); local `replace` until a published tag works.
  - `github.com/muthuishere/citenexus/golang` — cite-or-abstain retrieval + the
    deterministic gate (ADR 0001 decision 4); local `replace` likewise.
  - `gopkg.in/yaml.v3` — agent.yaml parsing (already a toolnexus transitive dep).
  - `modernc.org/sqlite` — pure-Go SQLite, keeps the single-static-binary promise
    (ADR 0001 decision 5); proven in S3/S7/S8.
  - `github.com/robfig/cron/v3` — cron expression parsing only (schedule computation
    is deterministic, widely used, zero transitive deps). Alternative was hand-rolling
    a cron parser; rejected as undifferentiated risk.
- ctx-optimize is shelled out to as a CLI (not linked) — no dependency; absent binary
  degrades to a clear tool error.
- All toolnexus contact stays inside `internal/runtime` (single choke point,
  ADR 0001 consequences).

References: ADR 0001 (decisions 2, 3, 4, 5, 7, 10 + Standing principle), ADR 0002
(auth/enrollment shapes), spikes S2, S3, S4, S8, S10, S11.
