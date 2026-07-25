# Tasks: add-m2-faces

TDD order: failing test first → pass → refactor. `go build ./... && go vet ./... &&
go test ./...` green at repo root before ticking any box. **`go build` must keep
working with no npm installed** — that is a test, not an aspiration.

## 1. Embed + serve (internal/web)

- [x] 1.1 `embed.FS` asset handler with SPA fallback (unknown path → index.html,
      but `/api/*` and `/metrics` never swallowed); committed placeholder page so
      a no-npm build compiles and serves.
- [x] 1.2 Content types, cache headers (hashed assets immutable, index.html
      no-store), gzip pass-through for pre-compressed assets.
- [x] 1.3 Mount in the server behind a `Dashboard bool`; off ⇒ no routes.
- [x] 1.4 `GET /api/capabilities`: which modes/routes exist, so the UI adapts
      instead of guessing (node vs fleet, gateway on/off, hub on/off).

## 2. React app (web/)

- [x] 2.1 Vite + TS scaffold; `task web` builds into internal/web/dist; no CDN,
      no external fonts (CSP-safe, offline-capable).
- [x] 2.2 Agents: list, detail, chat panel over resumable SSE (reconnect with
      Last-Event-ID).
- [x] 2.3 Runs: history with filters; detail showing verdict, flagged claims and
      retrieved passages.
- [x] 2.4 Workflows: definition list, run view with step graph + per-step verdict,
      suspended run shows waiting-for and offers resume.
- [x] 2.5 Schedules: list/create/delete.
- [x] 2.6 Ops view: cost/tokens by agent/model/token/node, verdict trend, budget
      burn, latency — all from the cost ledger and runs API.
- [x] 2.7 Fleet view (hub mode only): nodes, liveness, per-node runs and spend.
- [x] 2.8 Agent editor writing folders; code-managed agents read-only.

## 3. TS client SDK (clients/typescript)

- [x] 3.1 Typed client: agents, runs, workflows, schedules, fleet, metrics.
- [x] 3.2 Streaming helper with Last-Event-ID resume + abort.
- [x] 3.3 Typed errors carrying the platform's machine-readable reasons.
- [x] 3.4 The dashboard consumes the SDK (no bespoke fetches) — enforced by a
      lint/test, not by intent.
- [x] 3.5 Publish metadata (npm name, exports, types), version pinned to the
      platform's.

## 4. CLI completion (internal/cli)

- [x] 4.1 `agents` verb: list/show with --json.
- [x] 4.2 `runs` verb: list/show with filters + --json.
- [x] 4.3 `logs` verb: tail run events (SSE client over the API).
- [x] 4.4 `db migrate` / `db status`.
- [x] 4.5 `--worker` profile: scheduler + hub reporting, no HTTP listener.

## 5. Notifications (internal/notify)

- [x] 5.1 Adapter interface + subscription config (event kinds: run failed,
      budget breached, workflow awaiting approval).
- [x] 5.2 Messenger adapter (host-side hub) with timeouts; delivery failure never
      affects a run.
- [x] 5.3 Wiring in serve; dashboard subscription list.

## 6. Finish

- [ ] 6.1 gofmt/build/vet/test green; -race on server + cli; no-npm build test.
- [ ] 6.2 Smoke-test the built binary: dashboard loads, chat streams and resumes,
      workflow resume from the UI, ops view numbers reconcile with the ledger.
- [ ] 6.3 openspec validate clean; archive after owner verification.
