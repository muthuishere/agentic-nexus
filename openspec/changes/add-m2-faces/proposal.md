# Proposal: add-m2-faces

## Why

ADR 0001 (Accepted) decision 10 defines M2 — **the faces**: the React dashboard in
EVERY binary (node mode and fleet mode), the full CLI, the published TS client SDK,
and notifications. M0 made agents real and M1 made them durable, governed and
observable; both are shipped and green. What is missing is the surface a
non-developer can use at all.

This matters more than it sounds. ADR 0001 decision 8's four-surface rule says every
capability must be reachable from the HTTP API, the CLI, the dashboard, and as an
agent skill. Today two of those four exist. The M1 ops data — cost per agent/model/
token/node, run verdicts, fleet liveness, budget burn — is queryable but has no
renderer, so "people know how we are doing" (owner directive) is not yet true.

## What Changes

- **Dashboard, embedded in the binary (`internal/web`)** — a React app built at
  release time and served from `embed.FS`, so `agentic-nexus dev` opens a UI with
  no extra install, no CDN, and no second process. Two modes over the same code:
  **node mode** (this project's agents, runs, workflows, schedules) and **fleet
  mode** (the hub's nodes, aggregated runs and cost) — decided by which routes the
  server has mounted, not by a build flag.
- **Pages, each backed by API routes that already exist**: agents list/detail with
  a chat panel over the resumable SSE stream; runs history with the grounding
  verdict and its evidence; a workflow page showing the step graph, per-step
  verdicts, and a suspended run's "waiting for X" with a resume control; schedules;
  fleet; and a **Grafana-style ops view** (cost and tokens by agent/model/token/node,
  latency, verdict trend, budget burn) rendered from the M1 cost ledger.
- **Agent editing writes the folders** (ADR 0001 decision 2: one source of truth).
  An agent created in the UI is a folder on disk, and a folder edited on disk shows
  up in the UI via the existing hot reload. Agents whose manifest is `managed: code`
  are read-only in the UI.
- **TS client SDK (`clients/typescript`)** — generated-then-hand-checked types over
  the HTTP API, published to npm; the dashboard is its first consumer, which is how
  it stays honest. Covers agents, runs (with SSE streaming and `Last-Event-ID`
  resume), workflows (start/resume/stream), schedules, fleet, and metrics.
- **CLI completion** — `agents`, `runs`, `logs`, `db` (migrate/status), `scorers`
  placeholder wiring, and a `--worker` profile that runs the scheduler and reports
  to a hub without serving the API.
- **Notifications (`internal/notify`)** — one adapter interface plus a messenger
  adapter (the owner's existing host-side messenger hub), so a run failure, a budget
  breach, or a workflow waiting on approval can reach a human. Surfaced in the
  dashboard as a subscription list, not as hard-coded channels.

## Capabilities

### New Capabilities
- `dashboard`: the embedded React UI in node and fleet modes, including the
  ops view and folder-writing agent editor.
- `client-sdk`: the published TypeScript client over the HTTP API, including
  resumable streaming.
- `notifications`: the notification adapter family and its subscriptions.

### Modified Capabilities
- `cli`: adds `agents`, `runs`, `logs`, `db`, and the `--worker` profile.

## Impact

- New code: `internal/web` (embed + handler), `web/` (React source, Vite),
  `clients/typescript`, `internal/notify`, CLI verbs.
- New dependencies: none in Go beyond stdlib `embed`. The React app brings its own
  npm dev dependencies, built to static assets — the shipped artifact stays one
  static binary with no runtime JS toolchain.
- **Build story:** `go build` must work with no npm installed. A committed
  placeholder `index.html` keeps the embed valid; a release build replaces it with
  the real bundle. `task web` builds the UI. This is stated as a requirement below
  because a Go repo that silently requires npm to compile is a trap.
- Deferred: prompt-blocks/templates CMS and the datasets/experiments UI (M3, with
  evals), voice and channels (M4).
- Risk: a dashboard is where scope creeps. The counter is the four-surface rule —
  every page renders data an existing API route already returns, and no page gets a
  bespoke endpoint invented for it. If a page needs data the API cannot give, that
  is an API gap to fix deliberately, not a reason for a private endpoint.
