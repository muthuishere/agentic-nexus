# S6 — platform /metrics merging toolnexus metrics with platform counters

Stdlib only — the Prometheus text exposition format is hand-rendered (no
client_golang), same approach toolnexus itself takes.

Verdict: **PASS** — see the wave-2 report. The seam is fine-grained enough:
`ClientOptions.OnMetric` fires semantic "llm"/"tool"/"run" events, and per-agent
series come from closing over the agent name per client sink (the events carry
no agent identity themselves). `Client.Metrics()` text is per-client and
unlabeled, so the page appends exactly ONE toolnexus source — concatenating
several would duplicate metric families.
