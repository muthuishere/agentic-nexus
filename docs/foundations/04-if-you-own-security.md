# If you own security

You are being asked to approve something that runs language models against company
documents and can write files. Here is what to actually check, including the parts
that should worry you.

## The credential rule, and how it is enforced

**A secret's value never enters a config file, a database, a log, a span, an error
body, or an agent's context.** Configuration names environment variables; the
value is read at the moment of use.

```yaml
provider:
  api_key_env: OPENAI_API_KEY     # the NAME. Never the key.
tokens:
  - env: NEXUS_TOKEN_CI           # the NAME of the var holding the token
```

This is enforced by tests, not by convention: the gateway has a leak test that
serialises every audit, ledger and cache row and fails on any occurrence of the
credential value; platform API tokens are **never persisted at all** (they are
read from named environment variables into memory at startup), the per-node tokens
a hub mints are stored only as sha256 digests; and workflow steps
scrub `${env.NAME}`-sourced values out of the stored run snapshot, so a step that
echoes its own request headers cannot turn run history into a credential store.

## Authentication and authorisation

- Bearer tokens, each with a tenant, a scope set (`read`/`write`/`run`/`admin`)
  and a per-agent allowlist.
- **`serve` refuses to start with no tokens configured.** An unauthenticated API
  that holds provider keys is the one configuration we do not permit by accident.
- The unauthenticated developer mode is allowed **only on a loopback bind** —
  binding it to `0.0.0.0` is refused at startup, not warned about.
- Cross-tenant resources answer **404, never 403**: a 403 confirms existence.

## The three things that should worry you, and what constrains them

**1. An agent can write files.** Only if its manifest declares `manage:`. Then
every mutation goes through: temp overlay → validate with the real parser →
diff → apply → git commit with the originating run id. Invalid changes leave the
disk byte-identical. Path escapes (`..`, absolute paths, symlinks pointing
outside, `vault`, anything `.env`, non-text extensions) are refused before
anything is written, and the tests plant real symlinks to prove it. An agent
cannot mark its own work verified — no tool exists that sets a verdict.

**2. Folders declare HTTP routes.** An agent folder can mount endpoints under a
reserved `/x/...` namespace. Paths are validated (no traversal, no shadowing
platform routes); a conflict fails **that folder** and is reported. Each route
declares its auth: `token` (existing scopes apply), `webhook` (HMAC over the raw
body, verified **before** any run starts, secret from an env var name — an unset
secret is a 503, never an open door), or `public` (explicit opt-in, rate-limited).

**3. A workflow reads files.** The `file` step is confined to the project
directory, refuses absolute paths, `..`, and symlinks resolving outside, and is
size-capped. The capability is granted, not assumed: without a configured project
root, file steps are refused entirely.

## What this does *not* protect you from

Stated plainly, because a security document that implies completeness is worse
than none:

- **Prompt injection.** A document in `docs/` can contain instructions. The
  grounding gate checks whether an answer is supported by retrieved text; it does
  not detect that the retrieved text is adversarial. Treat any corpus an outsider
  can write to as untrusted input.
- **Data leaving.** An agent with an HTTP tool or an `http` step can send what it
  knows outbound. Model calls themselves send your documents to your provider.
  Restrict tools per agent; the manifest is where you see what an agent can reach.
- **The gate is not a truth check.** It compares words. It flags paraphrase as
  unsupported and it cannot catch a lie assembled from true fragments.
- **Model output is not sanitised.** If you render an answer into HTML somewhere
  else, escape it there.
- **No secrets manager integration.** Environment variables only, today.

## Audit position

Every gateway call writes an audit row and a cost row — including denials and
cache hits. Every agent-authored file change is a git commit naming the run.
Every run has a persisted verdict and, now, the evidence passages it was measured
against, so an `unsupported` answer stays inspectable after the fact rather than
only in the live stream.

## Reviewing it yourself

The whole platform is one Go module with no runtime dependency on a service you
cannot see. The places worth your time, in order: `internal/gateway` (keys,
budgets, audit), `internal/authz` (tokens, scopes, tenant isolation),
`internal/selfext` (the file-writing path and its refusals), and
`internal/server/customapi.go` (folder-declared routes and the HMAC path).
