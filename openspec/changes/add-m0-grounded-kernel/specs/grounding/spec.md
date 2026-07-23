# grounding

## ADDED Requirements

### Requirement: citenexus docs grounding tool
When a manifest declares `grounding.docs: true` the platform SHALL expose a
`grounding_docs` tool to that agent that retrieves verbatim passages (with
source paths) from the agent folder's `docs/` directory using citenexus's
zero-model retrieval tier. Passages returned during a run SHALL be captured
into the run's evidence buffer.

#### Scenario: Docs query returns passages
- **WHEN** an agent with docs grounding calls grounding_docs with a query whose
  answer exists in docs/
- **THEN** the tool returns at least one verbatim passage with its source path

#### Scenario: Empty corpus degrades cleanly
- **WHEN** docs/ is missing or empty
- **THEN** the tool returns a no-evidence result, not an error crash

### Requirement: ctx-optimize code grounding tool
When a manifest declares `grounding.code: <path>` the platform SHALL expose a
`grounding_code` tool that shells out to the `ctx-optimize` CLI (query, card,
affected verbs) against that path. A missing binary SHALL produce a clear tool
error result without crashing the platform.

#### Scenario: Missing binary degrades
- **WHEN** ctx-optimize is not on PATH and the tool is invoked
- **THEN** the tool result is an error explaining ctx-optimize is unavailable

### Requirement: Deterministic verifier gate at the Run boundary
The platform SHALL verify each run's final answer against the run's evidence
buffer using citenexus `gate.IsSupported` per sentence-claim (a claim passes if
any single passage supports it). Modes: `off`, `annotate` (default when docs
grounding is on), `refuse`. Annotate SHALL append an unsupported-claims marker
to the answer; refuse SHALL replace the answer with the citenexus pinned
refusal only when no evidence passage has relevance overlap. The verdict SHALL
be persisted as a score row (scorer = "grounded-gate") for the run. The gate
SHALL make no LLM calls.

#### Scenario: Supported answer passes untouched
- **WHEN** every claim in the answer is supported by an evidence passage
- **THEN** the answer is unchanged and the score verdict is supported

#### Scenario: Unsupported claim annotated
- **WHEN** mode is annotate and one claim lacks support
- **THEN** the answer gains an unsupported-claims annotation listing that claim
  and the score verdict is unsupported

#### Scenario: No relevant evidence refused
- **WHEN** mode is refuse and no evidence passage overlaps the answer
- **THEN** the answer is replaced by the pinned refusal text
