import { useState } from "react";

import { Badge, Empty, ErrorBox, PageHead, Spinner, StatusBadge } from "../components/ui";
import { relTime } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link } from "../lib/router";

/**
 * Workflows — `GET /api/workflows` (definitions AND the files that failed to
 * compile) plus `GET /api/workflow-runs?workflow=&status=`.
 *
 * The compile errors are shown as prominently as the definitions. The API reports
 * them deliberately — "a broken folder gets the same isolation discipline" — and a
 * dashboard that rendered only the successes would hide the one thing an operator
 * needs to see after editing a definition file.
 */
export function WorkflowsPage(): JSX.Element {
  const [status, setStatus] = useState("");
  const defs = useAsync((signal) => nexus.workflows.list({ signal }), []);
  const runs = useAsync((signal) => nexus.workflowRuns.list({ status }, { signal }), [status]);

  const suspended = (runs.data ?? []).filter((r) => r.status === "suspended");

  return (
    <>
      <PageHead
        title="Workflows"
        sub="Durable multi-step graphs. A suspended run is a state, not a failure."
        actions={
          <button
            onClick={() => {
              defs.reload();
              runs.reload();
            }}
          >
            Refresh
          </button>
        }
      />

      {defs.error ? <ErrorBox error={defs.error} what="GET /api/workflows" /> : null}
      {defs.loading && !defs.data ? <Spinner /> : null}

      {defs.data && defs.data.errors.length > 0 ? (
        <div className="notice bad">
          <h4>
            {defs.data.errors.length} definition file{defs.data.errors.length === 1 ? "" : "s"} failed to compile
          </h4>
          {defs.data.errors.map((e, i) => (
            <p className="small mono" key={i}>
              {e.file}: {e.error}
            </p>
          ))}
        </div>
      ) : null}

      {suspended.length > 0 ? (
        <div className="notice warn">
          <h4>
            {suspended.length} run{suspended.length === 1 ? "" : "s"} waiting for an event
          </h4>
          <p className="small">
            Each is parked on a wait step and will continue the moment the event is delivered. Open one to see what it is
            waiting for and to deliver it.
          </p>
          <div className="row">
            {suspended.map((r) => (
              <Link key={r.id} to={`/workflow-runs/${encodeURIComponent(r.id)}`} className="btn">
                {r.workflow} · {r.waiting_step || "?"}
              </Link>
            ))}
          </div>
        </div>
      ) : null}

      <h2>Definitions</h2>
      {defs.data && defs.data.workflows.length === 0 ? <Empty>No workflow definitions loaded.</Empty> : null}
      {defs.data && defs.data.workflows.length > 0 ? (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th className="num">Steps</th>
                <th>File</th>
              </tr>
            </thead>
            <tbody>
              {defs.data.workflows.map((w) => (
                <tr key={w.name}>
                  <td className="nowrap">
                    <Link to={`/workflows/${encodeURIComponent(w.name)}`}>
                      <strong>{w.name}</strong>
                    </Link>
                  </td>
                  <td className="num small">{w.steps}</td>
                  <td className="mono small">{w.file || <span className="dim">—</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}

      <h2>Runs</h2>
      <div className="filters">
        <label>
          Status
          <select value={status} onChange={(e) => setStatus(e.target.value)}>
            <option value="">all</option>
            <option value="running">running</option>
            <option value="suspended">suspended</option>
            <option value="done">done</option>
            <option value="failed">failed</option>
          </select>
        </label>
      </div>

      {runs.error ? <ErrorBox error={runs.error} what="GET /api/workflow-runs" /> : null}
      {runs.data && runs.data.length === 0 ? <Empty>No workflow runs match.</Empty> : null}
      {runs.data && runs.data.length > 0 ? (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Started</th>
                <th>Workflow</th>
                <th>Status</th>
                <th>Waiting for</th>
                <th>Updated</th>
              </tr>
            </thead>
            <tbody>
              {runs.data.map((r) => (
                <tr key={r.id}>
                  <td className="nowrap small">
                    <Link to={`/workflow-runs/${encodeURIComponent(r.id)}`}>{relTime(r.started_at)}</Link>
                  </td>
                  <td className="nowrap">
                    <Link to={`/workflows/${encodeURIComponent(r.workflow)}`}>{r.workflow}</Link>
                  </td>
                  <td>
                    <StatusBadge status={r.status} />
                  </td>
                  <td className="small">
                    {r.waiting_step ? <Badge kind="warn">{r.waiting_step}</Badge> : <span className="dim">—</span>}
                  </td>
                  <td className="small nowrap">{relTime(r.updated_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </>
  );
}
