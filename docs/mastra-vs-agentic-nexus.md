# Mastra vs agentic-nexus — subsystem map and the Go plan

*Working comparison, 2026-07-23. Sources: Mastra source exploration
(`~/Downloads/mastra-main`), toolnexus Go v0.10.0 inventory, citenexus (rag-cite-nexus)
audit, ctx-optimize. Companion to ADR 0001 and `docs/VISION.md`.*

Legend: ✅ shipped · 🟡 partial / compose-it-yourself · ⬜ absent (we build) · ✋ deliberately not doing.

| # | Subsystem | Mastra (TS) | toolnexus Go today | agentic-nexus plan (Go) |
|---|---|---|---|---|
| 1 | Central object | `new Mastra(config)` — config IS the plugin bus; runtime add/remove; boot recovery | ✅ `Toolkit` + `agents.New` (code-level, no platform registry) | `nexus.New(nexus.Config{...})` — same shape; adapter families as small Go interfaces (ADR 0001 §1) |
| 2 | Agents | `AgentConfig` w/ DynamicArgument fields, model fallback lists, sub-agents, HITL tool-approval | ✅ `agents.Spec` (Does/Tools/Soul/Team/Budget/WaitFor), sub-agents+budgets+durable resume, HITL §10 | ✅ inherit; add **declarative manifests** (yaml/json → Spec compiler) — the biggest gap |
| 3 | Stored agents (UI-created) | DB-backed agents via `editor` pkg + `/stored/agents` routes; code-defined = read-only in UI | ⬜ | Adopt the dual model verbatim: stored manifests in DB = editable; code-defined = read-only (ADR 0001 §2) |
| 4 | Tools | `createTool` + MCP + integrations packages | ✅ **stronger**: 7 sources behind one `Tool` iface (mcp/skill/native/http/custom/builtin/a2a) | Inherit as-is; grounding sources surface as tools (§6) |
| 5 | Memory | `MastraMemory`: threads, working memory, semantic recall (storage+vector+embedder) | 🟡 `ConversationStore{Get,Save}` seam (in-mem only), persona home + file memory | SQLite/Postgres composite store implementing the seams + platform list/query ifaces; semantic recall later via citenexus vector signal |
| 6 | RAG / grounding | Vector RAG: chunk→embed→similarity; no citations discipline, no abstention | ⬜ (extension hooks only) | **The differentiator — `GroundingSource` family** (see below): citenexus (documents, cite-or-abstain) + ctx-optimize (code graph, file:line). Vector RAG optional, later, behind the same iface |
| 7 | Workflows | TS builder `createStep/.then/.parallel/.branch/.dowhile/.waitForEvent`, snapshots, time-travel, evented engine | ⬜ (agent loop + `task` sub-agent verbs only) | **Three-tier files**: `workflow.yaml` (people + visual editor) / `workflow.js` (goja, no Node) / Go builder → one durable engine; runs resident, headless in CI, or embedded (see §Workflows below) |
| 8 | Server | Hono; every primitive auto-exposed REST+SSE; resumable streams via server cache | ✅ A2A + MCP inbound (`Toolkit.Serve`); no REST/registry/auth | Wrap Serve: registry + REST+SSE (stdlib `net/http`), UI-first API, auth provider iface (authenticateToken/authorizeUser analogue) |
| 9 | Dashboard UI | Vite/React Studio: chat, workflows, traces, scorers, logs, stored-agent editing, agent-builder meta-agent | ⬜ | **React dashboard for normal people** (create agents via forms → stored manifests, chat SSE, run history) + dev views (read-only code agents, traces, tools); one SPA via `embed.FS` — M2 |
| 10 | Evals / scorers | `MastraScorer`, ON_EVALUATION hooks, datasets/experiments UI | ⬜ (4 hooks exist as the seam) | M3: LLM-judge + heuristic scorers over run records. **Bonus Mastra can't match: citenexus's deterministic faithfulness gate as a free, no-LLM scorer** (see below) |
| 11 | Observability | Adapter packages (langfuse/datadog/otel-*), traces UI | 🟡 Prometheus text + OnMetric | OTel Go SDK over the 4 hooks — M1 |
| 12 | Storage adapters | 10+ DBs, domain-partitioned behind one composite store | 🟡 seams only | SQLite first, Postgres second, same domain partitioning (conversations/tasks/stored-agents/runs/scores); no adapter zoo |
| 13 | Deployers | Vercel/Netlify/CF bundlers | n/a | **Go's edge**: one static binary; container/systemd/Fly recipes — M3, mostly docs not code |
| 14 | Auth | `MastraAuthProvider` + clerk/auth0/workos/... packages | ⬜ (explicitly deferred) | Interface + middleware seam in M0; providers later; dashboard login rides it |
| 15 | CLI / DX | `create-mastra`, `mastra dev/build/deploy/studio` | 🟡 `run` + `tools` only (richer CLI design parked in toolnexus #26) | `agentic-nexus init/dev/serve` — M2; reuse the parked CLI design where it fits |
| 16 | Scheduler | `scheduler` + `schedules` config, cron workflow runs | 🟡 heartbeat only (§7E; cron deliberately host-side by doctrine) | Platform-owned cron: `schedule:` in agent.yaml + **agent-callable `cron` tool** (openclaw pattern), ticks as fresh turns via §7D inbox rail — M0 basic |
| 17 | Self-modifying / learning agents | experimental `agent-builder` meta-agent only | 🟡 primitives exist (memory builtin, skills, task verbs); recipes documented in the agent-fundamentals audit | `manage: [agents, skills, wiki]` permission: agents create agents (folders), synthesize skills from failures (hermes), consolidate wiki (openclaw dreaming) — every self-edit a git commit, **verifier-outside-the-loop + deterministic gates** before acceptance |
| 18 | Custom APIs / webhooks | `server.apiRoutes` + middleware | ⬜ | `api:` in manifest publishes agent as REST route; webhooks as on-event triggers; Go middleware/routes seam — M1 |
| 19 | Voice / TTS / channels / integrations zoo | ✅ many packages | ⬜ | ✋ not our wedge; channels are host-side products (messenger) reachable via toolnexus http/a2a tools |
| 20 | Polyglot story | TS only; other langs via REST | ✅ **six-language byte-parity core** | Platform is Go-only; any language consumes it over A2A/MCP/HTTP *and* the agent core itself runs in 6 langs |

**Where we simply don't compete:** breadth (voice, integrations, deployer/auth adapter
zoos). **Where we start ahead:** agent runtime (shipped, fast, small), tool unification,
polyglot core, single-binary deploy. **Where we differentiate — three pillars:**
(1) **grounded** — cite-or-abstain + a deterministic, zero-LLM faithfulness gate (Mastra
has neither); (2) **alive** — agents that schedule themselves, learn skills from
failures, and create other agents, with verifier-gated, git-versioned self-edits
(Mastra's answer is one experimental meta-agent); (3) **simple** — an agent is a folder
of plain files, the platform is one static binary, zero config runs it (Mastra needs a
Node monorepo and TypeScript). The openclaw/hermes patterns arrive as *recipes over
shipped toolnexus primitives*, so the living layer costs little new runtime code.

## The grounding stack — how we use citenexus better

citenexus (audited 2026-07-23) is closer to "ctx-optimize for documents" than a RAG lib:
deterministic cite-or-abstain gates, evidence units with checksums, provenance chains,
5-signal RRF retrieval whose **zero-model tier (BM25 + structure + co-mention graph +
wiki) needs no embedder and no LLM at all**. Citations are doc + verbatim passage + page
+ bbox (code EUs carry line spans). It deliberately does NOT do call graphs — that is
ctx-optimize's territory; the sanctioned bridge is ctx-optimize output feeding
citenexus's injected graph distiller (their design doc names it).

So `GroundingSource` gets two first-party adapters with a clean split:

1. **`grounding/citenexus`** — *documents the user uploads/points at* (PDF/DOCX/HTML/MD/
   tables). Exposed to agents as a `ground_docs` tool returning `Result{Answer, Claims[],
   SourceRefs[], Decision}` — the JSON contract is byte-pinned across ports, so the
   envelope is stable today. Reality check: the Go port has the deterministic core
   (`gate`, `rrf`, `bm25`, `chunker`, `storage` w/ Postgres, `models` HTTP clients — all
   conformance-proven) but **no full client tier yet** (Python has it). Plan: compose the
   retrieval pipeline in agentic-nexus from those packages first, and **contribute the Go
   client tier upstream** so it lands in citenexus proper, not forked here. Lance/FFI
   path deferred; Postgres/pgx path is pure Go and ships now.
2. **`grounding/ctxoptimize`** — *codebases*. Thin adapter shelling to the CLI verbs
   (`query`, `card`, `affected`, `verify`) with file:line citations. Exists, low risk.

3. **The platform-wide trick Mastra structurally can't copy: the faithfulness gate as an
   AfterLLM hook.** `gate.IsSupported(answer, passage)` and `HasRelevanceOverlap` are
   deterministic, extractive, zero-LLM, zero-network Go functions. Wire them as an
   optional AfterLLM hook so **any** agent whose turn used grounded evidence gets its
   claims checked against that evidence — unsupported claims flagged or refused with the
   pinned refusal string. This gives every agentic-nexus agent an optional "no ungrounded
   claim" mode for free, and doubles as the first scorer in the evals pillar (M3) and as
   the "verifier" the owner wants every agent to have.

Manifest surface (ties into ADR 0001 §2):

```yaml
grounding:
  - source: citenexus        # documents
    corpus: ./docs           # or a store ref
    mode: cite-or-abstain    # gate on
  - source: ctx-optimize     # code
    repo: .
verify: faithfulness         # AfterLLM gate on grounded turns
```

Flags for upstream (citenexus repo, not fixed here): LICENSE files say MIT but root
README still says Apache-2.0; `ports/README.md` layout is stale; PR #13
(structural-code-graph) unmerged/unpublished.

## Workflows — how Mastra does it, how we do better

**Mastra's mechanism** (from source): `createStep({id, inputSchema, outputSchema,
execute})` composed with `.then / .map / .parallel / .branch / .dowhile / .dountil /
.foreach / .sleep / .sleepUntil / .waitForEvent`, finalized with `.commit()`; runs via
`createRun() → .start()/.stream()/.resume()`. A step's `execute` may call
`suspend(payload)`; the run snapshots to the `workflows` storage domain → cross-process
resume, boot-time "restart all active runs", time-travel re-runs, an evented engine over
pubsub for distribution, and a cron scheduler firing runs. It's genuinely good — and
it's all TypeScript source code inside a Node project, and only there.

**What we keep** (it's the right vocabulary): typed steps, the same composition verbs,
suspend/resume snapshots, boot recovery, streaming runs.

**Where we beat it:**

1. **Authoring is a file, not a codebase.** `workflow.yaml` for normal people and the
   visual editor; `workflow.js` for scripters — executed by embedded goja, so users get
   Mastra's builder ergonomics with **no Node, no npm, no build step**; Go builder for
   embedders. Three tiers, one engine. Mastra has one tier and it requires a TS
   toolchain.
2. **Runs anywhere, verbatim.** The same folder executes resident (server + dashboard),
   headless (`agentic-nexus run <wf> --json`, real exit codes), or embedded. The
   headless mode + a shipped GitHub Action wrapper turns any workflow into a **PR
   reviewer / triage bot / release-notes writer** with zero infrastructure — Mastra in
   CI means standing up Node + the project build first.
3. **Enterprise visibility.** Every run — laptop, server, CI — ships results, OTel
   traces, and autonomy-receipts-compatible receipts back to the central platform: one
   dashboard shows the fleet. Mastra's observability is per-deployment.
4. **`verify:` on any step.** The deterministic faithfulness gate or a verifier agent as
   a one-line step attribute — "do X, then check X" without architecture. Mastra has no
   abstention/verification concept anywhere.
5. **Agents write workflows.** `manage: [workflows]` lets an agent author workflow files
   under the same git-committed, verifier-gated self-extension rules. Mastra's
   agent-builder is an experimental package that generates TS code.
6. **HITL is inherited, not invented.** Suspension reuses toolnexus `waitFor` (§10) —
   already byte-conformant across six languages — as a step state.

**What we deliberately skip** until real demand: time-travel, the evented/distributed
engine (Temporal-shaped complexity; our wedge is simplicity + run-anywhere).

## Where we stand — 2026-07-26

**M0 (grounded kernel) and M1 (durable + enterprise core) are built, green and
pushed.** Working today, verified against a real provider, not just specced:

- **Agents are folders.** Discovery + hot reload, strict `agent.yaml`, skills,
  soul, docs; a name collision between two folders is reported and isolated.
- **Grounded answers with a deterministic verdict.** citenexus gate at the Run
  boundary, zero model calls, `supported`/`unsupported`/`no-evidence`/`refused`.
  Callers (workflow steps) can supply the evidence to check against.
- **Workflows are files** — `workflow.yaml` and `workflow.js` compile to one
  graph on one durable engine: crash-resume, suspend/resume by event, parallel /
  branch / foreach, retry-continue-fail policies, per-step verification, and step
  kinds agent / tool / http / file / sub-workflow.
- **Server**: REST + resumable SSE (heartbeats, `retry:`, spec-correct framing),
  runs history, schedules, workflow API, folder-declared `/x/…` routes with
  token / HMAC-webhook / rate-limited-public auth, A2A+MCP passthrough,
  request-context DI, `/metrics`.
- **Hub**: enrollment with per-node tokens, read-side liveness, run ingest, fleet
  single pane; **LLM gateway** with server-side keys, model allowlists, terminal
  (non-retryable) budget denials, fallback chains, response cache, and an audit +
  cost row per call.
- **Store**: SQLite by default, Postgres behind the same seam, one conformance
  suite over both.
- **Self-extension**: `manage:`-gated tools that validate before applying and
  git-commit each mutation with its run id.
- **CLI**: `init / run / workflow / dev / serve / join / fleet / version`, flags
  accepted anywhere, exit codes as the CI contract.

**Not working yet, stated plainly:** live traces. `internal/obs` is complete and
tested, but toolnexus exposes no `Hooks`/`OnMetric` on `agents.Options`, so no
run emits a span. That is an owner-gated upstream change (M1 task 5.5).

Next: **M2** — the React dashboard in every binary, the TS client SDK,
notifications. Then M3 (evals/judge, vector, deployers) and M4 (the parity tail).

## Full Mastra feature checklist — addressed vs not (honest)

Status: ✅ addressed (with where) · 🟡 partial · ❌ **not addressed yet** · ✋ deliberate skip.
Source: full Mastra source exploration (config surface + packages), 2026-07-23.

| Mastra feature | Status | Where / note |
|---|---|---|
| Central registry (`Mastra` config object) | ✅ | ADR 0001 §1 `nexus.Config` |
| Agents (instructions/model/tools/memory) | ✅ | folders + manifests, ADR 0001 §2 |
| Stored agents (UI-created/edited) | ✅ | dashboard writes agent folders, 0001 §2/§8 |
| `agent-builder` meta-agent | ✅ | stronger: `manage:` self-extension, verifier-gated, 0001 §7 |
| Tools (`createTool`) + MCP client/server | ✅ | toolnexus, 7 sources — broader than Mastra |
| Sub-agents / agent network / multi-agent | ✅ | toolnexus §7D + A2A; 6-language |
| Tool-approval HITL, suspend/resume | ✅ | toolnexus `waitFor` §10 |
| Memory: threads + persistence | ✅ | ADR 0001 §5 composite store |
| Memory: working memory | ✅ | toolnexus memory builtin (MEMORY.md/USER.md) + deep wiki |
| Memory: semantic recall | 🟡 | only-if-embedder by design (0001 §5); no fastembed default |
| RAG: chunking/embedding/retrieval | ✅ | citenexus (stronger: cite-or-abstain, zero-model tier) |
| Vector store adapter zoo (10+) | ✋ | one interface, pgvector first, M3 |
| Storage adapter zoo (10+ DBs) | ✋ | SQLite + Postgres only, deliberately |
| Workflow verbs (then/parallel/branch/loops/sleep/waitForEvent) | ✅ | 0001 §6 three-tier files |
| Workflow suspend/resume + snapshots + boot recovery | ✅ | 0001 §6 engine |
| Workflow time-travel | ✋ | until real demand |
| Evented/distributed workflow engine + pubsub | ✋ | until real demand |
| Scheduler + `schedules` config | ✅ | 0001 §7, agent-callable cron |
| Server: REST+SSE for every primitive | ✅ | 0001 §3 |
| Server: middleware + custom `apiRoutes` | ✅ | 0001 §7 `api:` + Go seam |
| Server: resumable streams (server cache) | ✅ | committed M2 (dashboard reconnects) |
| Auth: provider interface | ✅ | 0001 §3; 0002 makes it required |
| Auth: provider zoo (clerk/auth0/…) | ✋ | interface + OIDC generic later |
| Auth: RBAC / fine-grained permissions (EE) | ✅ | **shipped** M1 with hub (token scopes + per-agent ACLs) — ours ships open, not enterprise-edition |
| Studio/playground UI | ✅ | 0001 §8 dashboard (M2) |
| Traces/logs/metrics UI pages | ✅ | dashboard over OTel + runs (M2/M1) |
| Datasets & experiments (evals UI) | 🟡 | M3 evals planned; dataset management not specced |
| Scorers/evals framework | ✅ | M3 + deterministic gate (stronger) |
| Observability adapter zoo (langfuse/datadog/…) | ✅ | via OTel/OTLP export — one standard covers the zoo |
| Loggers (pino/file/http) | 🟡 | Go slog assumed; not written down |
| Deployers (Vercel/Netlify/CF bundlers) | ✅ | single static binary + recipes — different, better fit |
| CLI: `create-mastra` / `dev` / `build` / `start` | ✅ | `init/dev/serve` M2 |
| CLI: `db` / `worker` / `scorers` subcommands | ✅ | committed M2 (migrations automatic; `--worker` node profile; scorers via evals CLI M3) |
| Client SDKs (`client-js`, React hooks, ai-sdk compat) | ✅ | committed M2 — the dashboard's TS client, published. A2A/MCP/HTTP cover non-JS |
| Processors (input/output/error guardrail pipeline) | 🟡 | hooks exist (4, toolnexus); manifest-level `processors:` pipeline not specced — worth adding (PII/guardrails per agent in yaml) |
| DynamicArgument (per-request resolution of any field) | ✅ | **shipped** M1 — request-context DI for multi-tenant hub agents |
| Model fallback lists + string model ids via gateway | ✅ | **shipped** M1 — at the hub gateway (routing, ids, fallback chains, caching) |
| Request-context page / prompt-blocks / CMS / templates | ✅ | committed M3 with the evals/dashboard wave |
| Events (topic→handler map) | 🟡 | on-event triggers via webhooks (0001 §7); no internal event bus — deliberate for now |
| Notifications | ✅ | committed M2 — messenger adapter (family product) |
| Background tasks / worker | 🟡 | scheduler + `task` sub-agents cover most; no separate worker concept |
| Voice / TTS | ✅ | committed M4 — adapter family (delivered differently: adapters, not bundled providers) |
| Channels (Slack/Discord providers) | ✅ | committed M4 — via messenger, surfaced in dashboard |
| Integrations package zoo | ✅ | delivered differently TODAY — MCP servers are the integration story |
| `workspace` (files/skills/code exec) | ✅ | toolnexus builtins (bash/read/write/edit/grep/glob) + skills |
| Caching of LLM calls / server cache config | ✅ | **shipped** M1 — at the hub gateway |
| Schema-compat layer (zod quirks per provider) | 🟡 | manifest JSON-schema for tool args; provider quirk shimming lives in toolnexus |

**Full-parity commitment (owner directive 2026-07-23):** every row above is owned by a
milestone — nothing is "not doing". The adapter *zoos* are delivered differently (one
good interface + first-party SQLite/Postgres/pgvector, community for the rest), and only
two items remain demand-gated: workflow time-travel and the evented/distributed engine,
revisited each milestone. Milestone detail: ADR 0001 decision 10.

## Sequencing consequence

M0 (ADR 0001 §8) stays as decided, with the grounding adapter concretized:
ctx-optimize adapter (trivial) + citenexus gates-as-hook (trivial, pure functions) land
first and already demo the wedge; the citenexus document-retrieval adapter follows as the
Go client tier gets composed/contributed. The React dashboard remains M2, designed
against the M0 API.
