# If you run a platform team

Your problem is not "can an agent work". It is: forty people are already calling
model APIs on company money, from laptops, with keys pasted into `.env` files, and
you have no idea what any of it is doing.

That is the situation this product is shaped around.

## The shape

Two roles, one binary:

- **A node** is someone's laptop, a CI runner, or a server. It has agent folders
  and it runs them.
- **A hub** is a node you chose to run centrally. It holds the provider keys,
  enforces budgets and model allowlists, records every call, and shows you the
  fleet.

A node joins with one verb:

```
agentic-nexus join https://nexus.corp
```

That enrols the node, registers its agents, and stores a **per-node token**. From
then on the node's model calls can go through the hub, which means **the person on
the laptop never holds a provider key**. That is the point of the whole design.

## What you get centrally

- **Keys stay yours.** The gateway reads credentials from its own environment at
  the moment of use. Nothing is stored in a database, written to config, returned
  to a node, or logged. A test asserts a credential value cannot appear in an
  audit row, a cache entry, a log line, or an error body.
- **Budgets that actually stop things.** Per token and per agent, over a reset
  window. An over-budget call is denied **terminally** — deliberately not a `429`,
  because the agent runtime retries `429`s and would re-charge your meter while
  "respecting" the limit.
- **Model allowlists.** A token with no allowlist can call nothing. The gateway
  refuses to start if no token has one, rather than serving an endpoint that
  denies everyone while the log says it is mounted.
- **A cost row per call** — tenant, token, agent, model, node, tokens in and out,
  cash. Queryable by any of those, from the dashboard, the API, or
  `agentic-nexus cost by agent`.
- **Fallback chains and a response cache**, both per token. Fallback advances only
  on an upstream 5xx or timeout, never on a 4xx — a bad request is bad everywhere.
- **A fleet view**: which nodes exist, which are alive, what agents they run, what
  they spent.

## What stays local, on purpose

Nodes keep working when the hub is down. Only hub-provided services pause. Agent
folders remain the source of truth on the machine that owns them — the hub
aggregates and serves, it does not command. That is a deliberate limit: it means
you cannot centrally force a change onto a laptop, and you also cannot centrally
break one.

## Multi-tenancy

An agent's identity is `(tenant, name)`, not a global name. Cross-tenant reads
answer **404, never 403**, so a token cannot be used to discover whether another
tenant's resource exists. Model, tools and instructions resolve per request from
the caller's identity, so one deployment serves several tenants without a folder
per tenant.

## Storage

SQLite by default — one file, nothing to provision, which is what makes a laptop
install trivial. Postgres behind the same interface when the hub needs many
processes sharing one view. **One schema, two drivers**, and the entire store test
suite runs against both from a single table of cases, so the drivers cannot drift.
When Postgres is not configured the suite says it **skipped** rather than passing
quietly.

## Rolling it out without a big bang

1. Run a hub. Give it the keys and the budgets.
2. Have two willing people `join` from their laptops. They keep working exactly as
   before, minus their personal API keys.
3. Watch `cost by agent` for a week. You will learn more about your AI spend in
   that week than in the previous quarter.
4. Add CI runners as nodes — a pipeline is just a node with a short life.

## What will annoy you

- **Nodes behind NAT cannot be called inbound yet.** Routable nodes are called
  directly; a relay for the rest is designed but not built. If your model is
  "the hub dispatches work to laptops", that piece is missing today.
- **Traces do not fire.** Metrics and the cost ledger work; distributed tracing is
  written, tested, and waiting on a change in the underlying agent runtime.
- **Gateway policy lives in config, not a UI.** Editing budgets means editing
  `nexus.yaml` and restarting.
- **No SSO.** Auth is bearer tokens with scopes and per-agent ACLs. There is a
  clean seam for an identity provider; nobody has written one.
