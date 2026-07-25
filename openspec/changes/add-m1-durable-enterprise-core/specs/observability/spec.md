# observability

## ADDED Requirements

### Requirement: Traces come from the runtime hooks
The platform SHALL emit an OTel span per agent turn with child spans for LLM
calls and tool calls, carrying model, turn number, token counts, durations, and
errors, built on the runtime's existing hooks.

#### Scenario: Turn produces a span tree
- **WHEN** an agent turn makes one LLM call and one tool call
- **THEN** the recorded spans are one `agent.turn` parent with an `llm.call` and
  a `tool.call` child, correctly paired and timed

### Requirement: Prometheus metrics in every binary
The platform SHALL expose `/metrics` in Prometheus text format, merging platform
metric families with the runtime's own, without duplicate family declarations.

#### Scenario: Families merged
- **WHEN** platform and runtime both contribute metrics
- **THEN** the output parses as valid Prometheus text with each family declared
  once

### Requirement: Cost and tokens are queryable per dimension
Every LLM call SHALL write a ledger row, and aggregates SHALL be available by
tenant, agent, model, token, and node.

#### Scenario: Cost by agent
- **WHEN** runs from two agents complete
- **THEN** cost and token totals can be read per agent, and they reconcile with
  the per-run records

### Requirement: Export is configuration, not code
OTLP export SHALL be configured from the environment and disabled by default,
with tracing a no-op when unconfigured.

#### Scenario: Unconfigured
- **WHEN** no OTLP endpoint is set
- **THEN** runs behave identically and no exporter is started
