# Tasks: add-m1-durable-enterprise-core

TDD order: each task = failing test first → pass → refactor. `go build ./... &&
go vet ./... && go test ./...` green at repo root before ticking any box.
Sections 1–6 are independent packages and may be built in parallel; sections 7–8
wire them into the server and CLI and land last.

## 1. Store: new partitions + Postgres driver (internal/store)

- [x] 1.1 Driver seam: `Open` accepts sqlite (default) and postgres DSNs;
      placeholder/quoting shim; ordered idempotent migrations (test: fresh +
      reopen on both, PG skipped unless NEXUS_TEST_PG set).
- [x] 1.2 Workflow partitions: workflow_runs, workflow_steps (PK run_id+step_id),
      workflow_events; upsert-on-write semantics (table-driven).
- [x] 1.3 Gateway partitions: gateway_audit (one row per call), budgets
      (per-token/per-agent counters with reset windows), llm_cache.
- [x] 1.4 Fleet partitions: nodes, node_agents, node_runs; read-side liveness
      query with an injected clock.
- [x] 1.5 Cost ledger: one row per LLM call (tenant, token, agent, model,
      prompt/completion tokens, cost, node) + aggregates by each dimension.
- [x] 1.6 Conformance suite: every store test runs against both drivers from one
      table (PG skipped when unconfigured, never silently passing).

## 2. Workflow engine (internal/workflow)

- [x] 2.1 Graph model + validation: steps, edges, unknown-step and cycle
      detection, duplicate ids rejected (table-driven).
- [x] 2.2 yaml tier: `workflow.yaml` → Graph (inline step, parallel, branch,
      foreach, wait); strict decode; `${...}` refs parsed, not evaluated.
- [x] 2.3 Ref resolution: `${steps.X.output.f}`, `${item}`, `${run.input.f}`,
      `${env.NAME}`; missing ref is an error, never an empty string.
- [x] 2.4 Engine: sequential + parallel + branch + foreach execution with
      write-ahead step rows and event log.
- [x] 2.5 Crash-resume: cancel mid-run, new engine resumes, completed steps are
      NOT re-executed (S8 test ported).
- [x] 2.6 Suspend/resume: `wait` persists a suspension; ResumeEvent(runID,
      payload) continues the run (the HITL + webhook rail).
- [x] 2.7 Step kinds: agent step (executor), tool step, http step, sub-workflow
      step; failure policy (retry/continue/fail) per step.
- [x] 2.8 Per-step `verify:` reusing the M0 grounding gate; verdict persisted per
      step.
- [x] 2.9 goja tier: `workflow.js` builder (step/then/parallel/branch/foreach/
      wait) compiled in a sandbox with no I/O bindings; conformance test asserts
      graph equality with the equivalent yaml (S9 ported).

## 3. LLM gateway (internal/gateway)

- [x] 3.1 OpenAI-dialect proxy: strip caller bearer, inject key from env var
      NAME, proxy, meter usage from the response (S1 ported, httptest upstream).
- [x] 3.2 Anthropic-dialect leg: x-api-key injection (S1 friction #2).
- [x] 3.3 Model allowlist per token; denial is terminal and machine-readable.
- [x] 3.4 Budgets: per-token and per-agent counters with reset windows; over
      budget returns a NON-retryable status (S1 friction #3) and is audited.
- [x] 3.5 Fallback chains: ordered candidates, advance on upstream 5xx/timeout
      only, never on 4xx; the attempt sequence is audited.
- [x] 3.6 Response cache: normalized-request hash + TTL, opt-in per token, hit
      metered as a hit (cost 0); streaming responses never cached.
- [x] 3.7 Audit + ledger rows written for every call, including denials; keys
      never appear in any row, log, or error.

## 4. Hub + enrollment (internal/hub)

- [x] 4.1 `POST /enroll`: replace-set roster, idempotent, doubles as heartbeat,
      mints a per-node token on first use (S3 ported).
- [x] 4.2 `POST /heartbeat` + read-side liveness (injected clock, no sweeper).
- [x] 4.3 `POST /runs` ingest: opaque receipts keyed by agent name so they
      survive roster replacement.
- [x] 4.4 `GET /fleet`: single-pane JSON (nodes, agents, liveness, recent runs),
      tenant-scoped — cross-tenant reads 404, never 403.
- [x] 4.5 Node side: `join` writes hub config + per-node token; report loop
      degrades gracefully when the hub is down (agents keep running).

## 5. Observability (internal/obs)

- [x] 5.1 OTel bridge on the four toolnexus hooks: `agent.turn` → `llm.call` /
      `tool.call` with model, turns, token counts, durations, errors (S5 ported,
      asserted against an in-memory span recorder).
- [x] 5.2 `/metrics` Prometheus text merging platform families with toolnexus's
      `Client.Metrics()`; duplicate families merged by name (S6 ported).
- [x] 5.3 Cost ledger writer + aggregate queries by tenant/agent/model/token/node
      (the numbers the M2 ops view will render).
- [x] 5.4 OTLP export configured (endpoint/headers from env), disabled by default;
      no-op when unset.

**Blocked upstream (verified 2026-07-25, owner-gated):** `agents.Options` /
`agents.LLMOptions` in toolnexus expose neither `Hooks` nor `OnMetric` — both
live on `tn.ClientOptions`, which the `agents` package constructs internally.
So `internal/obs` is complete and tested against its port types, but **no agent
run emits a span or a metric yet**: the path `internal/runtime` takes
(`Compiled.Run` → `agents.Agent.Run`) has no seam to attach the bridge to. The
fix is an upstream change in the toolnexus repo (surface `Hooks` + `OnMetric` on
`agents.Options`, plumbed to `ClientOptions`), after which wiring is a ~20-line
adapter inside `internal/runtime`. That change touches a six-language
byte-parity runtime's SPEC, so it is the owner's call, not this milestone's.

- [ ] 5.5 BLOCKED: attach the bridge + metric sink to real runs once toolnexus
      surfaces the seam (tracked above; do not close M1 claiming live traces).

## 6. Self-extension (internal/selfext)

- [x] 6.1 `manage:` manifest key gates which tools an agent gets (agents, skills,
      wiki); absent ⇒ no mutation tools at all.
- [x] 6.2 Overlay-validate-apply: mutation written to a temp overlay, validated by
      the real manifest parser/compiler, applied only when valid; invalid returns
      the error to the agent and changes nothing on disk.
- [x] 6.3 Diff + git commit per mutation with the run id in the message; commit
      skipped cleanly when the project is not a git repo.
- [x] 6.4 Mutations surfaced in the run record; an agent cannot approve its own
      output (verifier stays outside the loop).

## 7. Server: routes, custom API, request-context DI (internal/server)

- [x] 7.1 Workflow API: list/get definitions, start run, get run, SSE stream,
      resume-with-event; reuses the M0 stream ring.
- [x] 7.2 Fleet + hub routes mounted when hub mode is enabled.
- [x] 7.3 `/metrics` route (read scope or explicitly public per config).
- [x] 7.4 Request-context DI resolver: (identity, request) → effective
      model/tools/instructions with the specified precedence (table-driven).
- [x] 7.5 Custom `api:` routes mounted under `/x/...`: path validation, conflict
      detection at discovery, auth modes token/webhook(HMAC)/public(rate-limited).
- [x] 7.6 Webhook ingest → run (or workflow ResumeEvent) with 202 + run id for
      async routes.

## 8. CLI (internal/cli)

- [x] 8.1 `workflow` verbs: list, run <file> [--json] [--resume <run>] with
      non-zero exit on failure (any CI is a runner).
- [x] 8.2 `join <hub>` verb: enroll, persist hub config + token, report status.
- [x] 8.3 `fleet` verb: fleet listing from a hub for terminal use.
- [x] 8.4 `serve --hub` / config wiring for hub mode, gateway, and OTel; dev
      keeps zero-config behavior.

## 9. Finish

- [x] 9.1 gofmt sweep; build + vet + test green; `-race` on server/workflow/
      gateway/hub.
- [x] 9.2 Smoke-test the built binary end-to-end against a REAL provider (the M0
      lesson: fake upstreams missed two real defects) — workflow run, gateway
      call, enrollment.
- [ ] 9.3 openspec validate clean; archive after owner verification.
