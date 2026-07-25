# workflows

## ADDED Requirements

### Requirement: A workflow is a file with two authoring tiers
The platform SHALL load workflows from files: `workflow.yaml` (declarative) and
`workflow.js` (goja builder). Both tiers SHALL compile to the same graph model,
and the engine SHALL execute only that graph model.

#### Scenario: Tier equality
- **WHEN** the same workflow is authored as yaml and as JS
- **THEN** both compile to graphs that are structurally equal, and executing
  either produces the same step sequence

#### Scenario: JS runs only at compile time
- **WHEN** a `workflow.js` is compiled
- **THEN** the JS VM builds the graph with no I/O bindings available and is
  discarded before execution begins

### Requirement: Workflow runs are durable and resumable
The engine SHALL record each step as running BEFORE executing it and as
done/failed with its output snapshot after, and SHALL resume an interrupted run
without re-executing completed steps.

#### Scenario: Crash mid-run
- **WHEN** a run is cancelled after step A completes and during step B
- **THEN** a new engine resuming that run id skips step A, re-enters step B, and
  completes the run

#### Scenario: Suspend for a human
- **WHEN** a run reaches a `wait` step
- **THEN** the suspension is persisted and the call returns; a later
  resume-with-event continues the same run from that step

### Requirement: Control flow and step kinds
Workflows SHALL support sequential steps, `parallel`, `branch`, `foreach`, and
`wait`; steps SHALL be able to invoke an agent, a tool, an HTTP endpoint, or
another workflow, with a per-step failure policy of retry, continue, or fail.

#### Scenario: Branch selects one path
- **WHEN** a branch condition matches the second case
- **THEN** only that case's steps execute and the others are recorded as skipped

### Requirement: Refs are data, not code
Step inputs SHALL interpolate `${steps.<id>.output.<field>}`, `${item}`,
`${run.input.<field>}`, and `${env.<NAME>}` against the run snapshot. A
reference that cannot be resolved SHALL be an error.

#### Scenario: Unresolvable reference
- **WHEN** a step references an output field that does not exist
- **THEN** the step fails with an explicit error and never substitutes an empty
  string

### Requirement: Per-step verification
A step MAY declare `verify:`, applying the deterministic grounding gate to that
step's output, and the verdict SHALL be persisted with the step.

#### Scenario: Unsupported step output
- **WHEN** a verified step produces output unsupported by its evidence
- **THEN** the step's persisted verdict is unsupported and the configured mode
  decides whether the run continues

### Requirement: Run anywhere
The CLI SHALL run a workflow file to completion in one process, print the run
record with `--json`, and exit non-zero when the run fails.

#### Scenario: CI runner
- **WHEN** `agentic-nexus workflow run wf.yaml --json` is executed and a step
  fails
- **THEN** stdout carries the run record, the error goes to stderr, and the exit
  code is non-zero
