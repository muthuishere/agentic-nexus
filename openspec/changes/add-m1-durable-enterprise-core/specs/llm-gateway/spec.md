# llm-gateway

## ADDED Requirements

### Requirement: The hub provides the LLM API
The gateway SHALL expose OpenAI- and Anthropic-dialect endpoints, injecting
provider credentials server-side from environment variable names, so an enrolled
agent needs only a base URL and never holds a provider key.

#### Scenario: Agent runs through the gateway
- **WHEN** an agent's base URL points at the gateway and it presents its node
  token
- **THEN** the turn completes, the caller's token is stripped before the upstream
  call, and the provider credential is injected server-side

#### Scenario: Credentials never leak
- **WHEN** any gateway call is audited, logged, cached, or errors
- **THEN** no provider credential value appears in the row, log, cache entry, or
  error message

### Requirement: Allowlists and budgets are enforced, and denials are terminal
The gateway SHALL enforce per-token model allowlists and per-token/per-agent
budgets with reset windows. A denial SHALL be returned as a non-retryable,
machine-readable response so the client does not exhaust retry tiers.

#### Scenario: Over budget
- **WHEN** a token exceeds its budget window
- **THEN** the request is denied with a terminal status and a reason, the denial
  is audited, and no upstream call is made

#### Scenario: Model not allowlisted
- **WHEN** a token requests a model outside its allowlist
- **THEN** the request is denied terminally and audited

### Requirement: Fallback chains and response caching
The gateway SHALL support ordered model fallback, advancing only on upstream 5xx
or timeout, and an opt-in exact-match response cache with a TTL.

#### Scenario: Primary provider fails
- **WHEN** the first candidate returns 503 and the second succeeds
- **THEN** the caller receives the successful response and the audit records the
  attempt sequence

#### Scenario: Bad request is not retried elsewhere
- **WHEN** a candidate returns 400
- **THEN** the error is returned as-is and no other candidate is tried

#### Scenario: Cache hit
- **WHEN** an identical request repeats within the TTL for a cache-enabled token
- **THEN** the cached response is returned, metered as a hit with zero upstream
  cost, and no upstream call is made

### Requirement: Every call is metered and attributable
The gateway SHALL write an audit row and a cost-ledger row per call — including
denials and cache hits — attributable to tenant, token, agent, model, and node.

#### Scenario: Attribution
- **WHEN** several agents on different nodes call through one gateway
- **THEN** usage can be aggregated by any of tenant, token, agent, model, or node
