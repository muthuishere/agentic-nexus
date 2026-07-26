# Foundations: why agentic-nexus exists

One idea, written down for whoever you happen to be.

**An AI agent should be a folder you can read, and its answers should be
checkable against something.** Everything else here follows from that.

Most agent platforms are libraries you import, or hosted products you rent. Both
make the same trade: the agent becomes something you configure rather than
something you can open. agentic-nexus goes the other way — an agent is a
directory with a text file in it, it runs from one binary with no services to
install, and every answer it gives can carry a verdict saying whether the
documents actually supported it.

## Pick your door

| If you are | Read |
|---|---|
| Not a programmer, and someone said "we're getting an AI agent" | [01 — if you are not a developer](01-if-you-are-not-a-developer.md) |
| Going to build the agents and workflows | [02 — if you build agents](02-if-you-build-agents.md) |
| Responsible for this across a company | [03 — if you run a platform team](03-if-you-run-a-platform-team.md) |
| The person who has to say yes on security | [04 — if you own security](04-if-you-own-security.md) |
| Paying for it, or deciding whether to | [05 — if you pay the bill](05-if-you-pay-the-bill.md) |
| On call when it misbehaves | [06 — if you keep it running](06-if-you-keep-it-running.md) |
| Going to work on the code | [07 — if you work on the code](07-if-you-work-on-the-code.md) |
| Not convinced any of this is a good idea | [08 — if you are sceptical](08-if-you-are-sceptical.md) |

## The three claims, in one paragraph each

**Grounded.** When an agent answers from documents, the platform checks each
sentence against the passages it actually retrieved, and labels the answer
`supported`, `unsupported`, `no-evidence` or `refused`. That check runs with **no
model call** — it is text comparison, so it costs nothing and cannot itself
hallucinate. It is a tripwire, not a truth oracle: it tells you whether an answer
is grounded *in the text*, not whether it is correct. See
[why the verdict is honest](01-if-you-are-not-a-developer.md#what-the-verdict-means).

**Alive.** Agents are not only called; they can also wake up. They have
schedules, they can create their own scheduled jobs, they can be triggered by a
webhook, and — when you explicitly allow it — they can write new agents, skills
and notes, with every change validated and committed to git before it applies.

**Simple.** One binary. `agentic-nexus init`, then a folder per agent and a file
per workflow. SQLite by default, so there is no database to provision. Postgres
when you want many machines sharing one view. No runtime to install, nothing to
compile at deploy time.

## What is honestly not here yet

Written down on purpose, because a foundations document that only lists strengths
is advertising:

- **Traces do not fire yet.** The tracing layer is written and tested, but the
  underlying agent runtime has no place to attach it, and fixing that means
  changing another project's public interface. Metrics and the cost ledger do
  work.
- **The TypeScript client is not published** to npm. It exists and is tested; it
  has simply not been released.
- **Run history has no time filter**, so the ops charts cover the most recent
  page of runs rather than an arbitrary window.
- **Core API errors are plain text**, not machine-readable codes. The LLM gateway
  is the exception.

If one of those matters to you, it is a small piece of work, not a redesign — and
you now know before you invest.
