# Spike S3 — Enroll + fleet list (ADR 0002)

Throwaway spike proving the **enrollment protocol v0** and the **single-pane fleet data
model** (ADR 0002, decisions 2–4). Tiny hub: stdlib `net/http` + SQLite
(`modernc.org/sqlite`, pure Go). The wire shapes below are the spike's real output.

Run: `go test ./...`

## Auth

One shared bearer token for the whole spike (`NewHub(path, token)`).

- All `POST`s require `Authorization: Bearer <token>`.
- `POST /enroll` **also** accepts the token in the body (`token` field) — that is the
  value a person pastes from the dashboard on first join; either location suffices.
- `GET /fleet` is unauthenticated in the spike. Real impl: read scope required.

Real impl: per-node tokens minted at enroll (the shared token is only the *enrollment*
secret; the response should return a node-scoped credential).

## Endpoints

### POST /enroll — register a node and its full agent roster

```json
{
  "node": "laptop-muthu",
  "token": "…",
  "agents": [
    {"name": "researcher", "kind": "node", "url": "http://10.0.0.5:8801/a2a",
     "labels": {"team": "platform"}},
    {"name": "release-notes", "kind": "skill", "labels": {"source": "SKILL.md"}}
  ]
}
```

- `kind` ∈ `node | a2a | skill` — the three shapes of ADR 0002 decision 3.
- `url` is the A2A endpoint; optional (skills wrapped by a local node may have none).
- `labels` is a free-form string map (ownership, routing, team).
- **Idempotent, replace-set semantics**: re-enrolling the same `node` name keeps its id
  and replaces the agent roster with exactly the list sent (agents omitted are dropped).
  Enroll also counts as a heartbeat.

Response `200`:

```json
{"node_id": 1, "node": "laptop-muthu", "agents": 2, "renewed": false}
```

### POST /heartbeat — liveness

```json
{"node": "laptop-muthu"}
```

Response `200`: `{"ok": true, "last_seen": "2026-07-23T10:02:30Z"}` ·
`404` if the node never enrolled.

### POST /runs — append a run record

```json
{
  "node": "laptop-muthu",
  "agent": "researcher",
  "workflow": "daily-brief",
  "status": "succeeded",
  "started": "2026-07-23T10:00:00Z",
  "ended": "2026-07-23T10:00:25Z",
  "receipt": {"tokens": 1234, "model": "hub/gpt"}
}
```

- `status` is a free string in the spike; suggested vocabulary `running | succeeded | failed`.
- `workflow`, `ended`, `receipt` optional. `receipt` is opaque JSON, stored verbatim.
- Append-only; response `200`: `{"run_id": 7}`.

### GET /fleet — THE single-pane data model

```json
{
  "generated_at": "2026-07-23T10:03:30Z",
  "liveness_window_seconds": 90,
  "nodes": [
    {
      "id": 1, "name": "laptop-muthu",
      "enrolled_at": "2026-07-23T10:00:00Z",
      "last_seen": "2026-07-23T10:02:30Z",
      "live": true,
      "agents": [
        {"name": "researcher", "kind": "node", "url": "http://10.0.0.5:8801/a2a",
         "labels": {"team": "platform"}}
      ],
      "recent_runs": [
        {"agent": "researcher", "workflow": "daily-brief", "status": "succeeded",
         "started": "2026-07-23T10:00:00Z", "ended": "2026-07-23T10:00:25Z",
         "receipt": {"tokens": 1234, "model": "hub/gpt"},
         "reported_at": "2026-07-23T10:00:30Z"}
      ]
    }
  ]
}
```

- `live` = `now − last_seen ≤ liveness_window` (default 90 s), computed at read time
  from an **injectable clock** (`WithClock`) — no `time.Now` in liveness logic, so
  staleness is unit-testable.
- `recent_runs` capped at 20 per node, newest first.
- All timestamps RFC 3339 UTC.

## Schema (SQLite)

```sql
nodes  (id PK, name UNIQUE, enrolled_at, last_seen)
agents (id PK, node_id FK→nodes ON DELETE CASCADE, name, kind CHECK node|a2a|skill,
        url, labels JSON-text, UNIQUE(node_id, name))
runs   (id PK, node_id FK→nodes, agent, workflow, status, started, ended,
        receipt JSON-text, reported_at)  -- index (node_id, reported_at DESC)
```

## Notes for the real implementation

- **Per-node credentials**: enroll should mint and return a node token; the shared token
  becomes enrollment-only. Token scopes per ADR 0002 consequences.
- **Agents reference nodes by id, runs by name**: runs deliberately store the agent
  *name* string, not an FK — a run may arrive for an agent that has since been
  re-enrolled away; history must not be rewritten by roster changes.
- **Replace-set enroll** keeps the client dumb (declare current state, no diffing);
  revisit if partial updates are ever needed.
- **Liveness is read-side derived**, never stored — one source of truth (`last_seen`),
  no background sweeper needed.
- **`receipt` opaque** on purpose: the hub aggregates, it does not interpret; schema for
  receipts belongs to the run/receipt spec, not the enrollment protocol.
