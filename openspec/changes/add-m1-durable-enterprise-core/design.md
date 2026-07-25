# Design: add-m1-durable-enterprise-core

## Context

M0 shipped the kernel: `internal/{manifest,runtime,discovery,grounding,executor,store,
scheduler,stream,authz,server,cli}`. `internal/runtime` is the SINGLE toolnexus choke
point and stays that way. M1 adds six packages and one store driver around that kernel
without widening the toolnexus contact surface.

Spike shapes being ported: S1 gateway, S3 enrollment, S5 OTel bridge, S6 metrics merge,
S8 workflow engine, S9 goja builder, S11 authz (already in M0).

Standing principle binds every decision below: deterministic before model, cost metered
and visible, no interpreter on hot paths, single static binary.

## Goals / Non-Goals

**Goals**
- A `workflow.yaml` or `workflow.js` file dropped in the project runs durably, survives
  a crash mid-run, and can suspend for a human and resume days later.
- A laptop agent joins a hub with one verb and needs no provider key of its own.
- Every LLM byte is metered, budgeted, and attributable to (tenant, token, agent, model).
- An agent can extend the platform (new agent, skill, wiki page) without a human editing
  files, and no invalid mutation can land.

**Non-Goals (later, per ADR 0001 decision 10)**
- Dashboard, TS SDK (M2). LLM-judge scorers, datasets, vector RAG (M3).
- Hub→node relay for non-routable nodes; evented/distributed execution; time-travel.

## Decisions

### D1 — One engine, two authoring tiers (ADR 0001 decision 6)

`workflow.yaml` and `workflow.js` are two *front ends* that both produce the same
`workflow.Graph` value. The engine only ever sees a Graph, so durability, resume, and
verification are implemented exactly once. goja runs at COMPILE time only (build the
graph, then discard the VM) — the interpreter never touches a hot path, and a workflow
run costs the same whichever tier authored it. S9 proved graph equality between tiers
with `reflect.DeepEqual`; that equality becomes a conformance test.

### D2 — Durability is a write-ahead step log, not a framework

Per S8: `workflow_runs`, `workflow_steps` (PK `run_id, step_id`), `workflow_events`.
A step is upserted `running` BEFORE it executes and `done`/`failed` after, with its
output snapshot. Resume = load the log, skip `done` steps, re-enter the first unfinished
one. This is why Temporal/river were rejected (ADR 0001 alternatives): they would break
the zero-config single binary, and 300 lines of write-ahead SQL buys the same guarantee
at M1 scale. `wait` steps persist a suspension and return; `ResumeEvent(runID, payload)`
continues them — the same rail HITL and webhooks use.

### D3 — Refs are data, not code

Step inputs interpolate `${steps.X.output.field}`, `${item}`, `${run.input.field}`, and
`${env.NAME}` against the run's snapshot. No expression evaluation in the yaml tier: a
declarative workflow cannot execute arbitrary logic, so review of a yaml workflow is
review of data. Anything needing real logic uses the JS tier deliberately.

### D4 — The gateway is a proxy with a ledger, and denials are terminal

Ported from S1: strip the caller's bearer, look up the token, enforce
allowlist/budget/cache, inject the provider key from an env var NAME, proxy, meter the
response. Two hard rules from spike friction:
- a budget denial must NOT be a bare 429 (toolnexus retries those and re-charges the
  meter) — it returns a terminal status with a machine-readable reason;
- the Anthropic leg uses `x-api-key`, not `Authorization: Bearer`, so header injection
  is per-dialect.
Fallback chains are ordered candidates tried on upstream 5xx/timeout only — never on a
4xx (a bad request is bad at every provider). Cache keys hash the normalized request
body (model, messages, tools, temperature); streaming responses are not cached in M1.

### D5 — Request-context DI resolves from identity, never from a global

M0 stamps `authz.Identity` into the request context. M1 adds a resolver that turns
(identity, request) into the effective model/tools/instructions for THAT run, so one
folder serves many tenants. Resolution is pure and testable: `Resolve(entry, identity,
overrides) → RunSpec`. Precedence is fixed and specified: request overrides (only where
the token's scopes permit) > tenant policy > folder manifest > platform default.

### D6 — Enrollment: replace-set roster, per-node tokens, read-side liveness

S3's protocol v0 verbatim: `/enroll` is idempotent and replaces the node's whole roster
(so removing a folder removes the agent), doubles as a heartbeat, and mints a per-node
token on first use — the shared enrollment secret is enrollment-only and never a runtime
credential. Liveness is computed at read time from `last_seen` (no sweeper goroutine).
Run history is keyed by agent NAME so it survives roster replacement.

### D7 — Custom routes live in a reserved namespace and are never trusted

Folder-declared routes mount under `/x/<agent-or-workflow>/<path>`; the platform's own
routes are never shadowable because the mount point is fixed and validated (no `..`, no
absolute paths, no duplicate registration — a conflict fails discovery for that folder
and is reported, never silently resolved). Each route declares its auth: `token`
(default, existing scopes apply), `webhook` (shared-secret HMAC header), or `public`
(explicit opt-in, rate-limited). A route body becomes the run input; the response is the
run outcome, or 202 + run id for async routes.

### D8 — Self-extension: agent proposes, platform validates, git records

Tools (`agent_create`, `agent_edit`, `skill_write`, `wiki_write`) are granted ONLY to
agents whose manifest declares `manage:`. Every mutation is (1) written to a temp
overlay, (2) validated by the real manifest parser and compiler, (3) diffed, (4) applied
and git-committed with the run id in the message, (5) surfaced in the run record.
Validation failure = nothing applied, tool returns the error to the agent so it can fix
its own mistake. The verifier stays OUTSIDE the loop: the agent cannot mark its own work
correct.

### D9 — Observability is a bridge, not a rewrite

S5's bridge sits on the four toolnexus hooks; `internal/obs` owns span naming and the
cost ledger. Metrics stay hand-rolled Prometheus text merged with `Client.Metrics()`
(S6), with the known duplicate-family caveat handled by merging on family name. The
ledger writes one row per LLM call (tenant, token, agent, model, prompt/completion
tokens, cost, node) so every number the M2 ops view shows is queryable now.

### D10 — One schema, two drivers

The store seam takes a driver: `sqlite` (default, `modernc.org/sqlite`) or `postgres`
(`pgx/v5`). Migrations are ordered, embedded SQL statements applied idempotently, with
dialect differences confined to a tiny quoting/placeholder shim. Every store test runs
as a conformance suite against SQLite always and against Postgres when `NEXUS_TEST_PG`
is set, so the two drivers cannot drift.

## Risks

- **Gateway holds provider keys.** Mitigation: env-only, never logged, never persisted,
  never returned to nodes; audit row per call; token scopes required to reach it.
- **goja tier could grow into a scripting platform.** Mitigation: the JS runs only at
  compile time with no I/O bindings; a workflow that needs I/O uses steps.
- **Self-extension is an agent writing code.** Mitigation: validation + git + diff +
  no self-approval; `manage:` is opt-in per folder.
- **Postgres drift.** Mitigation: the conformance suite; CI runs it when a PG URL exists.
