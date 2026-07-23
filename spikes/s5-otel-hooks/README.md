# S5 — OTel trace of an agent turn from toolnexus's 4 hooks

Deps: `go.opentelemetry.io/otel` + `sdk` (+ its `trace/tracetest` in-memory
SpanRecorder) — the standard, vendor-neutral tracing API; the SDK is test-only
here (in-memory export), no exporter/network dep.

Verdict: **PASS** — see the wave-2 report. Parenting rides the ctx toolnexus
forwards to every hook; Before/After pairing needs keyed maps (Turn for LLM,
tool-call ID for tools — IDs required because tool calls run concurrently).
