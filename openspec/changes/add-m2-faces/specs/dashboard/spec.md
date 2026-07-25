# dashboard

## ADDED Requirements

### Requirement: The dashboard ships inside the binary
The React dashboard SHALL be embedded in the binary and served by the platform
server, so a user needs no separate install, no CDN, and no second process. A
`go build` SHALL succeed with no npm toolchain present.

#### Scenario: dev opens a working UI
- **WHEN** `agentic-nexus dev` runs in a scaffolded project
- **THEN** the dashboard is served from the same address as the API and loads with
  no network access to any third party

#### Scenario: Go build without npm
- **WHEN** the repository is built with no npm installed
- **THEN** the build succeeds and the server still starts, serving a placeholder
  page rather than failing to compile

### Requirement: Node mode and fleet mode
The dashboard SHALL present this node's agents, runs, workflows and schedules in
node mode, and the hub's nodes with aggregated runs and cost in fleet mode. The
mode SHALL follow which routes the server has mounted, not a build flag.

#### Scenario: hub mode adds the fleet
- **WHEN** the server runs with hub mode enabled
- **THEN** the dashboard shows the fleet view; without hub mode it does not offer
  a broken link to it

### Requirement: Every page reads an existing API route
No dashboard page SHALL depend on an endpoint invented solely for it; each page
renders data the documented HTTP API already returns.

#### Scenario: a gap is fixed in the API
- **WHEN** a page needs data no route returns
- **THEN** the route is added to the public API (and to the CLI and SDK surfaces),
  rather than a private dashboard-only endpoint

### Requirement: Chat and run inspection
An agent page SHALL stream a run over the resumable SSE stream, and a run page
SHALL show the grounding verdict together with the evidence it was measured
against.

#### Scenario: reconnect mid-run
- **WHEN** the browser reconnects while a run is still producing output
- **THEN** the stream resumes from the last received event with no gap and no
  duplicate

#### Scenario: an unsupported answer is inspectable
- **WHEN** a run's verdict is unsupported
- **THEN** the page shows which claims were flagged and which passages were
  retrieved

### Requirement: Workflow visibility and resume
A workflow run page SHALL show its steps with per-step status and verdict, and a
suspended run SHALL show what event it is waiting for with a control to deliver it.

#### Scenario: resume from the UI
- **WHEN** a suspended run is resumed from the dashboard
- **THEN** the run continues without re-executing completed steps

### Requirement: Ops view
The dashboard SHALL render cost and token totals by agent, model, token and node,
plus verdict trend and budget burn, from the cost ledger.

#### Scenario: cost by agent reconciles
- **WHEN** the ops view shows spend per agent
- **THEN** the figures equal the ledger rows they summarise

### Requirement: Editing writes the folders
Creating or editing an agent in the dashboard SHALL write the agent folder on
disk, and an agent whose manifest declares code ownership SHALL be read-only in
the UI.

#### Scenario: UI-created agent is a folder
- **WHEN** an agent is created in the dashboard
- **THEN** an `agents/<name>/` folder exists with a valid manifest and the agent
  is runnable from the CLI

#### Scenario: code-managed agent
- **WHEN** an agent folder is marked as code-managed
- **THEN** the dashboard shows it without edit controls
