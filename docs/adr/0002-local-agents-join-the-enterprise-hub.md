# ADR 0002 — Any local agent can join the enterprise: hub services & enrollment

**Status:** Accepted (owner, 2026-07-23) — spikes complete, all pass, no kill criterion hit
**Date:** 2026-07-23
**Depends on:** ADR 0001 (platform architecture; hub mode in decision 3).

## Context

ADR 0001 gave the hub *visibility*: nodes report runs/registry to a shared DB, one
dashboard over the fleet. The owner's next requirement goes further: **any agent running
locally — a folder on a laptop, a skill sitting in some repo, a custom thing someone
built — can *become part of the enterprise***, while the **core provides the expensive,
governed services centrally: the database and the LLM API** (keys, budgets, audit). The
individual builds local and custom; the organization provides rails and sees everything.

Two facts make this cheap for us:

- **toolnexus's LLM layer: a new provider is just a BaseURL** (openai/anthropic wire
  dialects, `client.go`). So "the hub provides the LLM API" needs no agent-side code —
  an enrolled agent simply points its model at the hub.
- **Every toolnexus agent already speaks A2A** (agent card, JSON-RPC, ask-back,
  `contextId` resume — `serve.go`). So "enrollment" can be: register your A2A card with
  the hub registry. Any of the six language ports — or anything else speaking A2A —
  can join, not just our Go platform.

## Decision (proposed)

1. **The hub is a service provider, not just a mirror.** Three central services:
   - **LLM gateway** — hub exposes OpenAI- and Anthropic-compatible endpoints
     (`/llm/openai/v1/...`, `/llm/anthropic/v1/...`). It injects the real provider keys
     server-side (env-only, never stored in DB, never sent to nodes), enforces
     per-token/per-agent budgets and model allowlists, meters usage, and logs an audit
     row per call. **Enrolled users never hold provider keys.**
   - **Database** — the shared store (ADR 0001 decision 3): registry, runs, receipts,
     conversations for agents that opt into hub-side memory.
   - **Grounding (later)** — shared citenexus corpora / deep wikis queryable over the
     API, so org knowledge is a service too.

2. **Enrollment = a node token + one verb.** `agentic-nexus join https://nexus.corp`
   (token from the dashboard) writes `hub:` + credentials into local config. From then
   on: local agents appear in the enterprise registry (name, A2A card/URL, owner,
   labels), heartbeat liveness, runs/receipts flow up, and the node's model config may
   simply say `provider: hub`. Leaving is deleting the config line. Local autonomy is
   preserved: folders remain the source of truth; hub down ≠ agents down (only
   hub-provided services pause).

3. **Three shapes of "agent" can join, same registry:**
   - **Platform node** — a full agentic-nexus install (folders, workflows, scheduler).
   - **Bare A2A agent** — anything speaking A2A (any toolnexus port in any language, or
     third-party): registers its card, gets called via the hub's directory.
   - **Skill-as-agent** — a `SKILL.md` living anywhere (a repo, `~/.claude/skills`, a
     shared drive): a local node wraps it (skills are already a toolnexus tool source)
     with a minimal generated manifest so it's callable/visible enterprise-wide without
     its author writing any platform code.

4. **Reachability is pull-friendly.** Laptops aren't routable from the hub. Calls TO a
   non-routable enrolled agent go through a hub relay the node long-polls (same
   turn-boundary delivery rail as §7D — no new semantics); routable nodes are called
   direct. V1 relay is plain HTTP long-poll, not websockets, until proven insufficient.

5. **Governance rides the existing gates.** Hub-side: budgets/allowlists on the LLM
   gateway, token scopes on the API. Agent-side: the verifier/faithfulness gates (ADR
   0001) and optional brain-shield veto. Receipts stay autonomy-receipts-compatible so
   the enterprise view is auditable.

## Spikes (do first, then we discuss)

| # | Spike | Proves | Kill criterion |
|---|---|---|---|
| S1 | **LLM gateway**: Go reverse proxy w/ server-side key injection + per-token metering; a toolnexus Go agent runs with `BaseURL=hub` against a fake upstream | "core provides the LLM API" with zero agent-side code | toolnexus BaseURL/dialect can't route cleanly through a proxy |
| S2 | **Folder → agent**: compile `agent.yaml`+`SOUL.md` dir into `agents.New` spec and answer a prompt | ADR 0001's agent-is-a-folder kernel | Spec surface can't be built from data without forking toolnexus |
| S3 | **Enroll + fleet list**: tiny hub (SQLite) with `POST /enroll`, heartbeat, run-report; two "nodes" register; one JSON endpoint lists the fleet | enrollment protocol + single-pane data model | — (risk is low; spike defines the wire shapes) |
| S4 | **Gate as hook**: citenexus `gate.IsSupported` wired as AfterLLM hook flagging unsupported claims | the verifier wedge is real with zero LLM cost | gate API unusable from hook signature |

Spikes live in `spikes/` (throwaway, not `internal/`), each self-contained with a test;
no real provider keys — fake upstreams via `httptest`.

### Spike results (2026-07-23 — all four pass, `go test` green, nothing killed)

- **S1 ✅** (`spikes/s1-llm-gateway/`): a ~170-line stdlib reverse proxy; a toolnexus
  agent completed a full turn through it with **only** `LLMOptions.BaseURL` changed —
  zero agent-side code, as claimed. Bonus: the client's `APIKey` goes out as
  `Authorization: Bearer`, so the **node token rides the existing auth header for
  free**; the gateway swaps it for the real provider key (env-name only, server-side).
- **S2 ✅** (`spikes/s2-folder-agent/`): `agent.yaml` + `SOUL.md` → `agents.Spec` via
  yaml.v3 + the shipped `agents.ComposeSoul(dir)` + `agents.New` — no fork, soul text
  provably reached the system prompt.
- **S3 ✅** (`spikes/s3-enroll/`): enrollment protocol v0 working on pure-Go SQLite —
  idempotent replace-set `/enroll` (doubles as heartbeat), `/runs` with opaque
  receipts, `/fleet` single-pane JSON with read-side liveness. Protocol doc in the
  spike's README.
- **S4 ✅** (`spikes/s4-gate-hook/`): citenexus `gate.IsSupported` + the pinned
  `result.RefusalAnswer` work from an AfterLLM-shaped hook; deterministic, zero LLM.

**Friction found (feeds the design):**

1. *Provider is runtime config, not Spec data* — one toolnexus Runtime = one
   provider endpoint (`agents.LLMOptions`). Folders declaring different providers need
   per-folder run options — or simply `provider: hub`, since the gateway presents one
   BaseURL for everything. **This friction strengthens decision 1.**
2. *Anthropic leg differs* — `x-api-key` header, not bearer; the gateway's anthropic
   mount must strip/inject a different header (not spiked; low risk).
3. *429 is retryable in toolnexus* — an over-budget agent burns its retry tiers (and
   re-charges the meter) before failing. The gateway must return a non-retryable
   denial (or enrolled clients classify gateway 429s as `TierFail` via `OnError`).
4. *`agents.FromDir` isn't manifest-shaped* — it hardcodes Does/name and takes no
   Budget; `ComposeSoul` + `agents.New` is the right composition (works today). A
   `FromDirOptions` extension upstream would be a nicety, not a need.
5. *AfterLLM is observe-only* (and streaming turns expose no text) — verifier
   **flagging** works today; annotate/replace needs a small symmetric
   `AfterLLMOverride` upstream **or** gating at the platform's Run boundary (our code,
   no upstream ask). Default mode must be **annotate**, not hard-refuse: the
   token-subset gate is extractive-strict (paraphrases flag as unsupported; it can
   also miss negation/order) — a tripwire, not a truth oracle.
6. *Enrollment hardening* — mint per-node tokens at enroll (shared token becomes
   enrollment-only); liveness derived read-side (no sweeper); run history keyed by
   agent name so it survives roster replacement.

## Consequences

- The enterprise pitch completes: *build anything locally; the org gives you models,
  storage, and one dashboard; security holds keys centrally.* This is a category Mastra
  doesn't occupy (per-project storage/studio, no enrollment concept, no LLM gateway).
- The hub becomes security-critical (it holds provider keys) → auth middleware and token
  scopes graduate from "later" to required before any real deployment; keys are env-only.
- Relay adds an availability surface; bounded by keeping it pull-based and optional
  (routable nodes bypass it).
- Skill-as-agent wrapping must not fork skill semantics — it reuses the toolnexus skill
  source verbatim; if a skill needs more than a generated manifest, it should become a
  real agent folder.

## Alternatives considered

- **VPN/WireGuard for reachability instead of relay** — rejected as a requirement
  (infra burden on normal people); works transparently where an org already has it.
- **Hub-held keys distributed to nodes on enroll** — rejected: keys would live on every
  laptop; the gateway keeps them server-side only.
- **A message broker (NATS/Kafka) between nodes and hub** — rejected for v1: HTTP +
  long-poll matches the zero-infra promise; revisit only with proven scale demand.
- **Central scheduler commanding nodes** — rejected (ADR 0001): the hub aggregates and
  serves; nodes stay autonomous.
