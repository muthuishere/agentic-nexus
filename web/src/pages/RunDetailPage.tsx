import { flaggedClaims, gateScore, stripGateAnnotation } from "@agentic-nexus/client";

import { ApiGap, ErrorBox, PageHead, Spinner, StatusBadge, VerdictBadge, VerdictExplainer } from "../components/ui";
import { duration, num, relTime, runLatencyMs, shortTime } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link } from "../lib/router";

/**
 * Run detail — `GET /api/runs/{id}`, which returns `{run, scores}`.
 *
 * The dashboard spec asks this page to show, for an unsupported answer, "which
 * claims were flagged and which passages were retrieved". Exactly one of those is
 * obtainable today:
 *
 *  - **flagged claims** — recoverable, but only by PARSING the gate's score
 *    `reason` (`"unsupported claims: a | b"`). There is no structured field. The
 *    SDK's `flaggedClaims()` owns that parse so it is in one place;
 *  - **retrieved passages** — NOT obtainable. `executor.RunOutcome.Sources`
 *    exists only on the live stream's terminal `done` event; the `runs` table has
 *    no passages column and no route returns them. So this page says so instead
 *    of showing an empty list that looks like "nothing was retrieved".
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
                paraphrase lands here too — this is a list of sentences to CHECK, not a list of errors.
              </p>
              {claims.map((c, i) => (
                <div className="claim small" key={i}>
                  {c}
                </div>
              ))}
            </>
          ) : null}

          <h3>Retrieved passages</h3>
          <ApiGap needs="the passages a stored run was checked against">
            <code>executor.RunOutcome.Sources</code> is published on the live stream&apos;s terminal <code>done</code>{" "}
            event, but it is not persisted and <code>GET /api/runs/{"{id}"}</code> does not return it. Passages are
            therefore visible while a run streams (the agent&apos;s chat panel shows them) and unavailable afterwards.
            Adding them to the run record — API, CLI and SDK together — would close this.
          </ApiGap>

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
