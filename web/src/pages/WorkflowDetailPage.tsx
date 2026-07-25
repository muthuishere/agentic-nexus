import { useCallback, useState } from "react";

import { NexusError } from "@agentic-nexus/client";

import { ErrorBox, PageHead, Spinner, StatusBadge } from "../components/ui";
import { prettyJSON, relTime } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link, useRouter } from "../lib/router";

/**
 * Workflow definition — `GET /api/workflows/{name}` (summary + the compiled
 * graph) and `POST /api/workflows/{name}/runs` to start one.
 *
 * The graph is rendered as its step list where the shape is recognisable and as
 * JSON where it is not: the Go type is a compiled union and duplicating its schema
 * in TypeScript would guarantee a renderer that silently drops a new step kind.
 */
export function WorkflowDetailPage({ name }: { name: string }): JSX.Element {
  const { navigate } = useRouter();
  const def = useAsync((signal) => nexus.workflows.get(name, { signal }), [name]);
  const runs = useAsync((signal) => nexus.workflowRuns.list({ workflow: name }, { signal }), [name]);

  const [input, setInput] = useState("{}");
  const [starting, setStarting] = useState(false);
  const [error, setError] = useState<NexusError | string | undefined>(undefined);

  const start = useCallback(async () => {
    let parsed: Record<string, unknown>;
    try {
      parsed = input.trim() === "" ? {} : (JSON.parse(input) as Record<string, unknown>);
    } catch {
      setError("Input must be a JSON object.");
      return;
    }
    setError(undefined);
    setStarting(true);
    try {
      // Starting a workflow run returns the same resumable SSE stream an agent run
      // does. The page does not narrate it here; it hands over to the run view,
      // which is the surface that shows per-step state.
      const result = await nexus.workflows.run(name, parsed, { maxRetries: 0 });
      if (result.runId) navigate(`/workflow-runs/${encodeURIComponent(result.runId)}`);
      else runs.reload();
    } catch (err) {
      if (err instanceof NexusError) setError(err);
      else setError(String(err));
    } finally {
      setStarting(false);
    }
  }, [input, name, navigate, runs]);

  const graph = def.data?.graph;
  const flow = (graph?.Flow ?? graph?.flow ?? []) as Record<string, unknown>[];

  return (
    <>
      <PageHead
        title={name}
        sub={def.data ? `${def.data.workflow.steps} step${def.data.workflow.steps === 1 ? "" : "s"}` : undefined}
        actions={
          <>
            <Link to="/workflows" className="btn">
              ← All workflows
            </Link>
            <button onClick={def.reload}>Refresh</button>
          </>
        }
      />

      {def.error ? <ErrorBox error={def.error} what={`GET /api/workflows/${name}`} /> : null}
      {def.loading && !def.data ? <Spinner /> : null}

      {def.data ? (
        <div className="stack">
          {def.data.workflow.file ? (
            <p className="small dim">
              Defined in <code className="mono">{def.data.workflow.file}</code>
            </p>
          ) : null}

          <h2>Start a run</h2>
          <div className="card stack">
            <label>
              Input (JSON object)
              <textarea rows={4} value={input} onChange={(e) => setInput(e.target.value)} spellCheck={false} />
            </label>
            {error ? (
              typeof error === "string" ? (
                <p className="small" style={{ color: "var(--bad)" }}>
                  {error}
                </p>
              ) : (
                <ErrorBox error={error} what={`POST /api/workflows/${name}/runs`} />
              )
            ) : null}
            <div className="row">
              <button className="primary" disabled={starting} onClick={() => void start()}>
                {starting ? "Starting…" : "Start run"}
              </button>
              <span className="small dim">The run is durable: it outlives this page.</span>
            </div>
          </div>

          <h2>Steps</h2>
          {flow.length > 0 ? (
            <div className="steps">
              {flow.map((s, i) => (
                <div className="step" key={i}>
                  <span className="idx">{i + 1}</span>
                  <span className="mono small">{stepLabel(s)}</span>
                  <span className="small dim">{stepKind(s)}</span>
                  <span />
                </div>
              ))}
            </div>
          ) : (
            <p className="dim small">The graph has no recognisable step list; the raw definition is below.</p>
          )}

          <details>
            <summary className="small dim">Compiled graph (raw)</summary>
            <pre style={{ marginTop: 6 }}>{JSON.stringify(graph, null, 2)}</pre>
          </details>

          <h2>Runs of this workflow</h2>
          {runs.error ? <ErrorBox error={runs.error} what="GET /api/workflow-runs" /> : null}
          {runs.data && runs.data.length === 0 ? <p className="dim small">No runs yet.</p> : null}
          {runs.data && runs.data.length > 0 ? (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>Started</th>
                    <th>Status</th>
                    <th>Waiting for</th>
                    <th>Error</th>
                  </tr>
                </thead>
                <tbody>
                  {runs.data.map((r) => (
                    <tr key={r.id}>
                      <td className="nowrap small">
                        <Link to={`/workflow-runs/${encodeURIComponent(r.id)}`}>{relTime(r.started_at)}</Link>
                      </td>
                      <td>
                        <StatusBadge status={r.status} />
                      </td>
                      <td className="small">{r.waiting_step || <span className="dim">—</span>}</td>
                      <td className="small">{r.error ? prettyJSON(r.error).slice(0, 120) : ""}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </div>
      ) : null}
    </>
  );
}

/** stepLabel picks whichever identifier the compiled step carries. */
function stepLabel(step: Record<string, unknown>): string {
  for (const key of ["ID", "id", "Id", "Name", "name", "Step", "step"]) {
    const v = step[key];
    if (typeof v === "string" && v) return v;
  }
  return "(unnamed step)";
}

function stepKind(step: Record<string, unknown>): string {
  for (const key of ["Kind", "kind", "Type", "type"]) {
    const v = step[key];
    if (typeof v === "string" && v) return v;
  }
  // A wait step is the one kind worth naming even when the field is absent, since
  // it is what makes a run suspend.
  for (const key of ["Wait", "wait", "Event", "event"]) {
    if (step[key]) return "wait";
  }
  return "";
}
