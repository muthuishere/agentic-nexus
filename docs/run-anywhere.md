# Run anywhere: CI, PR review, and one-shot runs

ADR 0001 decision 6 promises that a workflow runs the same way on a laptop, in a
CI job, and inside a long-lived server — because the runner is the same single
static binary either way. This document is that promise as usable instructions.

Nothing here is a special CI code path. `agentic-nexus workflow run` is the same
verb a developer uses locally; CI just happens to be a machine with a checkout.

## What makes a CI runner work

Three properties of the CLI, in the order you will care about them:

1. **Exit codes are the contract.** `run` and `workflow run` exit non-zero when
   the run fails, so a CI step fails without any wrapper script parsing output.
2. **`--json` puts the record on stdout, diagnostics on stderr.** Pipe stdout to
   `jq` and you have the answer, the verifier verdict, tokens, and step outputs;
   progress noise never contaminates it.
3. **A suspended run exits 0.** A workflow that parks on a `wait` step is not
   broken — it is waiting for a human or a webhook. CI treats it as success and
   the run resumes later, from anywhere, against the same database.

## Zero-config in CI

The binary needs a project directory (`nexus.yaml`, `agents/`, `workflows/`) and
one environment variable holding the provider key. Nothing else — no server, no
database to provision (SQLite is a file), no daemon.

```yaml
# .github/workflows/pr-review.yml
name: PR review
on: pull_request

jobs:
  review:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0            # the reviewer diffs against the base branch

      - uses: actions/setup-go@v5
        with: { go-version: '1.23' }

      - name: Install agentic-nexus
        run: go build -o /usr/local/bin/agentic-nexus ./cmd/agentic-nexus

      - name: Review the diff
        env:
          # The NAME is configured in nexus.yaml (provider.api_key_env);
          # the VALUE only ever exists as an environment variable.
          OPENAI_API_KEY: ${{ secrets.OPENAI_API_KEY }}
          PR_NUMBER: ${{ github.event.pull_request.number }}
        run: |
          mkdir -p .nexus
          git diff --unified=0 "origin/${{ github.base_ref }}...HEAD" > .nexus/diff.patch
          agentic-nexus workflow run pr-review \
            --input "{\"pr\":\"$PR_NUMBER\",\"diff_file\":\".nexus/diff.patch\"}" \
            --json > review.json

      - name: Post the review
        if: always()
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        run: |
          jq -r '.steps.review.answer' review.json > body.md
          gh pr comment "$PR_NUMBER" --body-file body.md
```

Two details worth copying rather than reinventing:

- **The key is passed by name, not by value.** `nexus.yaml` says
  `provider.api_key_env: OPENAI_API_KEY`; the value is read from the environment
  at the moment of the call. No secret is written to config, printed, or passed
  as an argument — including in CI logs.
- **`--json > review.json`, then `jq`.** Because diagnostics go to stderr, the
  redirect captures a clean JSON document even when the run logs progress.

## A PR reviewer is an agent plus a workflow

The agent is a folder; the workflow is a file. Neither knows it is running in CI.

```yaml
# workflows/pr-review.yaml
flow:
  - id: diff
    uses: file                       # reads from inside the project only
    with:
      path: "${run.input.diff_file}"

  - id: review
    uses: "agent:reviewer"
    with:
      prompt: |
        Review this diff for correctness and security. PR ${run.input.pr}

        ${steps.diff.output.text}
    verify: annotate                 # unsupported claims are flagged, not hidden
```

`uses: file` is confined to the project directory: absolute paths, `..`, and
symlinks resolving outside are all refused, and the read is size-capped. A
workflow file is data — often written by someone not thinking about what it can
reach — so the capability is granted explicitly (the runner needs a project root)
rather than assumed. That is also why the CI job above writes the diff inside the
checkout rather than to `/tmp`: a path outside the project is refused by design.

`verify: annotate` is the part worth keeping: the reviewer's claims are checked
against the evidence it actually retrieved, and unsupported ones are flagged in
the output rather than silently published to a PR.

## Exit codes

| Situation | Exit | Why |
|---|---|---|
| Run completed | 0 | |
| Run failed (a step errored, upstream 5xx, budget denial) | 1 | CI should fail |
| Run suspended on a `wait` step | 0 | Waiting for a human is not a failure |
| Unknown agent / workflow, bad `--input` JSON, missing arguments | 1 | Configuration error, reported on stderr |
| `serve` with no tokens configured | 1 | Refuses to start unauthenticated |

## Resuming a suspended run

A run that parked on `wait: approval` is durable. Any process with the same
database resumes it — a later CI job, a laptop, a webhook hitting the server:

```bash
agentic-nexus workflow run pr-review \
  --resume run-a2b794bd9a41f4ef \
  --event approval \
  --input '{"by":"muthu"}'
```

Completed steps are **not** re-executed. A step that was in flight when the
process died **is** re-executed: semantics are at-least-once, so steps should be
idempotent. That is a property of a write-ahead log, and it is stated here rather
than papered over.

## One-shot agent runs

For a single turn with no workflow:

```bash
agentic-nexus run reviewer "Summarise the risk in this change" --json \
  | jq -r '.answer, .verdict'
```

`verdict` is the grounding gate's answer for that run: `supported`,
`unsupported`, `no-evidence`, `refused`, or `off`. In CI, gating on it is a
one-liner — and it costs no model call, because the check is deterministic.

## Fleet mode in CI

A CI node can join the enterprise hub like any other node, so runs from pipelines
appear in the same single pane as runs from laptops:

```bash
export NEXUS_ENROLL_SECRET="${{ secrets.NEXUS_ENROLL_SECRET }}"
agentic-nexus join https://nexus.corp --node "ci-${GITHUB_RUN_ID}"
```

Enrollment stores a per-node token (mode 0600) and, on a hub-provided LLM
gateway, the job needs no provider key of its own — the gateway holds the keys,
enforces the budget, and audits the call.

## What is deliberately not here

- **No `agentic-nexus ci` verb.** A CI-specific verb would drift from the verb
  developers actually use. The run-anywhere property comes from there being one
  runner, not from a CI-shaped wrapper around it.
- **No published GitHub Action yet.** The example above builds the binary from
  the repo. A tagged action is packaging work, not platform work, and is left
  until the binary has releases to pin to.
