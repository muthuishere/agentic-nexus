# cli

## ADDED Requirements

### Requirement: Inspection verbs
The CLI SHALL provide `agents`, `runs` and `logs` for terminal inspection of the
same data the dashboard renders, with `--json` for machine consumption.

#### Scenario: runs from the terminal
- **WHEN** `agentic-nexus runs --agent support --json` is run
- **THEN** stdout is a JSON array of that agent's runs with their verdicts

### Requirement: Database verbs
The CLI SHALL provide `db migrate` and `db status`; migrations SHALL also apply
automatically on server start, so the verbs are for operators, not a prerequisite.

#### Scenario: status on a fresh project
- **WHEN** `db status` runs before any server has started
- **THEN** it reports the pending migrations and exits zero

### Requirement: Worker profile
`--worker` SHALL run the scheduler and hub reporting without serving the API, so a
node can process scheduled work without exposing an endpoint.

#### Scenario: worker serves no API
- **WHEN** the platform starts with `--worker`
- **THEN** scheduled runs still fire and no HTTP port is bound
