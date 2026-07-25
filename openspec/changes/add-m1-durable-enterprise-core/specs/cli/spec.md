# cli

## ADDED Requirements

### Requirement: workflow verbs
The CLI SHALL list workflows, run one to completion, resume one by run id, and
print the run record with `--json`, exiting non-zero on failure.

#### Scenario: Resume from the CLI
- **WHEN** `workflow run --resume <run-id>` is invoked for an interrupted run
- **THEN** the run continues without re-executing completed steps

### Requirement: join and fleet verbs
`agentic-nexus join <hub>` SHALL enroll the node, persist the hub URL and the
per-node token, and report the result; `agentic-nexus fleet` SHALL list the
fleet from the configured hub.

#### Scenario: Join then see the node
- **WHEN** a node joins a hub and the fleet is listed
- **THEN** the node and its agents appear with their liveness

#### Scenario: Join failure is explicit
- **WHEN** enrollment is rejected
- **THEN** nothing is persisted, the reason is on stderr, and the exit code is
  non-zero

### Requirement: Hub, gateway, and telemetry configuration
Hub mode, gateway settings, and OTLP export SHALL be configurable through the
existing precedence (flags over environment over nexus.yaml over defaults), and
`dev` SHALL keep working with none of them set.

#### Scenario: Zero-config dev unaffected
- **WHEN** `dev` runs in a project with no hub, gateway, or telemetry settings
- **THEN** it starts exactly as before
