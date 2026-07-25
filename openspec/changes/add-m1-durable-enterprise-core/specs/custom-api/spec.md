# custom-api

## ADDED Requirements

### Requirement: Folders may declare HTTP routes
An agent or workflow folder MAY declare `api:` entries (path, method, target,
auth). The platform SHALL mount them under the reserved `/x/...` namespace and
SHALL NOT allow a folder route to shadow a platform route.

#### Scenario: Route mounted and callable
- **WHEN** a folder declares `api: [{ path: /ask, method: POST, agent: support }]`
- **THEN** `POST /x/support/ask` runs that agent with the request body as input

#### Scenario: Invalid or conflicting route
- **WHEN** a declared path escapes its namespace (`..`, absolute) or collides
  with another folder's route
- **THEN** discovery reports the error for that folder and mounts nothing for it,
  leaving other folders unaffected

### Requirement: Every custom route declares its auth
A route SHALL declare one of: `token` (default; existing scopes and ACLs apply),
`webhook` (shared-secret HMAC header verified before any run starts), or
`public` (explicit opt-in, rate-limited).

#### Scenario: Webhook signature rejected
- **WHEN** a webhook route receives a payload whose HMAC header does not verify
- **THEN** the request is rejected with 401 and no run is created

#### Scenario: Async route
- **WHEN** an async route is invoked
- **THEN** the response is 202 with the run id, and the run's progress is
  observable on the existing run stream
