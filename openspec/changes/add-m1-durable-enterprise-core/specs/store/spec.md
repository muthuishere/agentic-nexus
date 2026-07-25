# store

## ADDED Requirements

### Requirement: Two drivers behind one seam
The store SHALL support SQLite (default, zero-config) and Postgres behind the
same interface, applying the same ordered, idempotent migrations to both.

#### Scenario: Postgres hub
- **WHEN** the platform is configured with a Postgres DSN
- **THEN** the schema is created or verified and every store operation behaves as
  it does on SQLite

#### Scenario: Driver conformance
- **WHEN** the store conformance suite runs
- **THEN** it executes against SQLite always and against Postgres when a test DSN
  is configured, and reports Postgres as skipped rather than passing when it is
  not

### Requirement: M1 partitions
The store SHALL add partitions for workflow runs/steps/events, gateway audit,
budgets, LLM cache, fleet nodes and their agents and runs, and the cost ledger.

#### Scenario: Workflow step upsert
- **WHEN** a step is recorded running and later done
- **THEN** one row exists for (run id, step id) carrying the final state and
  output snapshot
