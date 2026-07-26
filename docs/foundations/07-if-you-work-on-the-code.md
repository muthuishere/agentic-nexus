# If you work on the code

The codebase has opinions. Knowing them up front saves you from arguing with it.

## The three gates

Every non-trivial change goes ADR → OpenSpec proposal → TDD implementation, in
that order. `docs/adr/` holds the decisions and why; `openspec/changes/` holds the
in-flight specs with their task lists. Read `CLAUDE.md` — it is the working
agreement, not decoration.

The reason is not process for its own sake: it is that "why is it like this"
should be answerable from the repo two years from now.

## Layout, and the one rule that matters most

```
cmd/agentic-nexus/     flag parsing and dispatch only
internal/manifest/     agent.yaml — pure data, no runtime imports
internal/runtime/      THE ONLY package that touches toolnexus
internal/workflow/     the engine: a pure Graph executor
internal/steps/        what a step actually does (agent/tool/http/file/sub-workflow)
internal/store/        SQLite + Postgres behind one interface
internal/storebind/    binds interface-first packages to the real store
internal/{server,cli}/ the surfaces
web/, clients/typescript/   dashboard and SDK
```

**`internal/runtime` is the single toolnexus choke point.** The agent runtime is
pre-1.0; when it changes, exactly one package should need editing. If you find
yourself importing toolnexus anywhere else, that is the bug.

The second rule: **`internal/workflow` has no dependencies on the platform.** The
engine takes a `Store` interface and an `Invoke` function. That is why it can be
tested with no provider, no server and no network — and why `internal/steps`
exists separately.

## Interface-first, then bound

Several packages (`workflow`, `obs`, `gateway`, `hub`) define the narrow
persistence interface they need *inside themselves* and are tested against fakes.
`internal/storebind` implements those over the real store. This keeps the store
from depending on every consumer and vice versa.

If you add a binding, add an **agreement test**: replay one script of operations
against both the reference in-memory implementation and the real one, and fail on
divergence. That is what stops the two drifting.

## Testing rules that are not negotiable

1. **Test the property, not the status code.** "The manifest round-trips
   byte-for-byte including comments" is a test. "PUT returned 200" is not.
2. **Table-driven, and honest about skips.** The store suite runs against SQLite
   always and Postgres when `NEXUS_TEST_PG` is set — and reports **skipped**
   rather than passing when it is not.
3. **Then run the real thing.** Fake upstreams have missed six real defects in
   this repo, each obvious within seconds of a real provider call: a schema field
   marshalled as `null` that OpenAI rejects outright; a punctuation-only "claim";
   an empty evidence buffer for material supplied by a workflow; **an agent
   flagged `unsupported` for citing its own source**; a gateway that denied
   everyone because an empty policy store fails closed; and a resume that returned
   `202` and silently did nothing. There is a task in every milestone for this,
   deliberately.
4. **Injected clocks, not sleeps.** Liveness, schedules, budget windows and SSE
   heartbeats are all tested with an injected time source or tick channel.
5. **`-race` on anything concurrent**: server, workflow, gateway, hub, cli, stream.

## Conventions you will trip over otherwise

- **Strict decoding everywhere.** Unknown YAML keys are errors. A typo must fail
  loudly.
- **An unresolvable reference is an error, never an empty string.**
- **Secrets by name.** Config carries env var *names*; values are read at use.
  Never write a secret literal into code, a test, or a comment — use an obvious
  fake like `YOUR_KEY_HERE`.
- **A missing dependency degrades, never panics.** A nil registry means the route
  answers 503. The server is wired in stages by the CLI, and a half-wired server
  must stay standing.
- **Four surfaces.** A capability reachable from only the API is half-shipped:
  HTTP, CLI, dashboard, agent skill.
- **`task web` rebuilds the dashboard bundle into `internal/web/dist`. Restore the
  committed placeholder afterwards** (`git checkout internal/web/dist/index.html`)
  — a `go build` must keep working with no npm installed, and there is a check for
  it.

## Verifying before you claim done

```
gofmt -l internal cmd
go build ./... && go vet ./... && go test ./...
go test -race ./internal/server ./internal/cli ./internal/workflow
cd clients/typescript && npm test
```

Then run the binary. Then say it works.

## Where the honest gaps are

`docs/foundations/README.md` lists them, and the dashboard's `/ui/system` page
keeps a live list with a closed ledger. If you close one, move it — an out-of-date
gap list is worse than none, because it teaches people not to trust the list.
