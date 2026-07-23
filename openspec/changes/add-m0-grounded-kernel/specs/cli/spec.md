# cli

## ADDED Requirements

### Requirement: init scaffolds a project
`agentic-nexus init [dir]` SHALL create a `nexus.yaml` config, an example agent
folder (`agents/example/` with agent.yaml, SOUL.md, docs/), and SHALL not
overwrite existing files.

#### Scenario: Fresh init
- **WHEN** init runs in an empty directory
- **THEN** nexus.yaml and agents/example/agent.yaml exist and the example
  compiles

#### Scenario: Init refuses to clobber
- **WHEN** init runs where nexus.yaml already exists
- **THEN** it exits with an error and changes nothing

### Requirement: dev and serve start the platform server
`agentic-nexus dev` SHALL start the server with hot reload enabled and auth
optional on loopback; `agentic-nexus serve` SHALL start it with reload off and
token auth required. Both SHALL log the bound address and discovered agents.

#### Scenario: Dev starts without tokens
- **WHEN** dev runs on loopback with no tokens configured
- **THEN** the server starts and the API answers

### Requirement: run executes one agent turn
`agentic-nexus run <agent> <prompt>` SHALL compile the agent folder, execute
one turn (grounding + verifier applied), print the answer (or the full run
record with `--json`), and exit 0 on success / non-zero on failure — making
any CI a runner.

#### Scenario: JSON output
- **WHEN** run is invoked with --json and the turn succeeds
- **THEN** stdout is a JSON object containing answer, status, and verifier
  verdict, and the exit code is 0

#### Scenario: Failure exit code
- **WHEN** the named agent does not exist
- **THEN** the exit code is non-zero and the error goes to stderr

### Requirement: Config precedence
Configuration SHALL resolve as flags over environment (NEXUS_*) over
nexus.yaml over built-in defaults.

#### Scenario: Flag beats file
- **WHEN** nexus.yaml sets port 4000 and --port 5000 is passed
- **THEN** the server binds 5000
