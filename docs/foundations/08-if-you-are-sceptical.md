# If you are sceptical

Good. Here are the strongest objections, answered without spin. Where the
objection lands, it is marked as landing.

## "Agents are a fad and this will be obsolete."

Partly conceded. What is likely durable is not "agents" but the boring parts: a
folder describing a task, a durable runner that survives a crash, metered spend,
central credentials, an audit trail. Those outlive whichever model is fashionable.
The runner does not care what a model call costs or which provider serves it — a
new provider is a base URL.

What is genuinely at risk is the *shape* of prompting and tool-calling. If that
changes radically, the manifests change and the engine does not.

## "The grounding check is trivial word matching. That is not verification."

Correct, and stated in every document here. It compares content words to retrieved
passages. It flags paraphrase as `unsupported`, and it cannot catch a falsehood
assembled from true fragments.

Why keep it: it costs nothing, runs on every answer, cannot itself hallucinate,
and catches the failure that actually causes damage — confident invention. A
model-judged scorer that understands paraphrase is planned and not built. If you
need semantic evaluation today, this is not it.

**This objection lands** if your agents summarise by design. Turn verification off
for those and know that you have, rather than living with noise.

## "YAML as a programming language is a well-known mistake."

Largely agreed, which is why the YAML tier deliberately cannot compute. No
expressions, no conditionals beyond a literal comparison, no loops except
`foreach` over a resolved list. References are data lookups, and an unresolvable
one is an error. Reviewing a declarative workflow is reviewing data.

When you need logic you use the JS tier — which runs at *compile* time only,
producing the same graph — or you put the logic behind a tool or an HTTP endpoint.
If your workflows want real branching logic in the workflow file itself, you will
find this frustrating, and that frustration is the design pushing back.

## "One binary sounds nice until we need to scale."

Fair. Today: many nodes plus a hub, sharing Postgres. A worker profile runs the
scheduler with no HTTP listener. What does **not** exist is a distributed workflow
engine or an event bus — workflow execution is in-process, durable via a
write-ahead log. That was rejected on purpose until someone has the load to
justify it, and it is revisited every milestone.

**This objection lands** if you need thousands of concurrent long-running
workflows across a cluster. Use Temporal for that, and let agents be steps in it.

## "Letting an agent write files is reckless."

It is the feature most likely to cause an incident, and it is off unless a
manifest declares `manage:`. When on: validate against the real parser before
applying, refuse anything invalid without touching disk, confine writes to the
project tree (real symlink-escape tests, not just string checks), commit each
change to git with the run id, and give the agent no way to mark its own work
verified.

That is defence in depth, not a proof. If you are not comfortable, leave it off —
nothing else depends on it.

## "You wrote most of this with AI. Why should I trust it?"

Because the checks are in the repo, not in the claim. Tests, `-race`, two-driver
conformance for storage, and a documented requirement to smoke-test the real
binary against a real provider before calling a milestone done. That last rule
exists precisely because confident-looking work was wrong six times, and each
time the real run found it in seconds.

Read `docs/adr/` for the decisions and `openspec/changes/` for what was specified
versus built. The honest gaps are listed in `README.md` here and in the
dashboard's own `/ui/system` page. A project that hides its gap list is asking for
trust; one that publishes it is offering evidence.

## "Why not just use Mastra / LangChain / the provider's SDK?"

Often you should. If your team is TypeScript-native, wants many adapters today,
and has no central-credentials problem, Mastra is more mature at the edges.

Use this when: you want agents readable by non-programmers, you need a verdict on
whether answers came from your documents, or forty people are already spending
your model budget from laptops with pasted keys and you need that under one roof.
If none of those is your problem, the honest recommendation is to use something
else.

## The strongest objection I have not answered

Nobody has run this in production at scale for a year. Every claim here is backed
by tests and by hands-on runs of the real binary — not by operational history.
Treat it as a well-built young thing, and pilot it on something that matters
enough to be real but not enough to hurt.
