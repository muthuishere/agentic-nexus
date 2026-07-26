# If you keep it running

You will be the one paged. Here is what the thing does when it is unhappy, and
where to look.

## Starting it

```
agentic-nexus serve --port 4321          # needs tokens configured
agentic-nexus dev                        # loopback only, no auth, dashboard on
agentic-nexus serve --worker             # scheduler only, binds no port
```

**Startup refuses rather than degrades**, deliberately, in these cases:

| Refusal | Why not just warn |
|---|---|
| `serve` with no tokens | an unauthenticated API holding provider keys |
| dev mode bound off-loopback | that is an open door, not a convenience |
| hub mode with no usable enrollment secret | an enrollment endpoint nobody can pass, that you believe is protecting something |
| gateway whose upstream key env var is unset | better now than on some node's first call |
| gateway where no token has a model allowlist | it would deny everyone while the log says "mounted" |

Each names the missing configuration in the error. If it started, those things are
true.

## Health and observability

- `GET /healthz` — liveness.
- `GET /api/capabilities` — what is actually mounted (node vs fleet mode, gateway
  on/off, workflows available). Reflects real wiring, not config, so it is the
  honest answer to "is the gateway up".
- `GET /metrics` — Prometheus text, read-scoped by default. Runs, errors, LLM
  requests, tokens, tool calls. Foreign exposition from the runtime is merged by
  family name, so scrapes stay valid.
- `agentic-nexus cost` / `cost by model` — spend, from a terminal.
- `agentic-nexus runs --status failed` — what broke.
- `agentic-nexus logs <run-id>` — live stream of one run, reconnecting on drop.

**Tracing does not emit spans yet.** If you configure an OTLP endpoint, `serve`
logs that runs do not emit spans rather than letting a configured endpoint imply
working traces. Do not build an alert on span volume.

## Streaming behaviour you should know before debugging a proxy

Run streams are SSE with:

- a **keep-alive comment every 15s** while idle, because nginx's default
  `proxy_read_timeout` is 60s and a suspended workflow can idle for hours;
- `X-Accel-Buffering: no`, because a buffering proxy looks exactly like a hung
  agent;
- a `retry:` hint, and resume via `Last-Event-ID` — a dropped connection
  self-heals without re-running anything.

If a stream dies at almost exactly 30 or 60 seconds, it is an intermediary, not
the platform.

## Failure modes and what they look like

- **The hub is down.** Nodes keep running their agents. Reporting queues and
  resumes; only hub-provided services (gateway, fleet) pause.
- **A provider is down.** Fallback chains advance on 5xx and timeouts only. A 4xx
  is returned as-is, because a bad request is bad at every provider.
- **A budget is exhausted.** Calls are denied terminally with a machine-readable
  reason, audited, and no upstream call is made. It is not a `429`, on purpose.
- **A run failed / a workflow is waiting for approval.** Notifications reach a
  chat channel if configured. Delivery is an async bounded queue: a hanging
  notifier drops messages and logs, and **cannot slow or fail a run**. Watch the
  dropped counter, not the run duration.
- **A workflow is stuck.** `GET /api/workflow-runs/{id}` reports `suspended`,
  `waiting_for` (the step) and `waiting_event` (what to send). Resume with the
  **event** name; sending the step id is refused with a 400 that names both.
- **An agent folder stopped compiling.** It is reported and isolated; other
  folders keep working. `agentic-nexus agents` shows what loaded, and the raw
  manifest stays readable so it can be fixed.

## Restarts and data

Migrations apply on open, so a restart never meets an old schema (`db status` and
`db migrate` exist for operators). Workflow runs are a write-ahead log: a restart
resumes without re-running completed steps — but a step **in flight** when the
process died runs again, so treat steps as at-least-once. Schedules are durable:
a tick is recorded before the turn runs, so a restart cannot double-fire, and
ticks missed while down are skipped and logged rather than replayed in a burst.

## Backups

Back up the SQLite file (or your Postgres) and the agent folders — that is the
whole state. Agent folders are also worth having in git, which is where the
self-extension feature commits its changes anyway.
