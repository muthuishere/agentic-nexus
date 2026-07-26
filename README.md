# agentic-nexus

**A Go-first, batteries-included agent platform — grounded by a knowledge graph.**

> **Status: M0–M2 built and running** (2026-07-26). Agents-as-folders with
> deterministic grounded verdicts, file-defined durable workflows with crash-resume
> and human-approval gates, an enterprise hub with enrollment and an LLM gateway
> (central keys, budgets, allowlists, audit), an embedded dashboard, a TypeScript
> client, and CLI verbs for every surface. Verified by running the binary against a
> real provider, not by inspection.
>
> **Honestly not done:** distributed tracing does not emit yet (it needs a seam in
> the underlying runtime — metrics and the cost ledger do work), the TypeScript
> client is not published to npm, core REST errors are plain text, and run history
> has no time filter. See [docs/foundations](docs/foundations/README.md#what-is-honestly-not-here-yet).
>
> It builds on [toolnexus](https://github.com/muthuishere/toolnexus) (shipped,
> v0.10.0, six language registries).

**New here? Start with [docs/foundations](docs/foundations/README.md)** — one short
document per audience explaining why this exists: for
[non-developers](docs/foundations/01-if-you-are-not-a-developer.md),
[builders](docs/foundations/02-if-you-build-agents.md),
[platform teams](docs/foundations/03-if-you-run-a-platform-team.md),
[security](docs/foundations/04-if-you-own-security.md),
[budget owners](docs/foundations/05-if-you-pay-the-bill.md),
[operators](docs/foundations/06-if-you-keep-it-running.md),
[contributors](docs/foundations/07-if-you-work-on-the-code.md), and
[sceptics](docs/foundations/08-if-you-are-sceptical.md).

---

## What it is

Most agent platforms make you choose: a **batteries-included platform** locked to one
language (workflows, RAG, evals, a playground, deploy — but TypeScript-only, or
Python-only), **or** a **portable library** you assemble yourself.

`agentic-nexus` is the platform layer — **Go-first** — built on two foundations that
already exist:

- **[toolnexus](https://github.com/muthuishere/toolnexus)** — the vendor-neutral tool +
  agent runtime, shipped **byte-identical across six languages**. It unifies MCP servers,
  agent skills (`SKILL.md`), native functions, HTTP endpoints, and remote A2A agents
  behind one `Tool` interface, with sub-agents, a persona home, compaction, and
  human-in-the-loop suspension. `agentic-nexus` uses its **Go** port as the agent runtime.
- **[ctx-optimize](https://github.com/muthuishere/ctx-optimize)** — a code/knowledge
  **graph** with cite-or-abstain retrieval (exact `file:line` facts, not fuzzy chunks).
  This is the platform's spine, not a bolt-on.

The bet: **grounding is the differentiator.** Where other platforms give you vector RAG
(retrieve similar text), `agentic-nexus` grounds agents in a **knowledge graph** — answers
carry citations, and an agent can abstain when the graph has no fact. Combine that with
Go's single-static-binary deploy story and a runtime core that also runs in five other
languages at the protocol boundary, and you get a platform no one else occupies.

## Why Go-first

- **One static binary** — the platform server, CLI, workflows engine, and an embedded
  playground UI ship as a single executable. Best-in-class deploy + distribution.
- **Concurrency** — goroutines are a natural fit for a durable workflows/agent-fan-out engine.
- **Low overhead, small footprint** — the toolnexus Go core is the fastest and smallest of
  the benchmarked runtimes (see [toolnexus benchmarks](https://muthuishere.github.io/toolnexus/performance/)).
- **Polyglot at the boundary, not the code** — the platform is Go, but any language talks
  to it over its A2A / MCP / HTTP API, and the *agent core* itself runs byte-identically in
  JS/Python/Go/Java/C#/Elixir via toolnexus. You are not forced onto one language stack.

## What already works (inherited from toolnexus Go)

Because the runtime is the shipped toolnexus Go port, the agent layer is **not** greenfield:

- Agent runtime with sub-agents, teams, budgets, durable resume (`§7D`)
- Inbound `serve` as an **A2A agent** or **MCP server** (`§7B` / `§7C`)
- Persona/soul-file agents + file-backed memory (`§7E`), context compaction (`§7F`)
- Human-in-the-loop suspension / `waitFor` (`§10`), MCP + skills + native + HTTP + A2A tools
- Pluggable `ConversationStore` / `TaskStore` seams — the hooks a platform extends for
  durable memory and workflow state

## The platform layer (planned — the roadmap)

| Pillar | Status | Notes |
|---|---|---|
| Agent runtime | ✅ inherited | toolnexus Go port |
| Knowledge-graph grounding | 🎯 differentiator | ctx-optimize as a first-class retrieval source |
| Platform server + registry | ⬜ planned | resident agents, name→URL, one binary |
| Workflows engine | ⬜ planned | Go's strength — durable graph, goroutine fan-out |
| Storage-backed memory | ⬜ planned | `ConversationStore` adapters (Postgres/SQLite/vector) |
| Evals / scorers | ⬜ planned | LLM-judge + heuristics over run results |
| Playground UI | ⬜ planned | React SPA embedded via `embed.FS` |
| Deployers | ⬜ planned | container / Fly / Cloudflare / systemd — one binary out |
| Observability | ⬜ planned | OpenTelemetry over the existing loop hooks |

See **[docs/VISION.md](docs/VISION.md)** for the full feasibility study — per-pillar Go
feasibility, effort, risks, and the honest comparison against
[Mastra](https://github.com/mastra-ai/mastra) (the closest batteries-included platform,
which is TypeScript-only and has no knowledge-graph grounding).

## Honest positioning

`agentic-nexus` is **not** trying to out-feature Mastra on day one — Mastra is a mature,
well-staffed TypeScript platform with workflows, RAG, evals, and a playground *today*.
This project starts from a different axis: **Go-first + knowledge-graph grounding + a
polyglot core**. If you're all-in on TypeScript and want the full stack now, use Mastra.
If you want a single-binary, grounded, language-neutral platform, follow this one.

## License

MIT © 2026 Muthukumaran Navaneethakrishnan
