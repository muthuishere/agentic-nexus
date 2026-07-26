# If you are not a developer

You do not need to write code to use this. You do need to be willing to type a
few words into a terminal once, or have someone do it for you.

## What an "agent" actually is here

A folder. That is not a simplification for your benefit — it is literally how the
product works.

```
agents/support-bot/
  agent.yaml     what it is and which model it uses
  SOUL.md        how it should behave, in plain English
  docs/          the documents it is allowed to answer from
```

`SOUL.md` is a text file you write in normal language: "You answer questions about
our returns policy. Quote the policy. If it does not cover the question, say so."
`docs/` is where you put the returns policy.

That is the whole thing. No code, no configuration screens, no schema. If you can
put files in a folder, you can make an agent — and if you can read, you can audit
someone else's, because there is nothing hidden anywhere else.

## Getting one running

```
agentic-nexus init          # creates the folders and an example agent
agentic-nexus dev           # starts it, and opens a dashboard
```

The dashboard is a normal web page where you can chat with the agent, see its
past answers, and create new agents by filling in a form. Anything you do there
writes to those same folders — so the browser and the files can never disagree
about what an agent is.

## What the verdict means

This is the part worth understanding, because it is the reason to prefer this
over a chatbot.

Every answer that comes from documents gets a label:

| Verdict | Meaning in plain terms |
|---|---|
| `supported` | Every sentence matches the documents it looked at |
| `unsupported` | At least one sentence says something the documents do not |
| `no-evidence` | It answered without finding any relevant document at all |
| `refused` | It declined to answer, because nothing relevant existed |
| `off` | Checking was turned off for this agent |

**The important limitation, stated plainly:** the check is a word-level
comparison, not a judge. If your document says "click Reset Password" and the
agent says "you can reset it by clicking the reset button", that is *true* but
not *verbatim*, and it will be marked `unsupported`.

So read `unsupported` as **"not word-for-word from the documents — worth a
human look"**, not as "wrong". If your agents summarise or rephrase by design,
either tell them to quote ("Quote the lines you rely on" in `SOUL.md`) or turn
checking off for that agent and know that you have.

Why bother with a check this blunt? Because it costs nothing, it runs on every
answer, it cannot itself make things up, and it catches the failure that actually
hurts: an agent confidently stating something no document says.

## Things you can do without any code

- **Chat with an agent** and see, for each answer, which passages it used.
- **Give an agent a schedule** — one line in `agent.yaml` — so it runs on its own
  every morning and leaves its results where you can read them.
- **Get told when something breaks.** A failed run or a workflow waiting for your
  approval can be sent to a chat channel.
- **Approve things.** A workflow can stop and wait for a person; you approve it
  from the dashboard and it carries on from exactly where it paused, even days
  later.
- **See what it costs.** Spend and tokens, broken down by agent and by model.

## What will go wrong, and what it looks like

- **An agent answers "I could not find that in the documents."** Usually the
  document really does not cover it. Add the document.
- **Everything comes back `unsupported`.** Your agent is paraphrasing. See the
  limitation above — this is the most common confusion.
- **It costs more than you expected.** `agentic-nexus cost by model` will tell
  you where in one line.

## What this is not

It is not a chatbot that knows everything — it answers from what you give it. It
is not magic: a badly written `SOUL.md` produces a badly behaved agent, and the
fix is editing a text file. And it will not stop an agent from being wrong in
*style* or *judgement* — only from claiming things its documents do not say.
