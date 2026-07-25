import { useState } from "react";

import { Empty, ErrorBox, PageHead, Spinner, StatusBadge, VerdictBadge } from "../components/ui";
import { duration, relTime, runLatencyMs, truncate } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link } from "../lib/router";

/**
 * Runs history — `GET /api/runs?agent=&status=`.
 *
 * The route supports exactly those two filters and caps the page at 100 rows
 * server-side. There is no time-range filter and no pagination cursor, so this
 * page offers neither: it filters what the API filters and says what it is
 * showing, rather than implying a completeness it cannot deliver.
 */
export function RunsPage(): JSX.Element {
  const [agent, setAgent] = useState("");
  const [status, setStatus] = useState("");
  const [applied, setApplied] = useState({ agent: "", status: "" });

  const agents = useAsync((signal) => nexus.agents.list({ signal }), []);
  const runs = useAsync(
    (signal) => nexus.runs.list({ agent: applied.agent, status: applied.status }, { signal }),
    [applied.agent, applied.status],
  );

  return (
    <>
      <PageHead
        title="Runs"
        sub="Every agent run the store recorded, newest first."
        actions={<button onClick={runs.reload}>Refresh</button>}
      />

      <form
        className="filters"
        onSubmit={(e) => {
          e.preventDefault();
          setApplied({ agent, status });
        }}
      >
        <label>
          Agent
          <select value={agent} onChange={(e) => setAgent(e.target.value)}>
            <option value="">all</option>
            {(agents.data ?? []).map((a) => (
              <option key={a.name} value={a.name}>
                {a.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          Status
          <select value={status} onChange={(e) => setStatus(e.target.value)}>
            <option value="">all</option>
            <option value="running">running</option>
            <option value="succeeded">succeeded</option>
            <option value="failed">failed</option>
          </select>
        </label>
        <button type="submit">Apply</button>
        {(applied.agent || applied.status) && (
          <button
            type="button"
            onClick={() => {
              setAgent("");
              setStatus("");
              setApplied({ agent: "", status: "" });
            }}
          >
            Clear
          </button>
        )}
      </form>

      {runs.error ? <ErrorBox error={runs.error} what="GET /api/runs" /> : null}
      {runs.loading && !runs.data ? <Spinner /> : null}
      {runs.data && runs.data.length === 0 ? <Empty>No runs match.</Empty> : null}

      {runs.data && runs.data.length > 0 ? (
        <>
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>Started</th>
                  <th>Agent</th>
                  <th>Status</th>
                  <th>Verdict</th>
                  <th>Prompt</th>
                  <th className="num">Tokens</th>
                  <th className="num">Turns</th>
                  <th className="num">Latency</th>
                </tr>
              </thead>
              <tbody>
                {runs.data.map((r) => {
                  const ms = runLatencyMs(r.started_at, r.finished_at);
                  return (
                    <tr key={r.id}>
                      <td className="nowrap small">
                        <Link to={`/runs/${encodeURIComponent(r.id)}`}>{relTime(r.started_at)}</Link>
                      </td>
                      <td className="nowrap">
                        <Link to={`/agents/${encodeURIComponent(r.agent)}`}>{r.agent}</Link>
                      </td>
                      <td>
                        <StatusBadge status={r.status} />
                      </td>
                      <td>
                        <VerdictBadge verdict={r.verdict} />
                      </td>
                      <td className="small">{truncate(r.prompt, 60)}</td>
                      <td className="num small">{r.tokens || "—"}</td>
                      <td className="num small">{r.turns || "—"}</td>
                      <td className="num small nowrap">{ms === undefined ? "—" : duration(ms)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          <p className="small dim">
            {runs.data.length} run{runs.data.length === 1 ? "" : "s"} shown.
            {runs.data.length >= 100
              ? " The API caps a page at 100 rows and offers no cursor, so older runs are not reachable from here."
              : ""}
          </p>
        </>
      ) : null}
    </>
  );
}
