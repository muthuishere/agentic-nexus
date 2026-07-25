# @agentic-nexus/client

The TypeScript client for the [agentic-nexus](../../README.md) platform HTTP API.

The embedded dashboard (`web/`) is this package's first consumer and has no other
way to reach the platform — a lint rule forbids `fetch` in the dashboard's source.
That is deliberate: it is what keeps the SDK from drifting away from what the UI
proves works.

> **Not published yet.** The version tracks the platform binary's
> (`cmd/agentic-nexus/main.go`). Publishing is the maintainer's call; nothing in
> this repository runs `npm publish`.

## Install

```bash
npm install @agentic-nexus/client
```

## Use

```ts
import { NexusClient, NexusReason, explainVerdict, flaggedClaims } from "@agentic-nexus/client";

const nexus = new NexusClient({
  baseUrl: "http://127.0.0.1:8080",
  token: process.env.NEXUS_TOKEN, // never a literal; dev mode on loopback needs none
});

const agents = await nexus.agents.list();

// Start a run and stream it. If the connection drops, the helper reconnects with
// `Last-Event-ID` on GET /api/runs/{id}/stream and resumes with no gap and no
// duplicate — it never re-POSTs, which would start a second run.
const { runId, completed } = await nexus.agents.run(
  "support",
  { prompt: "how do I reset my password?" },
  {
    onChunk: (text) => process.stdout.write(text),
    onStatus: (s) => console.error("[status]", s),
    onReconnect: ({ attempt, lastEventId }) => console.error(`reconnecting #${attempt} from ${lastEventId}`),
    signal: AbortSignal.timeout(120_000),
  },
);

const { run, scores } = await nexus.runs.get(runId);
console.log(explainVerdict(run.verdict).meaning);
console.log(flaggedClaims(scores));
```

## Surface

| Namespace | Methods | Route |
| --- | --- | --- |
| — | `health()` | `GET /healthz` |
| — | `capabilities()` | `GET /api/capabilities` (`{}` on 404) |
| `agents` | `list`, `get`, `manifest`, `run`, `create`, `update` | `GET`/`POST /api/agents`, `GET`/`PUT /api/agents/{name}`, `GET /api/agents/{name}/manifest`, `POST /api/agents/{name}/runs` |
| `runs` | `list`, `get`, `stream` | `GET /api/runs`, `GET /api/runs/{id}`, `GET /api/runs/{id}/stream` |
| `workflows` | `list`, `get`, `run` | `GET /api/workflows`, `GET /api/workflows/{name}`, `POST /api/workflows/{name}/runs` |
| `workflowRuns` | `list`, `get`, `stream`, `resume` | `GET/POST /api/workflow-runs…` |
| `schedules` | `list`, `create`, `delete` | `GET/POST /api/schedules`, `DELETE /api/schedules/{id}` |
| `cost` | `list`, `by`, `budgets` | `GET /api/cost`, `GET /api/cost/by/{dimension}`, `GET /api/cost/budgets` |
| `routes` | `list` | `GET /api/routes` |
| `fleet` | `get`, `node` | `GET /fleet`, `GET /fleet/nodes/{node}` (hub mode only) |
| `metrics` | `raw`, `series` | `GET /metrics` |

There is deliberately **no method for a route the platform does not mount**. The
notification subscriptions (`notify.Dispatcher`) have no accessor for exactly that
reason — no HTTP route returns them yet.

### Cost, and the one number not to recompute

`cost.list()` returns `total` alongside `entries`. **Use `total`.** It covers the
whole filtered slice, while `entries` is a page (default 100, max 1000), so summing
the rows you received under-reports spend the moment the ledger outgrows one page —
silently. `cost.by(dimension)`'s groups do sum to its `total`; that is the
reconciliation guarantee. An unpriced model yields `cost_usd: 0` with the row still
present, so never substitute an estimate.

### Writing agent folders

`agents.create` / `agents.update` write `agent.yaml` on disk.

**Read `agents.manifest(name)` before an update.** `PUT` replaces the whole file, and
that route returns it byte for byte — comments, `tools:`, `manage:`, `api:`, all of
it. Rebuilding the manifest from `agents.get()`'s parsed summary instead silently
deletes every key the summary does not carry:

```ts
const { manifest, editable } = await nexus.agents.manifest("helper");
if (editable) {
  await nexus.agents.update("helper", { manifest: manifest.replace("maxTurns: 7", "maxTurns: 12") });
}
```

Three further behaviours worth knowing:

- include `managed: ui` in the manifest yourself — the server does not inject it,
  because injecting a key would make the returned diff describe something you never
  sent;
- a byte-identical manifest answers 200 with `unchanged: true`. That is a **success**;
- `agent_code_managed` (409) means the repository owns the folder. It is not a
  permission problem — no token can write it — so check `AgentSummary.editable`
  before offering the control rather than discovering it from the error.

## Streaming and resume

`streamSSE` is the whole contract in one function:

- it uses `fetch` + a `ReadableStream`, not `EventSource`, because `EventSource`
  cannot send `Authorization` and cannot set an explicit `Last-Event-ID`;
- it tracks the last **dispatched** id, so a frame torn in half by a dropped
  connection is re-requested rather than delivered truncated;
- `:` comment heartbeats are ignored and never move the cursor;
- the server's `retry:` hint sets the reconnect delay;
- the terminal `done` event ends the stream — a completed run is immutable, so
  reconnecting after it would replay the segment;
- a terminal denial (`insufficient_scope`, `budget_exceeded`, `model_not_allowed`,
  `unknown_agent`, `no_live_stream`, …) is **never** retried;
- `options.signal` aborts, including during a reconnect wait.

A workflow **resume** opens a new stream *segment* whose ids restart at 1, so
watch it with a fresh `workflowRuns.stream(id)` rather than an old cursor.

## Errors

Every failure is a `NexusError` carrying `reason` — a machine-readable string, not
a bare status — plus `status`, `retryable`, and `neededScope` where it applies.

```ts
try {
  await nexus.agents.run("support", { prompt: "…" });
} catch (err) {
  if (err instanceof NexusError && err.reason === NexusReason.BudgetExceeded) {
    // terminal: do not retry
  }
}
```

Agent-write and resume reasons: `agent_code_managed`, `agent_exists`,
`invalid_manifest`, `wrong_resume_event`.

`gateway` reasons (`model_missing`, `model_not_allowed`, `budget_exceeded`,
`agent_not_permitted`, `no_gateway_policy`, `bad_request`, `provider_key_missing`,
`upstream_unavailable`, `upstream_error`) come straight from the platform's audit
contract. The core REST API answers plain text today, so its reasons
(`insufficient_scope`, `unknown_agent`, `run_not_suspended`, …) are derived from
the status plus exact sentinel strings — see the note in `src/errors.ts`. That
derivation is an API gap being worked around, not a design to copy.

## Verdicts, honestly

`explainVerdict` exists so no surface can quietly mis-state what the grounding
gate measured. The gate is a deterministic tripwire for **extractive** answers:

- `supported` — every sentence was found, near-verbatim, in one retrieved passage;
- `unsupported` — at least one was not. That means **not verbatim**; a paraphrase
  of a correct passage is flagged. It does **not** mean the answer is wrong;
- `no-evidence` — nothing relevant was retrieved, so nothing was checked;
- `refused` — `refuse` mode replaced the answer with the pinned refusal;
- `off` — no check ran. Unchecked, not approved.

## Security

- The token lives in memory on the client instance. This package never writes it
  to `localStorage`, never logs it, and never puts it in a URL.
- No secret literal appears anywhere in this package; examples use
  `YOUR_TOKEN_HERE` or an environment variable read at runtime.

## Develop

```bash
npm install
npm test          # vitest — the stream/resume suite is the one that matters
npm run typecheck
npm run build
```
