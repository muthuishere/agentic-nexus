# Design: add-m0-grounded-kernel

## Context

ADR 0001 fixed the architecture; ADR 0002's 11 spikes proved the seams. This design
turns spike shapes into production mechanism. toolnexus (Go, pre-1.0) supplies:
`agents.New(name, Spec)` + `Agent.Run(opts, prompt)`, `agents.ComposeSoul(dir)`,
`tn.CreateToolkit` (7 tool sources incl. `SkillsDir`, `ExtraTools`),
`Toolkit.Serve` (A2A + MCP inbound), `tn.ConversationStore`. citenexus supplies
zero-model folder retrieval and `gate.IsSupported` / `gate.HasRelevanceOverlap` /
`result.RefusalAnswer`.

Standing principle binds every choice: deterministic paths first, costs metered,
no interpreter on hot paths, single static binary.

## Goals / Non-Goals

**Goals:**
- A folder dropped into `agents/` is a live, grounded, servable agent.
- One binary: `agentic-nexus init | dev | serve | run`.
- REST+SSE API as the public contract; resumable streams; token auth seam.
- Zero-config persistence (SQLite file) and durable schedules.

**Non-Goals (later milestones):**
- Workflow engine, goja tier (M1). Hub mode / enrollment / LLM gateway (M1).
- React dashboard (M2). Evals/scorers beyond the deterministic gate (M3) — but the
  `scores` partition ships now so the gate has somewhere to write.
- Vector RAG (M3+). OTel (M1).

## Decisions

### D1 — Package layout (all `internal/`, ADR 0001 decision 9)

```
cmd/agentic-nexus/        CLI wiring only (flag parsing, verb dispatch)
internal/manifest/        agent.yaml schema + parse/validate (pure, no toolnexus)
internal/runtime/         ALL toolnexus contact: compile manifest → agents.Agent,
                          run turns, wire tools/skills — the single choke point
internal/discovery/       agents/ dir scan + fsnotify-free polling watcher (dev)
internal/server/          net/http REST+SSE, auth middleware, Toolkit.Serve mount
internal/stream/          S10 ring-buffer run streams (ported)
internal/authz/           S11 token/scope/ACL middleware (ported)
internal/grounding/       GroundingSource family: ctxoptimize, citenexus, verifier
internal/store/           SQLite composite store, domain partitions
internal/scheduler/       durable cron scheduler + cron tool
```

Watcher choice: polling (1s mtime scan) over fsnotify — zero new dep, dev-only path,
negligible cost at M0 scale. Revisit if agent counts grow.

### D2 — Manifest schema (v0)

```yaml
name: support-bot            # default: folder name
does: Answers support tickets  # REQUIRED (routing description)
model:
  provider: openai           # openai | anthropic (| hub later)
  name: gpt-4o-mini
budget:
  maxTurns: 8
grounding:                   # optional
  docs: true                 # citenexus over ./docs
  code: /path/to/repo        # ctx-optimize wrapper aimed at a repo
  verify: annotate           # off | annotate | refuse   (default annotate when docs on)
schedule:                    # optional, list of cron entries
  - cron: "0 9 * * *"
    prompt: "Daily digest"
tools:
  cron: true                 # agent-callable cron tool
```

Unknown keys are rejected (strict decode) so typos fail loudly — quality over
permissiveness. Provider is runtime-level (S2 friction #1): the compiler returns
manifest + Spec; run options are built per-run from the manifest's provider.

### D3 — Run boundary gating (verifier)

AfterLLM is observe-only upstream (S4 friction #5), so the gate wraps OUR
`Run(agent, prompt)` call: run the turn, collect evidence (the grounding tool
results captured during the turn via a recording tool wrapper), then verify the
final answer. Modes: `annotate` (append `[unsupported claims: …]` — default),
`refuse` (replace with `result.RefusalAnswer` when no evidence is relevant),
`off`. Evidence capture: grounding tools wrap their Execute to append returned
passages into a per-run evidence buffer — deterministic, zero extra LLM calls.

### D4 — Store: one SQLite file, one composite store, embedded seams

`store.Open(path)` → `*store.Store` exposing partitions:
- `conversations` — implements `tn.ConversationStore` (toolnexus seam, verbatim
  semantics: only completed turns commit).
- `runs` — run records (id, agent, prompt, status, answer, tokens, turns,
  verifier verdict, started/finished) — powers `/runs` history and the CLI.
- `stored_agents` — registry rows for discovered folders (name, dir, manifest
  hash, compiled_at) — the dashboard's future read model; M0 writes it.
- `scores` — S7 schema (run_id, agent, scorer, value, verdict, reason); M0's only
  writer is the deterministic verifier scorer.
- `schedules` — durable cron jobs (id, agent, cron, prompt, source manifest|tool,
  next_run, created_at) + `schedule_ticks` audit.

`busy_timeout=5000`, `MaxOpenConns(1)` (S8 lesson). All times RFC3339 UTC.

### D5 — Server shape

stdlib mux (Go 1.22 patterns). Routes (all JSON unless SSE):

```
GET  /api/agents                    read   — list compiled agents
GET  /api/agents/{name}             read   — manifest + soul files + tools
POST /api/agents/{name}/runs        run    — start a run; SSE stream or JSON
GET  /api/runs                      read   — history (filter: agent, status)
GET  /api/runs/{id}                 read   — one run record
GET  /api/runs/{id}/stream          read   — resumable SSE (Last-Event-ID)
GET  /api/schedules                 read
POST /api/schedules                 write  — create schedule
DELETE /api/schedules/{id}          write
GET  /healthz                       none
/a2a, /mcp                          Toolkit.Serve passthrough (mounted sub-handler)
```

Auth: S11 middleware verbatim (Bearer token → scopes read/write/run/admin +
per-agent allowlist). Dev mode (`agentic-nexus dev`) defaults to auth OFF on
loopback; `serve` requires at least one token (env `NEXUS_TOKEN` or config) —
ADR 0002 consequence: auth is required before any real deployment. Streaming:
S10 ring buffer keyed by run id; events `chunk|status|done`; the store's run row
is written at start and completion (ring = transport, SQLite = record).

### D6 — Grounding adapters

`GroundingSource` interface (internal): `Tools(agentDir) []tn.Tool`.
- **citenexus folder mode**: builds an index over `agents/<a>/docs/` at compile
  time (zero-model tier), exposes tool `grounding_docs(query)` returning verbatim
  passages + source path. Results feed the evidence buffer (D3).
- **ctx-optimize wrapper**: shells out to the `ctx-optimize` binary
  (`query|card|affected`) against `grounding.code`; tool `grounding_code(verb,
  query)`. Missing binary → tool returns a clear error result (agent sees it,
  platform does not crash). CLI not linked: it's a separate product with its own
  release cadence.
- **verifier**: not a tool — the D3 Run-boundary gate + a scorer row per run.

### D7 — Scheduler

`robfig/cron/v3` parser only; our own tick loop (1 goroutine, sleeps to next due
time, re-reads on schedule change) so durability semantics stay ours: on tick,
insert a `schedule_ticks` row, then run the agent turn; `next_run` persisted so
restart never double-fires within the same minute (catch-up policy: missed ticks
while down are skipped — logged, not replayed — boring and predictable).
`cron` tool: `cron_create(cron, prompt)`, `cron_list()`, `cron_delete(id)` —
writes the same `schedules` partition, tagged `source=tool`.

### D8 — CLI verbs

- `init [dir]` — scaffold `agents/example/` (agent.yaml + SOUL.md + docs/), a
  `nexus.yaml` (port, db path, tokens env ref), `.gitignore` entry for the db.
- `dev` — discovery + compile + serve on localhost with hot reload + auth off.
- `serve` — production: auth required, no reload.
- `run <agent> <prompt> [--json]` — one-shot: compile folder, run turn, print
  answer (or full JSON record incl. verifier verdict); exit 0/1 — the CI story.

Config precedence: flags > env (`NEXUS_*`) > `nexus.yaml` > defaults.

## Risks / Trade-offs

- [toolnexus pre-1.0 drift] → all contact in `internal/runtime`; `replace` to
  sibling clone until tagged release; go.mod pins go 1.23.0 min compatible.
- [Token-subset gate is extractive-strict — paraphrase flags as unsupported]
  → default annotate, never refuse (S4 friction #5); verdict recorded, output
  not blocked.
- [SQLite single-writer] → MaxOpenConns(1) + busy_timeout; M0 traffic is
  single-node dev/small-team, fine; Postgres is the M1+ scale path.
- [Polling watcher latency (≤1s)] → dev-only; acceptable.
- [Streaming turns expose no text upstream (S4 friction)] → M0 streams
  status/chunk events from our Run boundary (start, tool calls via trace, final
  answer chunked); true token-level streaming lands when toolnexus exposes it.
- [ctx-optimize absent on PATH] → degraded tool error, documented.

## Open Questions

(none blocking — friction items from spikes all have chosen mitigations above)
