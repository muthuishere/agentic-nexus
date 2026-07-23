# agent-folders

## ADDED Requirements

### Requirement: Agent folder compilation
The platform SHALL compile a directory containing `agent.yaml` into a runnable
toolnexus agent using `agents.ComposeSoul` for persona composition and
`agents.New` for construction, without forking toolnexus. The manifest field
`does` is REQUIRED; `name` defaults to the folder basename.

#### Scenario: Valid folder compiles
- **WHEN** a folder contains a valid `agent.yaml` (with `does`) and a `SOUL.md`
- **THEN** compilation produces an agent whose Spec carries the manifest's does,
  model, and budget, and whose soul includes the SOUL.md content

#### Scenario: Missing does is rejected
- **WHEN** `agent.yaml` omits `does`
- **THEN** compilation fails with an error naming the missing field

#### Scenario: Unknown manifest keys are rejected
- **WHEN** `agent.yaml` contains an unrecognized top-level key
- **THEN** compilation fails with an error naming the unknown key

### Requirement: Discovery of the agents directory
The platform SHALL discover every immediate subdirectory of the configured
`agents/` root that contains an `agent.yaml` and register each compiled agent
by name. A folder that fails to compile SHALL be reported as an error without
preventing sibling folders from loading.

#### Scenario: Multiple agents discovered
- **WHEN** `agents/` contains three valid agent folders
- **THEN** all three agents are registered and listable by name

#### Scenario: One broken folder does not break the rest
- **WHEN** one folder has invalid yaml and two are valid
- **THEN** the two valid agents load and the broken folder is reported with its
  parse error

### Requirement: Hot reload in dev mode
In dev mode the platform SHALL detect changes to files inside agent folders
(polling, interval ≤ 2s) and recompile the affected agent; new folders SHALL be
added and deleted folders removed from the registry.

#### Scenario: Edited manifest reloads
- **WHEN** an agent's `agent.yaml` is modified while dev mode runs
- **THEN** within the polling interval the registry serves the recompiled agent

### Requirement: Skills are toolnexus-native
When an agent folder contains a `skills/` directory the platform SHALL pass it
to the toolnexus toolkit as a skills root so SKILL.md skills load verbatim.

#### Scenario: Dropped-in skill becomes a tool
- **WHEN** a folder `skills/greet/SKILL.md` exists in an agent folder
- **THEN** the compiled agent's toolkit exposes the skill tool
