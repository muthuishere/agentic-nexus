# Tasks: add-m0-grounded-kernel

TDD order: each task = failing test first → pass → refactor. `go build ./... &&
go test ./...` green at repo root before ticking any box.

## 1. Module foundation

- [x] 1.1 Wire go.mod: go 1.23.0 min-compat, deps (toolnexus + citenexus via
      local replace, yaml.v3, modernc.org/sqlite, robfig/cron/v3); repo builds.

## 2. Store (internal/store)

- [x] 2.1 Open/Close + idempotent schema for all partitions (test: fresh open,
      reopen).
- [x] 2.2 Runs partition: create/finish/get/list with agent+status filters
      (table-driven test).
- [x] 2.3 Scores partition: upsert on (run_id, scorer) + per-agent aggregates
      (S7 port).
- [x] 2.4 Conversations partition implementing tn.ConversationStore; transcript
      survives reopen.
- [x] 2.5 Stored-agents partition: upsert discovered folders (name, dir, hash).
- [x] 2.6 Schedules partition: CRUD + schedule_ticks recording + next_run.

## 3. Manifest + compiler (internal/manifest, internal/runtime)

- [x] 3.1 Manifest parse/validate: strict decode, required does, defaults,
      grounding/schedule/tools blocks (table-driven).
- [x] 3.2 Compile folder → agents.Agent via ComposeSoul + agents.New (S2 port);
      RunOptions from provider.
- [x] 3.3 Toolkit wiring: skills/ dir + extra tools injected into Spec.Tools.

## 4. Grounding (internal/grounding)

- [x] 4.1 Evidence buffer + recording tool wrapper (captures tool passages per
      run).
- [x] 4.2 citenexus docs tool over agents/<a>/docs (zero-model tier); empty
      corpus degrades.
- [x] 4.3 ctx-optimize CLI wrapper tool; missing binary → clean tool error.
- [x] 4.4 Verifier gate (S4 port): claim split + gate.IsSupported + relevance
      refusal; modes off/annotate/refuse; conformance-style table tests.
- [x] 4.5 Run-boundary integration: run turn → verify answer → persist score
      row (scorer grounded-gate).

## 5. Discovery + hot reload (internal/discovery)

- [x] 5.1 Scan agents/ root; per-folder compile; broken folder isolated.
- [x] 5.2 Polling watcher: change/add/remove folders reflected in registry.

## 6. Scheduler (internal/scheduler)

- [x] 6.1 Manifest schedule sync into schedules partition (add + remove).
- [x] 6.2 Tick loop: next_run persistence, no double-fire across restart,
      missed ticks skipped (injected clock).
- [x] 6.3 cron_create/list/delete tools scoped to calling agent; invalid cron
      rejected.

## 7. Server (internal/server, internal/stream, internal/authz)

- [x] 7.1 Port S11 authz middleware (token/scope/ACL) with table-driven
      401/403 tests.
- [x] 7.2 Port S10 stream ring (Run/Registry/Subscribe) with resume tests.
- [x] 7.3 Agents API: list/get + 404.
- [x] 7.4 Run API: POST run → SSE; GET /runs/{id}/stream with Last-Event-ID
      resume; run rows written at start/finish.
- [x] 7.5 Runs history API: list with filters + get.
- [x] 7.6 Schedules API: list/create/delete.
- [x] 7.7 A2A/MCP passthrough mount via Toolkit.Serve.
- [x] 7.8 Serve refuses to start without tokens; dev loopback bypass.

## 8. CLI (cmd/agentic-nexus)

- [x] 8.1 Config precedence: flags > env > nexus.yaml > defaults (test).
- [x] 8.2 init: scaffold project + example agent; no clobber.
- [x] 8.3 run: one-shot turn with --json + exit codes (mock transport test).
- [x] 8.4 dev/serve verbs wiring (discovery + server + scheduler lifecycle).

## 9. Finish

- [x] 9.1 gofmt sweep; go build ./... && go test ./... green at root.
- [ ] 9.2 openspec validate clean; archive after owner verification.
