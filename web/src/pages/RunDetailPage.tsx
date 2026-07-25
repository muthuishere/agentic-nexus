import { flaggedClaims, gateScore, stripGateAnnotation } from "@agentic-nexus/client";
import type { Passage, Verdict } from "@agentic-nexus/client";

import { Badge, ErrorBox, PageHead, Spinner, StatusBadge, VerdictBadge, VerdictExplainer } from "../components/ui";
import { duration, num, relTime, runLatencyMs, shortTime } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link } from "../lib/router";

/**
 * Run detail — `GET /api/runs/{id}`, which returns `{run, scores}`.
 *
 * The dashboard spec asks this page to show, for an unsupported answer, "which
 * claims were flagged and which passages were retrieved". Both now come from the
 * one route:
 *
 *  - **retrieved passages** — `sources` (always an array) plus `sources_dropped`.
 *    The store caps a passage at 8 KiB and a run at 64 passages, so this page
 *    renders BOTH bounds: a clipped passage is marked, and the dropped count is
 *    stated. That is not pedantry — evidence shown as complete when it is not
 *    makes a verdict misleading, since the missing tail could be the very sentence
 *    that supported a flagged claim;
 *  - **flagged claims** — still recovered by PARSING the gate's score `reason`
 *    (`"unsupported claims: a | b"`); there is no structured field for them. The
 *    SDK's `flaggedClaims()` owns that parse so it lives in exactly one place.
 */
export function RunDetailPage({ id }: { id: string }): JSX.Element {
  const { data, error, loading, reload } = useAsync((signal) => nexus.runs.get(id, { signal }), [id]);

  const run = data?.run;
  const gate = gateScore(data?.scores);
  const claims = flaggedClaims(data?.scores);
  const answer = run ? stripGateAnnotation(run.answer) : undefined;
  const latency = run ? runLatencyMs(run.started_at, run.finished_at) : undefined;

  return (
    <>
      <PageHead
        title="Run"
        sub={<code className="mono">{id}</code>}
        actions={
          <>
            <Link to="/runs" className="btn">
              ← All runs
            </Link>
            <button onClick={reload}>Refresh</button>
          </>
        }
      />

      {error ? <ErrorBox error={error} what={`GET /api/runs/${id}`} /> : null}
      {loading && !data ? <Spinner /> : null}

      {run ? (
        <div className="stack">
          <div className="card">
            <dl className="kv">
              <dt>Agent</dt>
              <dd>
                <Link to={`/agents/${encodeURIComponent(run.agent)}`}>{run.agent}</Link>
              </dd>
              <dt>Status</dt>
              <dd>
                <StatusBadge status={run.status} /> <VerdictBadge verdict={run.verdict} />
              </dd>
              <dt>Started</dt>
              <dd className="small">
                {shortTime(run.started_at)} <span className="dim">({relTime(run.started_at)})</span>
              </dd>
              <dt>Finished</dt>
              <dd className="small">
                {run.finished_at ? shortTime(run.finished_at) : <span className="dim">still running</span>}
                {latency !== undefined ? <span className="dim"> · {duration(latency)}</span> : null}
              </dd>
              <dt>Usage</dt>
              <dd className="small">
                {num(run.tokens)} tokens · {num(run.turns)} turn{run.turns === 1 ? "" : "s"}
              </dd>
            </dl>
          </div>

          <h2>Prompt</h2>
          <pre>{run.prompt}</pre>

          <h2>Answer</h2>
          {run.answer ? (
            <>
              <pre>{answer!.answer}</pre>
              {answer!.annotation ? (
                <p className="small dim">
                  The platform appended a note to the stored answer:{" "}
                  <code className="mono">[{answer!.annotation}]</code> — that is the gate&apos;s text, not the
                  agent&apos;s.
                </p>
              ) : null}
            </>
          ) : (
            <p className="dim small">No answer recorded.</p>
          )}

          <h2>Grounding</h2>
          <VerdictExplainer verdict={run.verdict} />

          {gate ? (
            <div className="card">
              <dl className="kv">
                <dt>Scorer</dt>
                <dd className="mono small">{gate.scorer}</dd>
                <dt>Value</dt>
                <dd className="small">{gate.value}</dd>
                <dt>Reason</dt>
                <dd className="small">{gate.reason || <span className="dim">—</span>}</dd>
              </dl>
            </div>
          ) : null}

          {claims.length > 0 ? (
            <>
              <h3>Flagged claims ({claims.length})</h3>
              <p className="small dim">
                Each sentence below was not found, close to verbatim, in any single retrieved passage. A correct
                paraphrase lands here too — this is a list of sentences to CHECK against the passages further down, not a
                list of errors.
              </p>
              {claims.map((c, i) => (
                <div className="claim small" key={i}>
                  {c}
                </div>
              ))}
            </>
          ) : null}

          <Evidence sources={data?.sources ?? []} dropped={data?.sources_dropped ?? 0} verdict={run.verdict} />

          {(data?.scores ?? []).filter((s) => s.scorer !== gate?.scorer).length > 0 ? (
            <>
              <h2>Other scores</h2>
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>Scorer</th>
                      <th className="num">Value</th>
                      <th>Verdict</th>
                      <th>Reason</th>
                    </tr>
                  </thead>
                  <tbody>
                    {data!.scores
                      .filter((s) => s.scorer !== gate?.scorer)
                      .map((s) => (
                        <tr key={s.scorer}>
                          <td className="mono small">{s.scorer}</td>
                          <td className="num small">{s.value}</td>
                          <td className="small">{s.verdict}</td>
                          <td className="small">{s.reason}</td>
                        </tr>
                      ))}
                  </tbody>
                </table>
              </div>
            </>
          ) : null}
        </div>
      ) : null}
    </>
  );
}

/**
 * Evidence renders the passages the verdict was measured against, and is honest
 * about the two ways the stored set can be incomplete.
 *
 * Why both bounds are shown rather than quietly absorbed:
 *
 *  - a `truncated` passage was clipped at 8 KiB. Rendering it as whole invites the
 *    reader to conclude "the passage does not contain that claim" when the tail
 *    they cannot see might;
 *  - `sources_dropped > 0` means the run retrieved MORE passages than were kept.
 *    A claim the gate flagged may have been supported by a passage that is not on
 *    this page at all, so an `unsupported` verdict here is not fully reviewable —
 *    and the page has to say that rather than let it be inferred.
 */
function Evidence({
  sources,
  dropped,
  verdict,
}: {
  sources: Passage[];
  dropped: number;
  verdict: Verdict | undefined;
}): JSX.Element {
  const truncated = sources.filter((s) => s.truncated).length;
  return (
    <>
      <h3>
        Retrieved passages{sources.length > 0 ? ` (${sources.length})` : ""}
      </h3>

      {sources.length === 0 ? (
        <div className={`notice ${verdict === "no-evidence" || verdict === "refused" ? "warn" : "info"}`}>
          <h4>No passages were retrieved for this run</h4>
          <p className="small">
            {verdict === "no-evidence" || verdict === "refused"
              ? "Which is exactly why the verdict is what it is: with nothing retrieved there was nothing to check the answer against."
              : "The gate had no evidence to measure this answer against. If this agent declares a grounding source, its retrieval returned nothing for this prompt."}
          </p>
        </div>
      ) : null}

      {dropped > 0 ? (
        <div className="notice warn">
          <h4>
            {dropped} further passage{dropped === 1 ? "" : "s"} was not stored
          </h4>
          <p className="small">
            A run keeps at most 64 passages. The evidence below is therefore INCOMPLETE, and a flagged claim may have been
            supported by a passage that is not on this page. Treat the verdict as provisional for this run.
          </p>
        </div>
      ) : null}

      {truncated > 0 ? (
        <p className="small dim">
          {truncated} passage{truncated === 1 ? " was" : "s were"} clipped to the 8 KiB per-passage cap and{" "}
          {truncated === 1 ? "is" : "are"} marked below. The gate ran against the full text at run time; only what is
          stored for review was shortened.
        </p>
      ) : null}

      {sources.map((p, i) => (
        <div className="passage" key={i}>
          <div className="src row" style={{ justifyContent: "space-between" }}>
            <span>
              [{i}] {p.source || "unnamed source"}
            </span>
            {p.truncated ? (
              <Badge kind="warn" title="Clipped to the 8 KiB storage cap — the end of this passage is not shown.">
                truncated
              </Badge>
            ) : null}
          </div>
          <div className="small">{p.text}</div>
        </div>
      ))}
    </>
  );
}
