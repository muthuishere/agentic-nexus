# hub

## ADDED Requirements

### Requirement: Enrollment is idempotent and roster-replacing
`POST /enroll` SHALL accept a node's full agent roster, replace any previous
roster for that node, double as a heartbeat, and mint a per-node token on first
use so the enrollment secret is never a runtime credential.

#### Scenario: Removing a folder removes the agent
- **WHEN** a node re-enrolls with one fewer agent
- **THEN** the fleet view no longer lists the removed agent

#### Scenario: Per-node token
- **WHEN** a node enrolls with the shared enrollment secret
- **THEN** the response carries a per-node token, and that token (not the
  enrollment secret) authenticates subsequent calls

### Requirement: Liveness is derived at read time
Node liveness SHALL be computed from `last_seen` when the fleet is read, with no
background sweeper.

#### Scenario: Node goes quiet
- **WHEN** a node has not reported within the liveness window
- **THEN** the fleet view marks it offline while its history remains intact

### Requirement: Run ingest survives roster changes
`POST /runs` SHALL store run receipts keyed by agent name so history outlives
roster replacement.

#### Scenario: History after re-enroll
- **WHEN** a node re-enrolls and the agent is re-registered
- **THEN** previously ingested runs for that agent name are still listed

### Requirement: Fleet reads are tenant-scoped
`GET /fleet` SHALL return only the caller's tenant; a resource belonging to
another tenant SHALL answer 404, never 403.

#### Scenario: Cross-tenant probe
- **WHEN** a token from tenant A requests a node belonging to tenant B
- **THEN** the response is 404 and reveals no existence information

### Requirement: Nodes stay autonomous
A node SHALL continue running its agents when the hub is unreachable; only
hub-provided services pause.

#### Scenario: Hub down
- **WHEN** the hub is unreachable during a local run
- **THEN** the run completes locally and reporting resumes when the hub returns
