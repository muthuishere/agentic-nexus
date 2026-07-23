# platform-server

## ADDED Requirements

### Requirement: Agents API
The server SHALL expose `GET /api/agents` returning the registered agents
(name, does, model, grounding summary) and `GET /api/agents/{name}` returning
one agent's manifest detail. Unknown names SHALL return 404.

#### Scenario: List agents
- **WHEN** two agents are registered and a read-scoped client calls GET /api/agents
- **THEN** the response is 200 with both agents' name and does

#### Scenario: Unknown agent
- **WHEN** GET /api/agents/nope is called
- **THEN** the response is 404

### Requirement: Run API with resumable SSE
`POST /api/agents/{name}/runs` SHALL start a run and stream its events as SSE
(`id:`/`event:`/`data:` frames; event types chunk, status, done) from a
per-run append-only log with monotonic IDs held in a fixed-capacity ring.
`GET /api/runs/{id}/stream` SHALL replay events after the `Last-Event-ID`
cursor and then tail live events with no gap and no duplicate.

#### Scenario: Stream a run
- **WHEN** a run-scoped client POSTs a prompt to /api/agents/{name}/runs
- **THEN** it receives SSE frames ending with an event of type done

#### Scenario: Resume after disconnect
- **WHEN** a client reconnects to /api/runs/{id}/stream with Last-Event-ID = N
- **THEN** it receives every retained event with ID > N exactly once, in order

### Requirement: Runs history API
The server SHALL expose `GET /api/runs` (filterable by agent) and
`GET /api/runs/{id}` backed by the store's runs partition, including status,
answer, token usage, and verifier verdict.

#### Scenario: Completed run appears in history
- **WHEN** a run completes and GET /api/runs?agent=X is called
- **THEN** the run's record with status and verdict is in the response

### Requirement: Token auth with scopes and per-agent ACLs
The server SHALL authenticate via `Authorization: Bearer` tokens carrying
scopes ⊆ {read, write, run, admin} (admin implies all) and a per-agent
allowlist ("*" = all). Missing/unknown tokens SHALL yield 401; insufficient
scope or non-allowlisted agent SHALL yield 403. In `serve` mode at least one
token MUST be configured; `dev` mode MAY disable auth on loopback.

#### Scenario: Scope enforced
- **WHEN** a token with only read scope POSTs to /api/agents/{name}/runs
- **THEN** the response is 403

#### Scenario: Agent allowlist enforced
- **WHEN** a run-scoped token allowlisted for agent A targets agent B
- **THEN** the response is 403

#### Scenario: Serve refuses to start without tokens
- **WHEN** `agentic-nexus serve` starts with no token configured
- **THEN** startup fails with an explanatory error

### Requirement: A2A and MCP passthrough
The server SHALL mount toolnexus `Toolkit.Serve` handlers so registered agents
remain reachable over A2A and the toolkit's tools over MCP, without
reimplementing either protocol.

#### Scenario: A2A card served
- **WHEN** the A2A agent-card path is fetched from the platform server
- **THEN** the toolnexus-generated card is returned
