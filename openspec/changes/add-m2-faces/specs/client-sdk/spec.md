# client-sdk

## ADDED Requirements

### Requirement: A published TypeScript client over the HTTP API
The platform SHALL publish a TypeScript client covering agents, runs, workflows,
schedules, fleet and metrics, and the dashboard SHALL consume it — so the SDK
cannot drift from what the UI proves works.

#### Scenario: the dashboard uses the SDK
- **WHEN** the dashboard calls the platform
- **THEN** it does so through the published client, not through bespoke fetches

### Requirement: Streaming with resume
The client SHALL expose run and workflow streaming, and SHALL reconnect using the
last received event id.

#### Scenario: dropped connection
- **WHEN** a stream is interrupted and the client reconnects
- **THEN** it resumes from its last event id, receiving no duplicate and missing
  no event

### Requirement: Typed errors carry the platform's reasons
Client errors SHALL surface the platform's machine-readable reason (insufficient
scope, unknown agent, over budget, model not allowed) rather than a bare status.

#### Scenario: over budget
- **WHEN** a gateway call is denied for budget
- **THEN** the client raises an error exposing the terminal reason, and does not
  retry it
