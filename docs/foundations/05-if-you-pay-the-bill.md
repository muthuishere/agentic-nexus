# If you pay the bill

You are deciding whether this is worth time and money. Here is the case, the
honest comparison, and the reasons to walk away.

## The problem being solved

AI agents are easy to demo and hard to trust. The specific failure that costs
money is not "the model is dumb" — it is an agent stating something confidently
that no document supports, and a person acting on it. The second failure is
spend: nobody knows what the AI budget is being consumed by until the invoice.

This product attacks exactly those two, and is deliberately unremarkable
elsewhere.

## What you get for the trust problem

Every answer drawn from documents carries a verdict — `supported`,
`unsupported`, `no-evidence`, `refused` — computed **without a model call**, so
it costs nothing and cannot itself hallucinate. You can gate a pipeline on it: a
CI step can fail when an answer is not grounded, in one line.

The honest limit, which you should hear from me rather than discover: the check
is word-level. It flags paraphrase as `unsupported`. Read it as "not verbatim,
look at this" rather than "wrong". It catches the expensive failure — invention —
and produces some noise on the cheap one.

## What you get for the spend problem

A row per model call: tenant, token, agent, model, node, tokens in and out, cost.
Queryable by any of those from a dashboard, an API, or one CLI command. Plus
enforcement, not just reporting — per-token and per-agent budgets that deny calls
when exhausted, model allowlists so nobody quietly uses the expensive model, and a
response cache.

Central keys matter here too: when a hub holds the credentials, people cannot
spend outside your view, because they have nothing to spend with.

## Cost of ownership

- **One binary.** No Kubernetes, no queue, no separate database to start with —
  SQLite is a file. A hub is one small VM; a laptop install is a download.
- **Postgres only when you want it.** Same schema, same code.
- **No per-seat licence, no vendor.** It is your repo.
- **Model spend is the real cost**, which is why the metering exists.

## Honest comparison

**Mastra** (TypeScript) is more mature at the edges: more storage and vector
adapters, more provider integrations, a longer-standing UI. If your team is
TypeScript-native and you want breadth of adapters today, it is a reasonable
choice.

Where this differs, and why it exists at all:

| | Mastra | agentic-nexus |
|---|---|---|
| Agent definition | code you write and deploy | a folder anyone can read |
| Answer verification | your own evals | deterministic gate on every run, zero model cost |
| Central keys/budgets across a company | not a concept | the hub's reason for existing |
| Install | Node project | one static binary |
| Fleet across many machines | per-project | enrollment + one pane |

If "our agents are TypeScript modules in one repo and that is fine" describes
you, the honest answer is that you may not need this.

## What is not finished

- Distributed **tracing does not emit** yet (metrics and cost do); it needs a
  change in the underlying agent runtime.
- The **TypeScript client is not published** to npm.
- **No SSO** — bearer tokens with scopes.
- **Fewer adapters** than the TypeScript ecosystem, on purpose: one good
  interface plus SQLite/Postgres, rather than ten half-maintained ones.
- **Model-judged evaluation** (an LLM scoring quality, which handles paraphrase)
  is planned, not built. Today you get the deterministic gate.

## How to evaluate it in an afternoon

1. `agentic-nexus init && agentic-nexus dev` — one agent, one dashboard.
2. Drop ten real documents into `agents/example/docs/`.
3. Ask it fifteen questions you already know the answers to.
4. Count how often `unsupported` was a real problem versus paraphrase. That ratio
   is the product's value to you, measured on your own documents rather than on a
   claim in a README.
5. `agentic-nexus cost` to see what those fifteen questions cost.

If step 4 does not convince you, do not buy the story. That is the intended way
to use this document.
