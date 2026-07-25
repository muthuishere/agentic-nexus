# notifications

## ADDED Requirements

### Requirement: Notification adapters
The platform SHALL define one notification adapter interface and ship a messenger
adapter, so run failures, budget breaches and workflows awaiting approval can
reach a human.

#### Scenario: workflow waiting on a human
- **WHEN** a workflow run suspends on a wait step and a subscription covers it
- **THEN** a notification is delivered carrying the run id and how to resume

#### Scenario: adapter unavailable
- **WHEN** the configured adapter cannot deliver
- **THEN** the platform logs the failure and the run is unaffected — notification
  is never on the critical path of a run

### Requirement: Subscriptions are configuration
What is notified, and where, SHALL be configuration rather than hard-coded
channels, and SHALL be visible in the dashboard.

#### Scenario: no adapter configured
- **WHEN** no notification adapter is configured
- **THEN** nothing is sent and no run behaves differently
