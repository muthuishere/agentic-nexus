# self-extension

## ADDED Requirements

### Requirement: Mutation tools are opt-in per folder
An agent SHALL receive agent/skill/wiki mutation tools only when its manifest
declares `manage:` with the matching capability; otherwise it has none.

#### Scenario: No manage key
- **WHEN** an agent without `manage:` runs
- **THEN** no mutation tool is present in its toolkit

### Requirement: Validate before apply
Every mutation SHALL be written to a temporary overlay and validated by the real
manifest parser and compiler before being applied. An invalid mutation SHALL
change nothing on disk and SHALL return its error to the agent.

#### Scenario: Invalid agent.yaml
- **WHEN** an agent proposes a manifest that fails validation
- **THEN** the project is unchanged and the tool result explains the failure so
  the agent can correct it

#### Scenario: Valid new agent
- **WHEN** an agent creates a valid agent folder
- **THEN** the folder exists, discovery picks it up, and it is runnable

### Requirement: Mutations are recorded and reversible
Each applied mutation SHALL be diffed and git-committed with the originating run
id, and SHALL appear in that run's record. When the project is not a git
repository the mutation SHALL still apply and the commit SHALL be skipped
cleanly.

#### Scenario: Commit carries the run id
- **WHEN** a mutation is applied in a git project
- **THEN** a commit exists whose message references the run id and whose diff is
  exactly that mutation

### Requirement: No self-approval
An agent SHALL NOT be able to mark its own output verified; verification stays
outside the agent's loop.

#### Scenario: Agent attempts self-approval
- **WHEN** a managing agent runs
- **THEN** no tool is available that sets a verifier verdict
