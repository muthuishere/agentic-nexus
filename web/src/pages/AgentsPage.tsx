import type { AgentSummary } from "@agentic-nexus/client";

import { Badge, Empty, ErrorBox, PageHead, Spinner } from "../components/ui";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link } from "../lib/router";

/**
 * Agents list — `GET /api/agents`.
 *
 * The route returns exactly one summary per discovered folder
 * (name/does/model/provider/grounding), which is all this table shows. Anything
 * richer lives on the detail page, which has its own route.
 */
export function AgentsPage(): JSX.Element {
  const { data, error, loading, reload } = useAsync((signal) => nexus.agents.list({ signal }), []);

  return (
    <>
      <PageHead
        title="Agents"
        sub={
          <>
            Every folder the server discovered. Folders are the source of truth — edit one on disk and it hot-reloads
            here.
          </>
        }
        actions={
          <>
            <button onClick={reload}>Refresh</button>
            <Link to="/agents/new" className="btn">
              New agent…
            </Link>
          </>
        }
      />

      {error ? <ErrorBox error={error} what="GET /api/agents" /> : null}
      {loading && !data ? <Spinner /> : null}

      {data && data.length === 0 ? (
        <Empty>
          No agents discovered. An agent is a folder with an <code>agent.yaml</code> in the project&apos;s agents
          directory.
        </Empty>
      ) : null}

      {data && data.length > 0 ? (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>Does</th>
                <th>Model</th>
                <th>Grounding</th>
                <th>Owner</th>
              </tr>
            </thead>
            <tbody>
              {data.map((a) => (
                <tr key={a.name}>
                  <td className="nowrap">
                    <Link to={`/agents/${encodeURIComponent(a.name)}`}>
                      <strong>{a.name}</strong>
                    </Link>
                  </td>
                  <td>{a.does || <span className="dim">—</span>}</td>
                  <td className="nowrap mono small">
                    {a.model ? (
                      <>
                        {a.provider ? <span className="dim">{a.provider}/</span> : null}
                        {a.model}
                      </>
                    ) : (
                      <span className="dim">platform default</span>
                    )}
                  </td>
                  <td className="nowrap">
                    {(a.grounding ?? []).length === 0 ? (
                      <span className="dim small">none declared</span>
                    ) : (
                      <span className="row" style={{ gap: 4 }}>
                        {a.grounding!.map((g) => (
                          <Badge key={g} kind="info">
                            {g}
                          </Badge>
                        ))}
                      </span>
                    )}
                  </td>
                  <td className="nowrap">
                    <OwnerBadge agent={a} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </>
  );
}

/**
 * OwnerBadge reports who owns a folder, from the server's `editable` flag.
 *
 * It reads `editable` rather than re-deriving it from `managed`: an absent
 * `managed:` key is editable today, and a UI that reimplements that default is a
 * UI that will one day offer an edit button the server answers with a 409.
 */
function OwnerBadge({ agent }: { agent: AgentSummary }): JSX.Element {
  if (!agent.editable) {
    return (
      <Badge kind="neutral" title="managed: code — the repository owns this folder. Read-only over the API; edit it in git.">
        code-managed
      </Badge>
    );
  }
  if (agent.managed === "ui") {
    return (
      <Badge kind="info" title="managed: ui — this folder declares that the dashboard owns it.">
        ui
      </Badge>
    );
  }
  return (
    <span className="dim small" title="No managed: key. Editable over the API by default.">
      editable
    </span>
  );
}
