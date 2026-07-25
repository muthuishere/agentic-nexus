# Proposal: add-m1-durable-enterprise-core

## Why

ADR 0001 (Accepted) decision 10 defines M1 — **durable + enterprise core**: the
milestone that turns the M0 single-node kernel into something an IT team can run a
company on. M0 shipped grounded agents, a server, a store, and a scheduler. What is
still missing is everything that makes agents *composable* (workflows), *reachable*
(custom API routes and webhooks), *governed* (hub, enrollment, LLM gateway with
central keys, budgets, RBAC), *observable* (OTel, cost and token accounting), and
*alive* (self-extension behind verifier gates) — plus the Postgres option a shared hub
needs.

Every risky seam here is already proven: S1 (LLM gateway via BaseURL only), S3
(enrollment protocol v0), S5 (OTel from the four hooks), S6 (Prometheus merge), S8
(durable yaml workflow engine with crash-resume), S9 (goja `workflow.js`, ~29µs),
S11 (RBAC/tenant middleware). M1 is the production port of those shapes, not new
research.

## What Changes

- **Workflow engine (`internal/workflow`)** — a workflow is a file (ADR 0001 decision
  6). `workflow.yaml` declarative tier and `workflow.js` goja tier compile to ONE
  graph and run on ONE durable engine: write-ahead step snapshots, crash-resume that
  skips completed steps, `parallel` / `branch` / `foreach` / `wait` (suspend + resume
  by event), and a per-step `verify:` that reuses the M0 grounding gate. Steps call
  agents, tools, other workflows, or HTTP.
- **Run-anywhere** — `agentic-nexus workflow run <file> --json` exits non-zero on
  failure so any CI is a runner; a GitHub Action wrapper and a PR-reviewer recipe ship
  as documented usage of that verb, not as new code paths.
- **Custom `api:` routes + webhooks** — an agent or workflow folder may declare HTTP
  entry points (`api: [{ path, method, agent|workflow, auth }]`) mounted under
  `/x/...`, plus inbound webhook routes that turn a payload into a run. Route names are
  validated and namespaced so folders can never shadow platform routes.
- **Hub mode + enrollment (`internal/hub`, ADR 0002)** — `POST /enroll` (replace-set
  roster, doubles as heartbeat), `/heartbeat`, `/runs` ingest, `GET /fleet` single
  pane; per-node tokens minted at enrollment; liveness derived read-side. `agentic-nexus
  join <hub>` on the node side. Nodes stay autonomous: hub down ≠ agents down.
- **LLM gateway (`internal/gateway`)** — OpenAI- and Anthropic-dialect endpoints that
  inject provider keys server-side (env-only, never persisted, never sent to nodes),
  enforce per-token/per-agent budgets and model allowlists, meter usage, and audit every
  call. Adds **model fallback chains** (ordered candidates, first healthy wins) and
  **response caching** (exact-match on the normalized request, TTL, opt-in per token) —
  both cost levers the standing principle demands. Budget denials are returned as a
  non-retryable status so toolnexus does not burn retry tiers (S1 friction #3).
- **Request-context DI** — model, tools, and instructions resolve *per request* from the
  authenticated identity (tenant, token, headers), so one deployment serves many tenants
  without one folder per tenant.
- **Observability (`internal/obs`)** — OTel traces (`agent.turn` → `llm.call` /
  `tool.call`) from the four toolnexus hooks, a Prometheus `/metrics` endpoint merging
  platform families with toolnexus's, and a cost/token ledger per agent, model, token,
  and node that feeds the (M2) ops view. OTLP export is configuration, not code.
- **Self-extension (`internal/selfext`)** — `manage: [agents, skills, wiki]` lets an
  agent create or edit folders through platform tools, with the verifier **outside** the
  loop: every mutation is validated (manifest must compile), diffed, git-committed with
  the run id, and reversible. Nothing is applied that fails validation.
- **Postgres backend** — the M0 store seam gains a `pgx/v5` implementation so a hub can
  be a real shared database; SQLite stays the zero-config default. One schema, two
  drivers, conformance tests run against both.

## Capabilities

### New Capabilities
- `workflows`: file-defined workflows (yaml + JS tiers), one durable engine with
  crash-resume, suspend/resume, per-step verification, and the run-anywhere CLI verb.
- `custom-api`: folder-declared HTTP routes and webhooks mounted under a reserved
  namespace with auth and validation.
- `hub`: enrollment, heartbeat/liveness, run ingest, fleet view, per-node tokens, and
  the node-side `join` verb.
- `llm-gateway`: dialect-compatible LLM endpoints with server-side keys, budgets,
  allowlists, fallback chains, response caching, metering, and audit.
- `observability`: OTel tracing, Prometheus metrics, and the cost/token ledger.
- `self-extension`: agent-driven creation/editing of agents, skills, and wiki content
  behind validation, diffs, and git commits.

### Modified Capabilities
- `store`: adds a Postgres driver behind the existing seam plus the new partitions M1
  needs (workflow runs/steps/events, gateway audit + budgets, fleet nodes, cost ledger).
- `platform-server`: adds workflow, fleet, and metrics routes, request-context DI, and
  the custom-route mount.
- `cli`: adds `join`, `workflow`, and `fleet` verbs.

(Recorded as ADDED requirements under those capability names: M0's deltas are still
in-flight — `openspec/specs/` is populated only at archive.)

## Impact

- New code: `internal/{workflow,hub,gateway,obs,selfext}`, a Postgres driver in
  `internal/store`, route and verb additions in `internal/{server,cli}`.
- New dependencies (each justified):
  - `github.com/dop251/goja` — the `workflow.js` tier (S9); pure Go, no cgo, kept off
    hot paths (compile once to a graph, then the Go engine runs it).
  - `github.com/jackc/pgx/v5` — the Postgres driver for hub deployments.
  - `go.opentelemetry.io/otel` + `otel/sdk` + OTLP exporter — tracing (S5).
  - No metrics library: `/metrics` stays hand-rolled Prometheus text (S6) so the
    single-binary promise and the toolnexus family merge both hold.
- Deferred by ADR 0002 decision 4 and ADR 0001 decision 10, explicitly NOT in M1: the
  hub→node long-poll relay for non-routable nodes (routable nodes are called direct),
  the React dashboard and TS SDK (M2), LLM-judge scorers and datasets (M3), evented and
  distributed workflow execution plus time-travel (demand-gated, M4).
- **Known upstream blocker (verified):** toolnexus `agents.Options` exposes no
  `Hooks`/`OnMetric`, so the observability package cannot attach to real agent
  runs until that seam exists upstream. M1 ships the tested bridge; live traces
  wait on an owner-gated toolnexus change. See tasks.md section 5.
- Risk: this is the milestone where the platform becomes security-critical (the gateway
  holds provider keys). Mitigations are requirements, not intentions — keys env-only,
  tokens scoped, cross-tenant reads 404, every gateway call audited.
