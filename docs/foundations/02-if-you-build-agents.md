# If you build agents

You are the person who will write the manifests and the workflows. Here is the
model, and the parts where it deliberately differs from what you are used to.

## There is no library to import

This is the biggest difference from Mastra, LangChain and friends. You do not
`npm install` anything and write a program that constructs an agent. You write
data files, and a binary runs them.

```
agents/reviewer/agent.yaml     an agent
workflows/pr-review.yaml       a workflow
```

The consequence worth internalising: **there is no place to hide logic.** If a
behaviour exists, it is in a file you can read, or it is in the platform and
documented. You cannot end up with an agent whose real behaviour lives in a
closure three modules deep.

The trade is real, and you should know it: when you genuinely need arbitrary
logic, you either write a `workflow.js` (a JavaScript builder that runs in a
sandbox at *compile* time only, producing the same graph the YAML tier produces),
or you expose your logic as a tool or an HTTP endpoint and call it from a step.
You do not get to drop into Go mid-workflow.

## An agent

```yaml
does: reviews pull requests for correctness and security
model:
  name: gpt-4o-mini
grounding:
  docs: true          # answer from this folder's docs/
  verify: annotate    # check answers; flag unsupported claims
budget:
  maxTurns: 6
schedule:
  - cron: "0 9 * * 1"
    prompt: "Summarise last week's reviews"
tools:
  cron: true          # let this agent manage its own schedules
manage: [wiki]        # let it write notes (validated + git-committed)
```

Decoding is **strict**: an unknown key is an error, not a shrug. A typo fails the
folder loudly and leaves every other folder working.

`verify:` is `off`, `annotate` or `refuse`. `annotate` flags unsupported claims
inline; `refuse` replaces an answer with a refusal when nothing relevant was
retrieved. Default to `annotate` and read the [verdict
caveat](01-if-you-are-not-a-developer.md#what-the-verdict-means) — the gate is
extractive-strict and will flag paraphrase.

## A workflow

```yaml
flow:
  - id: diff
    uses: file
    with: {path: "${run.input.diff_file}"}

  - id: review
    uses: "agent:reviewer"
    with:
      prompt: "Review this diff.\n\n${steps.diff.output.text}"
      evidence: ["${steps.diff.output.text}"]   # what the verdict is measured against
    verify: annotate
    on_error: retry
    retries: 3

  - id: gate
    wait: approval        # parks here until a human or a webhook says so

  - id: publish
    uses: http
    with: {url: "https://example.invalid/hook", method: POST, body: "${steps.review.output.answer}"}
```

Step kinds: `agent:<name>`, `tool:<agent>.<tool>`, `http`, `file`, and
`workflow:<name>`. Control flow: sequential, `parallel`, `branch`, `foreach`,
`wait`. Failure policy per step: `fail` (default), `continue`, `retry`.

Three details that will bite you if you do not know them:

1. **Refs are data, not expressions.** `${steps.x.output.y}`, `${item}`,
   `${run.input.f}`, `${env.NAME}` — and nothing else. An unresolvable ref is an
   **error**, never an empty string, because a workflow running on silently wrong
   input is worse than one that stops.
2. **Steps are at-least-once.** Completed steps are never re-run after a crash,
   but a step that was *in flight* when the process died runs again. Make steps
   idempotent. We say this rather than implying exactly-once, which a write-ahead
   log cannot give you.
3. **`evidence:` is what gets verified.** If a step hands an agent material
   through the prompt, pass the same material as `evidence:` — otherwise the
   verdict is `no-evidence`, because the agent retrieved nothing itself.

`${env.NAME}` values are scrubbed out of the stored run snapshot, so a step that
echoes its own headers cannot turn your run history into a credential store. The
flip side: an env value does not survive a resume — re-reference `${env.NAME}` in
the step that needs it.

## Running things

```
agentic-nexus run reviewer "check this" --json     # one turn
agentic-nexus workflow run pr-review --json        # a whole workflow
agentic-nexus workflow run pr-review --resume <id> --event approval
agentic-nexus dev                                  # server + dashboard + hot reload
```

Exit codes are the contract: non-zero when a run fails, **zero when a workflow
suspends** — waiting for a human is not a failure, and CI should not treat it as
one. `--json` puts the record on stdout and diagnostics on stderr, so `| jq`
always works.

Hot reload means editing `agent.yaml` while `dev` runs takes effect. A folder that
stops compiling is reported and isolated; the others keep working.

## Four surfaces, always

Every capability is reachable from the HTTP API, the CLI, the dashboard, and as an
agent skill. If you find something reachable from only one, that is a bug — and
if you add a feature, it is not finished until it has all four.

## Testing your own work

Write tests for your workflows the way we write ours: use a fake HTTP upstream for
speed, then **run the real thing against a real provider before you believe it**.
Six real defects in this codebase were invisible to fake-upstream tests and
obvious within seconds of a real call — including the platform flagging an agent
`unsupported` for citing its own source. Your workflows will be no different.
