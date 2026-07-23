# Spike registry

Throwaway proofs under `spikes/` — each a self-contained Go module with tests, local
`replace` directives to sibling clones (toolnexus / rag-cite-nexus), fake upstreams via
`httptest`, no real keys ever. A spike's output is its **verdict + friction list**, fed
back into the ADRs.

## Wave 1 — 2026-07-23 · ADR 0002 seams — ALL PASS

| # | Dir | Proves | Verdict |
|---|---|---|---|
| S1 | `s1-llm-gateway` | hub LLM gateway: toolnexus agent through a key-injecting, budgeted proxy with only a BaseURL change | ✅ pass (node token rides bearer for free; 429 must be non-retryable) |
| S2 | `s2-folder-agent` | `agent.yaml`+`SOUL.md` → running agent, no toolnexus fork | ✅ pass (`ComposeSoul`+`agents.New`; provider is runtime- not Spec-level → strengthens `provider: hub`) |
| S3 | `s3-enroll` | enrollment protocol v0 + `/fleet` single-pane on SQLite | ✅ pass (protocol doc in spike README) |
| S4 | `s4-gate-hook` | citenexus deterministic faithfulness gate from an AfterLLM-shaped hook | ✅ pass (flag today; annotate/refuse needs AfterLLMOverride upstream or Run-boundary gating; default=annotate) |

## Wave 2 — 2026-07-23 · enterprise/IT-team pillars ("competitor proof")

| # | Dir | Proves | Kill criterion |
|---|---|---|---|
| S5 | `s5-otel-hooks` | full OTel trace of an agent turn (LLM spans + tool spans, token/model attrs) built ONLY from toolnexus's 4 hooks; export verified in-memory | hooks lack the data/ordering to form coherent spans |
| S6 | `s6-metrics` | platform Prometheus endpoint merging toolnexus `OnMetric`/metrics text with our own counters (runs, gateway spend) | metric seam too coarse for per-agent series |
| S7 | `s7-llm-judge` | evals kernel: `Scorer` interface; LLM-as-judge scorer (rubric → JSON score via fake LLM) + the S4 deterministic gate as scorer #2; scores persisted, queryable | ✅ PASS — parser armor modest (~60 lines: unmarshal → fence-unwrap → balanced-brace scan) + one retry-with-hint, cost bounded at 2 calls; scores table upserts on (run_id,scorer), per-agent averages proven |
| S8 | `s8-workflow-kernel` | yaml workflow (`then/parallel/branch/foreach`) → step-graph walker on goroutines; EVERY transition snapshotted to SQLite; kill mid-run → resume completes correctly | snapshot/resume correctness too hairy for a small engine (would argue for adopting) |
| S9 | `s9-goja-workflow` | same graph authored as `workflow.js` via embedded goja (sandboxed, no fs/net), compiling to the S8 graph | goja ergonomics/perf unacceptable |
| S10 | `s10-sse-resume` | streaming run endpoint (SSE) with `Last-Event-ID` resumable replay from an in-memory stream cache | — (shape-finding) |
| S11 | `s11-authz` | token scopes + per-agent ACL middleware (`read/write/run/admin` per token, per-agent allowlist) incl. multi-tenant isolation test | — (shape-finding) |

Wave-2 verdicts land below each table row as they complete.

- **S10** ✅ shape found — per-run append-only log with monotonic IDs in a 1024-cap ring;
  `Subscribe(after)` does replay snapshot + live-channel registration under ONE lock (that's
  the whole no-gap/no-dupe guarantee); HTTP layer is a thin SSE framer (`id:`/`event:`/`data:`,
  flush per live event, `X-Accel-Buffering: no`). Slow consumers are dropped and recover via
  `Last-Event-ID` — the ring is the single recovery path. See `spikes/s10-sse-resume/README.md`.
- **S11** ✅ shape found — `Token{tenant, scopes⊆{read,write,run,admin}, agents allowlist|"*"}`;
  `Authorize(store, scope, agentFromPath)` as plain net/http middleware (401 unknown → 403 scope
  → 403 allowlist), full Identity stamped in context. Isolation is two-layer: allowlist 403s at
  the middleware, but resources resolve tenant-scoped `(tenant, name)` so cross-tenant names 404
  (invisible, no existence oracle). Minted tokens pin to the minter's tenant.
  See `spikes/s11-authz/README.md`.

- **S8 ✅ pass** — yaml (`defs` + sequential `flow` of step/parallel/branch/foreach/wait
  nodes) → validated `Graph`; engine snapshots every transition (runs/steps/events tables,
  write-ahead) before proceeding. Crash simulated by ctx-abort mid-step-3: row left
  `running`, new engine `Resume` skipped done steps (executed exactly once total), completed
  the rest; `wait:` + `ResumeEvent` works. No ordering/race pain — kill criterion not hit.
  One rule made resume trivial: outputs are JSON-normalized on write, so fresh and resumed
  runs see identical types.
- **S9 ✅ pass** — `workflow("x").step().then().parallel().branch().foreach().wait()` in a
  bare goja VM (only `workflow` injected; no require/process by construction) compiles to a
  graph `reflect.DeepEqual` to the yaml one; S8 imported cleanly via `replace` (no struct
  duplication); identical execution order + outputs on the S8 engine. Eval cost: ~85µs cold,
  ~30µs avg incl. fresh VM — negligible. Kill criterion not hit.

- **S5 ✅ pass** — coherent trace (agent.turn → 2× llm.call + tool.call) from the 4 hooks
  alone. Parenting rides the ctx (toolnexus forwards the Run ctx to every hook); Before/After
  pairing needs keyed maps (LLM by `Turn`, tools by call `ID` — required, tool calls run
  concurrently). Token attrs from `AfterLLMEvent.Response["usage"]`; hooks are Client-level
  only (agents.Runtime doesn't expose them).
- **S6 ✅ pass** — seam is fine-grained enough. `OnMetric` fires semantic llm/tool/run events
  with tokens/model but NO agent identity → per-agent series via closing over the agent name
  per client sink. `Client.Metrics()` text is per-client + unlabeled; concatenating N clients
  duplicates families, so the page appends exactly one toolnexus source.
