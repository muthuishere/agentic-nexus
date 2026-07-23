# S11 — token scopes + per-agent ACL middleware (shape-finding)

Bearer-token authorization for the platform API: scopes, a per-agent
allowlist, and tenant isolation — as plain `net/http` middleware.

## Token model (`authz.go`)

```go
Token {
    Token  string    // the bearer credential
    Tenant string    // every token belongs to exactly one tenant
    Scopes []Scope   // subset of read | write | run | admin
    Agents []string  // allowlist of agent names, or ["*"] = whole tenant
}
```

- **`admin` implies every scope** (`HasScope`); it does not cross tenants.
- The allowlist is by agent *name*; the tenant boundary is separate (below).
- In-memory `Store` for the spike; the shape only needs `Lookup(token)`.

## Middleware shape

```go
Authorize(store, scope, agentFromPath) func(http.Handler) http.Handler
```

Decision ladder (first hit wins):

| check | failure |
|---|---|
| `Authorization: Bearer <t>` present (scheme case-insensitive) | 401 + `WWW-Authenticate` |
| token known to the store | 401 |
| token has `scope` (admin implies all) | 403 "insufficient scope" |
| `agentFromPath`: `r.PathValue("name")` in allowlist or `"*"` | 403 "agent not permitted" |

On success the full `Identity{Tenant, Token}` is stamped into the request
context (`IdentityFrom` / `TenantFrom`) — handlers never re-parse the header.

Wiring (Go 1.22 method+wildcard patterns, one middleware per route):

```go
GET  /agents             → Authorize(store, ScopeRead,  false)
POST /agents/{name}/run  → Authorize(store, ScopeRun,   true)
PUT  /agents/{name}      → Authorize(store, ScopeWrite, true)
POST /admin/tokens       → Authorize(store, ScopeAdmin, false)
```

## Tenant isolation: two layers, deliberately

1. **Middleware** enforces the *name* allowlist → 403 on any non-allowlisted
   agent name (this is what blocks a tenant-A token naming tenant-B's agent).
2. **Handlers resolve resources tenant-scoped** — an agent's identity is
   `(tenant, name)`, and `Agents.Get(id.Tenant, name)` only ever looks inside
   the caller's tenant. So a wildcard token naming an agent that exists only
   in another tenant gets **404, not 403**: cross-tenant resources are
   invisible, not merely forbidden (no existence oracle).
3. `GET /agents` filters by tenant AND allowlist (`ListVisible`) — a token
   lists only what it may touch.
4. `POST /admin/tokens` pins minted tokens to the **minter's** tenant — an
   admin cannot issue credentials into another tenant.

## Edge cases found

- **403 vs 404 split** — allowlist violations 403 (the caller knew the name);
  cross-tenant lookups 404 (don't confirm the resource exists). Same-name
  agents in two tenants (both have `support-bot`) exercise this: the tuple
  `(tenant, name)` is the identity, never the bare name.
- **Header handling** — the `Bearer` scheme must match case-insensitively
  (RFC 7235); "`Bearer `" with an empty credential is a missing token, not an
  empty-string lookup. 401 responses carry `WWW-Authenticate`.
- **Context stamping** — stamping the whole `Identity` (not just the tenant
  string) lets the list handler filter by allowlist without a second store
  lookup.
- **Empty list is `[]`, not `null`** — `ListVisible` returns a non-nil slice
  so JSON stays a well-typed array for zero-visibility tokens.

## Verify

```
go test ./... -race
```

All green: scope matrix (16-row table: no/unknown token, read/run/write/admin
crosses over all four routes), multi-tenant isolation (allowlisted run ok,
cross-tenant 403, wildcard cross-tenant 404, per-token list filtering),
minted-token tenant pinning, plus unit tables for `HasScope`/`AllowsAgent`
and bearer parsing.
