# store

## ADDED Requirements

### Requirement: Single SQLite database with domain partitions
The platform SHALL persist to one SQLite database file (pure-Go driver,
modernc.org/sqlite) containing domain partitions: conversations,
stored_agents, runs, scores, schedules. Schema SHALL be created idempotently
on open. Timestamps SHALL be RFC3339 UTC.

#### Scenario: Fresh open creates schema
- **WHEN** the store opens a path that does not exist
- **THEN** the database is created with all partitions and reopening succeeds

### Requirement: ConversationStore seam
The conversations partition SHALL implement the toolnexus `ConversationStore`
interface so agent transcripts survive process restarts; only completed turns
commit.

#### Scenario: Transcript survives reopen
- **WHEN** a conversation's turns are appended and the store is closed and reopened
- **THEN** loading the conversation returns the same turns in order

### Requirement: Run records
The runs partition SHALL record one row per run: id, agent, prompt, status
(running | succeeded | failed), answer, tokens, turns, verifier verdict,
started_at, finished_at. Listing SHALL support filtering by agent and status,
newest first.

#### Scenario: Run lifecycle recorded
- **WHEN** a run starts and later completes
- **THEN** the row exists with status running before completion and its final
  status, answer, and verdict after

### Requirement: Scores partition
The scores partition SHALL upsert on (run_id, scorer) with fields agent, value,
verdict, reason, created_at, and support per-agent aggregate queries.

#### Scenario: Upsert on rescore
- **WHEN** the same (run_id, scorer) is saved twice
- **THEN** one row remains, holding the second write's values
