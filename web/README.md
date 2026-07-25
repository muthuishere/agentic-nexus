# web/ — the agentic-nexus dashboard

React + TypeScript + Vite. Built into `internal/web/dist` and embedded in the Go
binary, so `agentic-nexus dev` opens a working UI with no extra install, no CDN
and no second process.

```bash
task web        # build into internal/web/dist, then rebuild the binary to embed it
task web:dev    # dev server on :5173, proxying the API to 127.0.0.1:8080
task web:lint   # includes the "no bespoke fetch" rule
task web:clean  # drop the built bundle, restoring the committed placeholder
```

## Rules this app is built under

**Everything goes through the SDK.** No page calls `fetch`. The dashboard's only
door to the platform is `@agentic-nexus/client` (`clients/typescript`), which is
what keeps the published SDK honest — anything the UI can do, an SDK consumer can
do. This is enforced twice, not intended once: an ESLint rule
(`no-restricted-globals` on `fetch` / `XMLHttpRequest` / `EventSource`) and
`scripts/check-sdk-only.mjs`, which runs as the first step of `npm run build` and
fails the build. Lint can be skipped; a build cannot.

**Offline and CSP-safe.** No CDN, no external font, no remote image. The handler
serves `script-src 'self'; connect-src 'self'; img-src 'self' data:`, and the page
must render with no internet at all. Fonts are the OS UI stack; the charts are
plain `div`s and inline SVG rather than a charting library.

**No token in browser storage.** The API token is held in a module variable — in
memory, for the tab. It is not written to the browser's persistent local storage
(a lint rule forbids the identifier outright), never logged, never rendered back
into the DOM, and never placed in a URL. A reload asks for it again; that is the
trade, and it is the right way round.

**Every route lives under `/ui/…`.** `internal/web`'s SPA fallback reserves `/api`,
`/metrics`, `/healthz`, `/enroll`, `/heartbeat`, `/runs`, `/fleet`, `/x`, `/llm`,
`/mcp`, `/a2a` and `/.well-known` in every mode. A client-side route called
`/runs` or `/fleet` would never reach this app — the hub owns those at the root.
The app asserts its own prefix against `reserved_prefixes` from
`/api/capabilities` at runtime, so this cannot go stale silently.

**Navigation is gated on `/api/capabilities`.** Not on a build flag and not on a
guess. `features.fleet` decides whether the fleet link exists at all, which is how
the UI avoids offering a link to a route the server never mounted.

## Pages and the routes behind them

| Page | Reads |
| --- | --- |
| `/ui/agents` | `GET /api/agents` |
| `/ui/agents/:name` | `GET /api/agents/{name}`, `GET /api/runs?agent=`, `POST /api/agents/{name}/runs` (SSE), `GET /api/runs/{id}/stream` |
| `/ui/agents/new` | `POST /api/agents` |
| `/ui/agents/:name/edit` | `GET /api/agents/{name}/manifest`, `GET /api/agents/{name}`, `PUT /api/agents/{name}` |
| `/ui/runs` | `GET /api/runs?agent=&status=` |
| `/ui/runs/:id` | `GET /api/runs/{id}` |
| `/ui/workflows` | `GET /api/workflows`, `GET /api/workflow-runs?status=` |
| `/ui/workflows/:name` | `GET /api/workflows/{name}`, `POST /api/workflows/{name}/runs` |
| `/ui/workflow-runs/:id` | `GET /api/workflow-runs/{id}`, `/stream`, `POST …/resume` |
| `/ui/schedules` | `GET`/`POST /api/schedules`, `DELETE /api/schedules/{id}` |
| `/ui/ops` | `GET /api/cost`, `GET /api/cost/by/{dim}`, `GET /api/cost/budgets`, `GET /api/runs`, `GET /metrics` |
| `/ui/fleet` | `GET /fleet`, `GET /fleet/nodes/{node}`, `GET /api/cost/by/node` (hub mode only) |
| `/ui/system` | `GET /api/capabilities`, `GET /api/routes`, `GET /healthz` |

No page has a private endpoint. Where the API cannot answer, the page renders an
"Not available from the API yet" notice naming what is missing — `/ui/system`
collects all of them in one table. That is deliberate: a dashboard-only route
would make the UI the only client able to do the thing.

## Two things worth knowing about the stream

**Reconnect is real, and it happens in two different places.** A dropped
connection mid-run is the SDK's job: it reconnects with `Last-Event-ID` and the
server replays from that cursor under the same lock it registers the live tail
with, so there is no gap and no duplicate. The chat panel only has to *say* it is
reconnecting. A page *reload* is a different problem — the JS context is gone — so
the panel parks `{runId, lastEventId}` (a run id, never a token) in
`sessionStorage` and offers to re-attach.

**Resuming a workflow needs the wait node's EVENT name, not the step id.**
`waiting_for` reports the step (`human`); resume matches the `wait:` value
(`approval`). The API now publishes `waiting_event` too, and a mismatched resume is
a 400 naming both — it used to be a silent 202 that did nothing, which this page is
how we found. The run page prefers `waiting_event` and keeps the
definition-lookup as a fallback for older servers.

## Two places this UI is deliberately careful

**It never computes money.** Every dollar on the ops view is a number
`/api/cost*` returned. The page renders the server's `total`, not a sum of the
`entries` it fetched: `entries` is a page and `total` covers the whole filtered
slice, so re-adding the visible rows would under-report spend silently as the
ledger grows. An unpriced model yields `cost_usd: 0` and the row is still counted —
that zero is an answer, never a hole to fill with an estimate.

**Editing an agent is a true round-trip.** `PUT /api/agents/{name}` replaces the
whole `agent.yaml`, so the editor loads the file itself from
`GET /api/agents/{name}/manifest` — the bytes, comments and all — and raw-YAML
editing is the primary mode. It never rebuilds the manifest from the parsed
summary, which is the lossy path that silently deleted `tools:`, `manage:`, `api:`
and every comment. The form fields are a deliberately read-only view of how the
server parsed the folder: writing through them would mean regenerating the file
and dropping whatever they do not cover. Saving an untouched file answers
`unchanged: true`, which is the round-trip proving itself. Edit controls are gated
on the server's `editable` flag, never on a local reading of `managed`.

Because the route reads bytes rather than re-serialising, it also works on a folder
whose latest edit does not compile — the registry keeps the last good parse while
the editor shows the broken text, which is exactly when someone needs to fix it.

## Honesty about verdicts

The grounding gate is a deterministic tripwire for *extractive* answers.
`unsupported` means a sentence was not found close to verbatim in a single
retrieved passage — **paraphrase is flagged too**. It does not mean the answer is
wrong. `off` means unchecked, not approved. The UI says exactly this, everywhere a
verdict appears, via the SDK's `explainVerdict`.
