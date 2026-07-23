# ADR 0001 — Mastra-class platform architecture in Go

**Status:** Accepted (owner, 2026-07-23 — "commit and push for now and start agent team and build all")
**Date:** 2026-07-23
**Inputs:** `docs/VISION.md` (feasibility study, 2026-07-21) · toolnexus Go inventory
(v0.10.0, gathered 2026-07-23) · Mastra source exploration (`~/Downloads/mastra-main`,
2026-07-23) · owner direction from the 2026-07-23 founding session.

## Context

The vision study answered *whether* to build a Mastra-class, batteries-included platform
in Go (yes, phased, differentiator-first). This ADR decides *how* — the architecture
shape — so OpenSpec proposals can follow per pillar.

What we build on (toolnexus Go, shipped, don't rebuild): 7 tool sources behind one
`Tool` interface; `agents.New(name, Spec)` runtime with sub-agents/teams/budgets/durable
resume/persona/HITL; exactly 4 hooks (BeforeLLM/AfterLLM/BeforeTool/AfterTool); A2A + MCP
inbound `Toolkit.Serve`; `ConversationStore` / `TaskStore` seams.

Confirmed gaps the platform must add (from the inventory): declarative agent manifests
(**the single biggest gap** — `agents.Spec` is code-only), workflow engine, RAG/vector,
evals, UI/playground, OTel, multi-agent registry/discovery, auth on serve, SQL
`ConversationStore` with list/query, a real CLI.

What Mastra teaches (from source): the central `Mastra` object where **the config object
is the plugin bus** (abstract adapter families, instances passed in — no `.use()`
registry); domain-partitioned storage behind one composite store; a server that
auto-exposes every registered primitive as REST+SSE; and the **dual agent model** —
code-defined agents are read-only in the UI, DB-"stored agents" are UI-editable.

Owner constraints stated in-session: simplicity-first ("kind of mastra"); users must be
able to create/extend agents **from a UI** — specifically a **React dashboard usable by
non-developers** ("normal people"), not only a developer playground; adapters/hooks
everywhere; composability stays userland ("they can do with if loop" — no heavy workflow
DSL as the entry point); every agent wants a verifier; depend on toolnexus seams, never
fork it (pre-1.0 — Go `agents/` API not frozen); honest positioning vs Mastra; grounding
should build on **citenexus** (cite-or-abstain retrieval) alongside ctx-optimize.

## Standing principle (owner directive, 2026-07-23)

**Quality, cost, performance — no compromise.** Concretely binding on every decision
below and every OpenSpec that follows:

- **Quality**: TDD per the working agreement; conformance-style tests for wire contracts
  (enrollment, SSE, gateway); verifier gates on agent output; no feature ships on one
  surface only (four-surface rule); honest docs — flaws stated, never hidden (the
  toolnexus benchmark ethic).
- **Cost**: zero-model and deterministic paths preferred wherever they exist (citenexus
  zero-model retrieval, deterministic gates before LLM judges); LLM calls bounded and
  metered (budgets at runtime + gateway; judge retry capped); the platform's own
  overhead must stay negligible next to model spend — and the ops view must make every
  rupee/token visible.
- **Performance**: inherit and defend the toolnexus edge (fastest/smallest of the
  benchmarked runtimes); single static binary, no interpreter tax on hot paths (goja is
  authoring-time compile ~µs, never in the execution loop); benchmarks published
  honestly against Mastra as features reach parity — performance claims are measured,
  not asserted.

## Decision (proposed)

1. **Shape: one `nexus.New(nexus.Config{...})` root object, config-is-the-plugin-bus.**
   A single Go struct registers agents, tool sources, stores, graph sources, and hooks —
   the direct Go analogue of the `Mastra` object. Adapter families are small Go
   interfaces (`Store`, `GroundingSource`, `Scorer`, …); users pass implementations into
   the config. No global registry, no init-order magic.

2. **An agent is a folder. Filesystem-first, extremely simple to run.**
   The unit of deployment is a directory, hot-discovered from `agents/`:

   ```
   agents/support-bot/
     agent.yaml     # name, does, model, grounding, budget, schedule, and tools:
                    #   any mix of MCP servers (url/cmd), skills, http endpoints,
                    #   builtins, other agents (a2a) — the full 7 toolnexus sources
     SOUL.md        # persona/instructions (toolnexus §7E 'agent home' — already shipped)
     skills/        # SKILL.md skills, toolnexus-native — drop a skill in, agent has it
     docs/          # grounding corpus — citenexus folder mode, zero-config
     wiki/          # the agent's deep-wiki knowledge store
   ```

   **Anyone can build any agent from parts they already have:** point `tools:` at an
   MCP server, drop a `SKILL.md` into `skills/`, reference another agent — no code. The
   dashboard exposes the same: add/test MCP servers and skills from the UI (an MCP +
   skills catalog page), attach them to agents with a click.

   Drop the folder in → the platform compiles `agent.yaml` into a toolnexus
   `agents.Spec` and the agent is live; edit a file → hot reload in dev. This closes the
   manifest gap AND stays simpler than Mastra (their agents are TypeScript source files;
   ours are plain files a non-programmer can read, diff, and `git commit` — the whole
   platform state is one directory under version control). The UI edits the **same
   folders** — "stored agents" are just folders the dashboard wrote, so there is one
   source of truth; the read-only/editable split is per-agent (`managed: code` agents
   defined in Go stay read-only in the UI). Function-valued fields (hooks, OnSpawn)
   remain code-only escape hatches.

3. **The platform server wraps `Toolkit.Serve`, it does not replace it — and any node
   can be the hub.** One Go binary: name→agent registry, REST+SSE for every registered
   primitive (agents/runs/stores/graph), A2A + MCP passthrough from toolnexus, auth as a
   middleware seam (interface now, providers later). stdlib `net/http` (Go 1.22+
   routing) — no web framework dependency.

   **Hub mode (the centralized story):** the same binary started with a shared database
   (`--db postgres://...`, or plain SQLite for a small team) becomes the fleet's control
   plane. Every other node — laptops, servers, CI one-shots — points at the hub
   (`hub: https://nexus.corp` + token in config) and reports its registry entries, run
   records, receipts, and traces through the ordinary API. The dashboard served by the
   hub therefore shows **everything: thousands of agents and workflows across every
   machine, in one place** — who ran what, where, when, with what evidence. Nodes stay
   autonomous (their folders are their truth; hub down ≠ agents down); the hub is
   aggregation + registry, not a scheduler master. Same store schema everywhere — a
   single-laptop SQLite install and a corporate Postgres hub differ only by connection
   string.

4. **Grounding is a first-class adapter family with two first-party adapters and a
   verifier hook.** `GroundingSource` surfaces as toolnexus `Tool`s injected into any
   agent that declares `grounding:` in its manifest: **ctx-optimize** for codebases
   (file:line facts) and **citenexus** for documents (cite-or-abstain, verbatim passage +
   page/bbox citations, zero-model retrieval tier). citenexus's deterministic
   faithfulness gate (`gate.IsSupported` — no LLM, no network) additionally wires in as
   an optional AfterLLM hook: platform-wide "no ungrounded claim" mode, and the built-in
   verifier every agent gets. Vector RAG is a later, optional adapter behind the same
   family — the graph is the spine, per VISION §3. Details:
   `docs/mastra-vs-agentic-nexus.md`.

5. **Persistence = implement the existing seams, never invent parallel state — and
   zero-config defaults.** Out of the box, with no configuration at all: **SQLite**
   (pure-Go driver) as the database, **citenexus over a plain local folder** as the
   document corpus (its zero-model retrieval tier — BM25 + structure + co-mention graph
   + wiki — needs no embedder, no vector DB, no S3), and the knowledge store kept as a
   **deep wiki** (Karpathy-style wiki pages the retrieval navigates — matching the
   owner's "memory should be deep wiki, not a single file" doctrine and citenexus's
   navigate-not-cite wiki signal). Vector/semantic recall activates **only if the user
   supplies an embedder** — RAG "if they have", never required. Postgres is the scale-up
   option, behind the same composite store with domain partitions (conversations, tasks,
   stored-agents, runs, scores). The platform's extra query needs (list/filter for the
   UI) live in platform interfaces that *embed* `ConversationStore`/`TaskStore`, so
   toolnexus stays untouched.

6. **A workflow is a file, in three tiers, and it runs anywhere — laptop, server, CI.**
   Same philosophy as agents: `workflows/<name>/` hot-discovered folders, three
   authoring tiers compiling to ONE internal step graph run by one engine:

   - **`workflow.yaml`** — declarative, for normal people and the dashboard's visual
     editor (which reads/writes exactly this file): named steps referencing agents,
     tools, other workflows, or HTTP calls; `then / parallel / branch / foreach /
     while / sleep / wait-for-event`; simple field mapping between steps.
   - **`workflow.js`** — for the scripting majority: a Mastra-style
     `step/.then/.parallel/.branch` API executed by an **embedded pure-Go JS
     interpreter (goja)** — no Node, no npm, single-binary story intact. "Mastra
     workflows without a Node toolchain." (goja = the one justified new dep;
     sandboxed — no fs/net except injected platform functions.)
   - **Go** — native `nexus.Workflow(...)` builder for embedders; the escape hatch for
     anything the file tiers can't express.

   The engine is small and Go-shaped: each run a goroutine-driven walk of the graph,
   every step transition snapshotted to the store → durable resume and crash recovery;
   HITL suspension reuses toolnexus `waitFor` (§10) as a step state. Triggers unify
   with the activation modes: manual / API (`api:`) / `schedule:` / on-event. Steps get
   built-in `verify:` (deterministic gate or verifier agent) so "do X then check X" is
   one line. Agents with `manage: [workflows]` may write workflow files — the
   self-extension rules (git-committed, verifier-gated) apply unchanged.

   **Run-anywhere is the enterprise story.** Because a workflow is files + one static
   binary, the *same folder* executes in three modes: (a) **resident** on the platform
   server (dashboard, schedules, webhooks); (b) **headless one-shot** — `agentic-nexus
   run <workflow> --json` with meaningful exit codes, which makes any CI a runner: a
   GitHub Action step turns any workflow into a **PR reviewer, release-notes writer,
   triage bot** with zero infra (we ship the `uses:` action wrapper); (c) **embedded**
   in a Go program. Distributed runs report back: results/receipts and OTel traces
   flow to the central platform, so an enterprise sees every run — laptop, server, or
   CI — in one dashboard. (Receipt shape stays compatible with autonomy-receipts, per
   the family convention.) Time-travel and an evented distributed engine stay out of
   scope until real demand. The earlier "userland if/loop" stance survives where it
   belongs: Go embedders never *need* the engine — it exists so everyone else can
   compose.

7. **The living layer — agents that schedule, learn, and extend the platform.**
   Grounded in the agent-fundamentals audit (openclaw, hermes-agent, opencode, codex,
   copilot, ewa — toolnexus `docs/references/agent-fundamentals-audit-2026-07-17.md`)
   and delivered as **recipes over shipped primitives, never new runtime API**:

   - **Scheduler — host-side, ours to build.** toolnexus doctrine deliberately keeps
     cron out of the library ("the library owns the trigger→turn seam, not a
     scheduler"); heartbeat is in-lib (§7E). So the platform ships the scheduler:
     `schedule:` in `agent.yaml` plus an **agent-callable `cron` tool** (openclaw's
     pattern — agents create their own scheduled jobs at runtime), schedules stored
     durably, ticks delivered as fresh turns via §7D's unsolicited-inbox-at-idle rail.
     Cache-stability law holds: nothing ever mutates past context.
   - **Self-extension, permission-gated and verified.** An agent whose manifest grants
     `manage: [agents, skills, wiki]` can write new agent folders (agents creating
     agents), synthesize skills from failures (hermes' learning loop), and consolidate
     experience into its `wiki/` (openclaw's dreaming). Because agents are folders,
     every self-edit is a git commit — skill genealogy and rollback for free. Acceptance
     is **gated**: a verifier agent outside the loop (audit doctrine: "evaluator OUTSIDE
     the loop, no self-grading"; "verifier, not the model, predicts success") plus the
     deterministic faithfulness/regression gates; optional brain-shield veto for
     governed deployments.
   - **Custom APIs.** `api:` in a manifest publishes an agent as a user-defined REST
     route; webhooks register as on-event triggers; Go users get middleware + custom
     routes on the server (Mastra's `apiRoutes` analogue). Channels (Telegram/WhatsApp/
     Slack) stay host-side products (messenger), reachable as tools.
   - **Activation modes as manifest vocabulary:** `piped · looped · scheduled ·
     on-event` (the agent-algebra doctrine) — shared vocabulary between agents and the
     workflow engine (decision 6).

8. **Every install is the full platform: CLI + web dashboard in every binary — the
   ctx-optimize pattern.** ctx-optimize is the family precedent: one binary that is both
   a CLI (`query/card/...`) and a web UI (`serve` → local dashboard). agentic-nexus
   works the same at every tier:

   - **Node (local)**: `agentic-nexus dev` (or `serve`) opens the LOCAL dashboard over
     your own folders — create/edit agents via forms, chat (SSE), run workflows, see
     local runs/traces — fully functional with no hub, no account, offline. The CLI
     mirrors every dashboard capability (`run`, `agents list`, `logs`, …) for terminal
     people and scripts.
   - **Hub**: the SAME embedded SPA, switched to fleet mode by the API it lands on —
     everything the node view has, plus the fleet: all enrolled nodes/agents/runs,
     enrollment tokens, LLM-gateway budgets/audit.
   - **Ops view, Grafana-style:** a first-class analytics section — time-filterable
     panels for cost and token spend (per agent / per model / per token / per node),
     run counts + latency, LLM-judge and groundedness scores trending, gateway budget
     burn, error rates. "How are we doing" answerable at a glance, node-local or
     fleet-wide on the hub. Backed by the same store + OTel data, no separate metrics
     stack to install — and everything also exported via OTLP/Prometheus for teams who
     already live in real Grafana.
   - One React SPA via `embed.FS`, one REST+SSE API shape at both tiers (UI-first
     design, decision 3); the dashboard is just another client. Audiences as before:
     normal people (forms/chat), developers (read-only code agents, traces, tools,
     grounding sources).

   **The four-surface rule:** every platform capability ships on ALL FOUR surfaces —
   **HTTP API** (the contract) → **CLI** (wraps the API) → **dashboard** (wraps the
   API) → **agent skill** (a published `SKILL.md` wrapping the CLI, so ANY agent —
   Claude Code, a toolnexus agent, our own agents — can operate the platform:
   create/run agents and workflows, read scores and costs, enroll nodes). A capability
   reachable from only one surface is unfinished. The skill surface makes the platform
   itself agent-operable — self-extension (decision 7) composes with it naturally.

9. **Artifacts & audiences — who gets what, who writes what.** Three deliverables:

   | Artifact | What it is | Who uses it, writing what |
   |---|---|---|
   | **Server app** — the `agentic-nexus` binary | One static binary; runs as a **node** (your folders, local SQLite) or the **hub** (shared DB, fleet dashboard, LLM gateway); CLI verbs (`init/dev/serve/join/run`) are the same binary | Ops installs it; **normal people write nothing** — folders + dashboard forms; scripters write `agent.yaml` / `workflow.yaml` / `workflow.js` / `SKILL.md` |
   | **Client app** — the React dashboard | Embedded in the binary (`embed.FS`), served by node or hub; the CLI is the terminal client | End users click; no one installs anything separate |
   | **Agent skill** — `agentic-nexus` as a `SKILL.md` | Published skill wrapping the CLI (four-surface rule, decision 8): any agent anywhere can drive the platform — create/run agents & workflows, query scores/costs, enroll | Claude Code users, toolnexus agents, our own self-extending agents |
   | **The API is the contract — not a library** | Documented REST+SSE (curl-able from anything) + A2A/MCP. Want a *library*? That's **toolnexus** — six languages, already shipped. agentic-nexus's own Go code stays `internal/` (refactor-free until 1.0); the dashboard's TS client exists as a byproduct and gets published only on demand | Devs in any language write agents with their toolnexus port and `join` the hub, or just hit the HTTP API |

   **Deliberate scope cut (owner call):** agentic-nexus is a **product (binary + files
   + API)**, not a second library. One public API surface to maintain (HTTP), zero
   exported-Go compatibility promises. The family division is clean: toolnexus = the
   library, agentic-nexus = the app. "Anyone can write what": nothing (dashboard) →
   files (yaml/js/SKILL.md) → any language (toolnexus port + A2A, or plain HTTP). Each
   tier up adds power without invalidating the one below.

10. **Phasing — full platform is the target; milestones are ORDER, not scope cuts.**
   Every Mastra capability is owned by a milestone (nothing is "not doing"; a few are
   *delivered differently* — noted inline):

   - **M0 — grounded kernel:** config root, agent-folder discovery/compiler, platform
     server/registry (REST+SSE), grounding adapters (citenexus folder mode +
     ctx-optimize) + verifier gate, SQLite store, basic scheduler (`schedule:` + `cron`
     tool), auth token seam.
   - **M1 — durable + enterprise core:** workflow engine (yaml tier, durable runs,
     headless `run` + GH Action wrapper, then the goja JS tier); custom `api:` routes +
     webhooks; hub mode + enrollment + LLM gateway (ADR 0002) **with RBAC/token scopes
     + per-agent ACLs and request-context DI** (per-request resolution of model/tools/
     instructions — multi-tenant need); model fallback chains + LLM response caching at
     the gateway; self-extension recipes with verifier gates; OTel; Postgres.
   - **M2 — the faces:** the React dashboard in EVERY binary (node + fleet modes,
     decision 8) incl. resumable SSE streams (server-side stream cache); full CLI
     (`init/dev/serve/join/run/agents/logs`, db migrations automatic, `--worker`
     scheduler-node profile); the TS client SDK published (the dashboard's own client);
     notifications via a messenger adapter.
   - **M3 — quality + reach:** evals/scorers (deterministic gate first, LLM-judge +
     datasets/experiments UI after), prompt-blocks/templates in the dashboard,
     deployer recipes (container/Fly/systemd/CF), optional vector RAG adapters
     (pgvector first).
   - **M4 — parity tail (delivered differently where noted):** voice/TTS as an adapter
     family; channels via messenger (host-side product) surfaced in the dashboard;
     integrations = MCP servers (already the story); community store adapters behind
     the existing interfaces; evented/distributed workflow execution and time-travel —
     the only two items still demand-gated, revisited each milestone.

## Consequences

- Every pillar lands as adapters against small interfaces → third parties can extend
  without touching core, and the UI story falls out of stored manifests, not codegen.
- Depending on pre-1.0 toolnexus `agents/` means breakage risk; mitigated by keeping all
  toolnexus contact inside one `internal/runtime` package (single choke point to update).
- Declarative manifests can't express everything `agents.Spec` can (function fields);
  accepted — that asymmetry is exactly Mastra's read-only/editable split.
- Building our own workflow engine (vs adopting Temporal/river) means owning durability
  correctness (snapshot/resume); mitigated by keeping the graph vocabulary small and the
  snapshot model boring (every step transition → one store row). goja adds a JS
  interpreter to the binary (~a few MB) — accepted for the "no Node toolchain" payoff;
  the yaml tier ships first so the JS tier can slip without blocking.
- stdlib HTTP means writing our own SSE plumbing (small, well-understood cost) in
  exchange for zero framework dependency.

## Alternatives considered

- **Fork toolnexus and grow the platform inside it** — rejected: breaks the six-language
  byte-parity prime directive; VISION §1 already settled platform ≠ library.
- **Feature-parity chase with Mastra (workflows/evals/UI in M0)** — rejected: Mastra is a
  funded team; the wedge is grounding + single binary, not breadth (VISION §7).
- **Code-only agents (skip manifests), UI later** — rejected: manifests are the
  identified biggest gap and the owner explicitly wants UI-created agents; retrofitting
  declarative on top of code-first is the expensive order.
- **Adopt a Go web framework (chi/echo/gin) for the server** — rejected for M0: Go 1.22
  stdlib routing suffices; fewer deps, and CLAUDE.md requires justifying every new dep.
- **Adopt Temporal/river for workflow durability** — rejected for the core: both drag in
  external infra (Temporal server / Postgres-only queue) against the zero-config
  single-binary promise; our graph vocabulary is small enough to snapshot ourselves.
  Revisit only if evented/distributed execution becomes a real demand.
- **Workflows as TS/code only (Mastra's model)** — rejected: locks normal people out;
  files (yaml/js) are the accessible surface and the CI-portable artifact.
