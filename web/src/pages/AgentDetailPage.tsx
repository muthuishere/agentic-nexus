import { isEditable } from "@agentic-nexus/client";

import { ChatPanel } from "../components/ChatPanel";
import { Badge, ErrorBox, PageHead, Spinner, StatusBadge, VerdictBadge } from "../components/ui";
import { relTime, truncate } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link } from "../lib/router";
import { useFeature } from "../App";

/**
 * Agent detail — `GET /api/agents/{name}` (manifest view) plus
 * `GET /api/runs?agent={name}` (its recent runs) and a chat panel over
 * `POST /api/agents/{name}/runs`.
 */
export function AgentDetailPage({ name }: { name: string }): JSX.Element {
  const agent = useAsync((signal) => nexus.agents.get(name, { signal }), [name]);
  const runsOn = useFeature("runs");
  const writeOn = useFeature("agent_write");
  // Gated on the SERVER's flag, never on a local reading of `managed`.
  const editable = isEditable(agent.data?.agent);
  const runs = useAsync(
    (signal) => (runsOn ? nexus.runs.list({ agent: name }, { signal }) : Promise.resolve([])),
    [name, runsOn],
  );

  return (
    <>
      <PageHead
        title={name}
        sub={agent.data?.agent.does}
        actions={
          <>
            <Link to="/agents" className="btn">
              ← All agents
            </Link>
            {writeOn && editable ? (
              <Link to={`/agents/${encodeURIComponent(name)}/edit`} className="btn">
                Edit folder…
              </Link>
            ) : null}
            <button onClick={agent.reload}>Refresh</button>
          </>
        }
      />

      {agent.error ? <ErrorBox error={agent.error} what={`GET /api/agents/${name}`} /> : null}
      {agent.loading && !agent.data ? <Spinner /> : null}

      {agent.data ? (
        <div className="stack">
          <div className="card">
            <dl className="kv">
              <dt>Folder</dt>
              <dd className="mono small">{agent.data.dir}</dd>
              <dt>Model</dt>
              <dd className="mono small">
                {agent.data.agent.model ? (
                  <>
                    {agent.data.agent.provider ? <span className="dim">{agent.data.agent.provider}/</span> : null}
                    {agent.data.agent.model}
                  </>
                ) : (
                  <span className="dim">platform default</span>
                )}
              </dd>
              <dt>Grounding</dt>
              <dd>
                {(agent.data.agent.grounding ?? []).length > 0 ? (
                  agent.data.agent.grounding!.join(", ")
                ) : (
                  <span className="dim">none declared</span>
                )}
              </dd>
              <dt>Owner</dt>
              <dd>
                {editable ? (
                  <>
                    <Badge kind={agent.data.agent.managed === "ui" ? "info" : "neutral"}>
                      {agent.data.agent.managed || "editable"}
                    </Badge>{" "}
                    <span className="small dim">this folder may be rewritten through the API</span>
                  </>
                ) : (
                  <>
                    <Badge kind="neutral">code-managed</Badge>{" "}
                    <span className="small dim">
                      the repository owns it: read-only over the API, edited in git
                    </span>
                  </>
                )}
              </dd>
              <dt>Verifier</dt>
              <dd>
                <Badge kind={agent.data.verify === "off" || agent.data.verify === "" ? "neutral" : "info"}>
                  {agent.data.verify || "unset"}
                </Badge>{" "}
                <span className="small dim">
                  {agent.data.verify === "refuse"
                    ? "an answer with no relevant evidence is replaced by the pinned refusal"
                    : agent.data.verify === "annotate"
                      ? "unsupported claims are flagged inline; the answer is kept"
                      : "no grounding check runs"}
                </span>
              </dd>
              <dt>Soul files</dt>
              <dd className="mono small">
                {(agent.data.soul_files ?? []).length > 0 ? (
                  agent.data.soul_files!.join(", ")
                ) : (
                  <span className="dim">none</span>
                )}
              </dd>
              <dt>Manifest cron</dt>
              <dd>
                {(agent.data.schedule ?? []).length > 0 ? (
                  <ul style={{ margin: 0, paddingLeft: 18 }}>
                    {agent.data.schedule!.map((s, i) => (
                      <li key={i} className="small">
                        <code>{s.cron}</code> — {truncate(s.prompt, 70)}
                      </li>
                    ))}
                  </ul>
                ) : (
                  <span className="dim">none</span>
                )}
              </dd>
            </dl>
          </div>

          <h2>Chat</h2>
          <div className="card">
            <ChatPanel agent={name} />
          </div>

          <h2>Recent runs</h2>
          {runs.error ? <ErrorBox error={runs.error} what="GET /api/runs" /> : null}
          {runs.data && runs.data.length === 0 ? (
            <p className="dim small">No runs recorded for this agent yet.</p>
          ) : null}
          {runs.data && runs.data.length > 0 ? (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>Started</th>
                    <th>Status</th>
                    <th>Verdict</th>
                    <th>Prompt</th>
                    <th className="num">Tokens</th>
                  </tr>
                </thead>
                <tbody>
                  {runs.data.slice(0, 15).map((r) => (
                    <tr key={r.id}>
                      <td className="nowrap small">
                        <Link to={`/runs/${encodeURIComponent(r.id)}`}>{relTime(r.started_at)}</Link>
                      </td>
                      <td>
                        <StatusBadge status={r.status} />
                      </td>
                      <td>
                        <VerdictBadge verdict={r.verdict} />
                      </td>
                      <td className="small">{truncate(r.prompt, 70)}</td>
                      <td className="num small">{r.tokens || "—"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}

          <h2>Editing</h2>
          {!writeOn ? (
            <p className="small dim">
              This server has no managed agents tree (<code>features.agent_write: false</code>), so the folder cannot be
              written over the API here. Whatever lands in <code className="mono">{agent.data.dir}</code> still hot
              reloads into this page.
            </p>
          ) : editable ? (
            <p className="small dim">
              <Link to={`/agents/${encodeURIComponent(name)}/edit`}>Edit the folder</Link> — a save writes{" "}
              <code className="mono">{agent.data.dir}/agent.yaml</code>, commits it when the tree is a git repo, and
              rescans so the change is live. The folder remains the single source of truth: editing it on disk shows up
              here just the same.
            </p>
          ) : (
            <p className="small dim">
              No edit controls: this folder declares <code>managed: {agent.data.agent.managed}</code>, so the repository
              owns it. Change it in git at <code className="mono">{agent.data.dir}</code>.
            </p>
          )}
        </div>
      ) : null}
    </>
  );
}
