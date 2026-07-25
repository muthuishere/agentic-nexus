// Package obs is the platform's observability organ: OTel traces per agent
// turn, a hand-rolled Prometheus `/metrics` page that merges platform families
// with the runtime's own, and a cost/token ledger queryable per tenant, agent,
// model, token and node (design D9).
//
// # Why this package owns its own event types
//
// `internal/runtime` is the platform's SINGLE toolnexus choke point (ADR 0001
// consequences), so `obs` deliberately does NOT import toolnexus. Instead it
// declares a narrow PORT — LLMStart / LLMEnd / ToolStart / ToolEnd and
// MetricSample — that mirrors the four toolnexus lifecycle hooks and the
// `OnMetric` event one-for-one. The adapter that maps `tn.Hooks` and
// `tn.MetricEvent` onto these types is a ~20-line function that belongs in
// `internal/runtime`, next to every other toolnexus symbol.
//
// # Upstream gap (as of the M1 port)
//
// `agents.Options` / `agents.LLMOptions` expose NEITHER `Hooks` NOR
// `OnMetric` — both live on `tn.ClientOptions`, which the `agents` package
// builds internally. So an *agent* run (the path `internal/executor` takes)
// currently has no seam to attach this bridge to; only a directly built
// `tn.Client` does. `tn.MetricEvent` also carries no agent identity, which is
// why `Metrics.Sink` closes over the agent/tenant labels instead of reading
// them off the event. Both gaps need an upstream toolnexus change (surface
// `Hooks` + `OnMetric` on `agents.Options`); everything in this package is
// written against the port so that wiring is a one-line change when it lands.
//
// # Security
//
// Nothing here reads, stores, logs, span-attributes or exports a credential
// value. Tokens are identified by an opaque TokenID label; OTLP headers are
// read from the environment by NAME and the names alone are observable (see
// Config.String).
package obs
