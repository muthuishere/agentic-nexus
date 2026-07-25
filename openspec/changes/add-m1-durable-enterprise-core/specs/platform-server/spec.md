# platform-server

## ADDED Requirements

### Requirement: Workflow API
The server SHALL expose workflow definitions, start a workflow run, read a run,
stream a run resumably, and resume a suspended run with an event — reusing the
existing run-stream mechanism.

#### Scenario: Stream a workflow run
- **WHEN** a client streams a workflow run and reconnects with the last event id
- **THEN** it receives the unseen events with no gap and no duplicate

### Requirement: Hub and metrics routes
When hub mode is enabled the server SHALL mount the enrollment, ingest, and
fleet routes; `/metrics` SHALL be exposed subject to configured authorization.

#### Scenario: Hub mode off
- **WHEN** hub mode is disabled
- **THEN** the hub routes are absent and the rest of the API is unaffected

### Requirement: Request-context dependency injection
The effective model, tools, and instructions for a run SHALL resolve per request
from the authenticated identity and the request itself, with precedence:
permitted request overrides, then tenant policy, then folder manifest, then
platform default.

#### Scenario: Two tenants, one folder
- **WHEN** tokens from two tenants with different policies run the same agent
  folder
- **THEN** each run uses its own tenant's effective model and instructions

#### Scenario: Override without scope
- **WHEN** a request overrides the model but its token lacks the permitting scope
- **THEN** the override is refused and the resolution proceeds without it
