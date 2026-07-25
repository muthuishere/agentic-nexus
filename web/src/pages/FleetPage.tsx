import { useState } from "react";

import { ApiGap, Badge, Empty, ErrorBox, PageHead, Spinner, Stat, StatusBadge } from "../components/ui";
import { num, relTime, shortTime } from "../lib/format";
import { useAsync, usePoll } from "../lib/hooks";
import { nexus } from "../lib/nexus";

/**
 * Fleet — `GET /fleet` and `GET /fleet/nodes/{node}`, mounted only in hub mode.
 *
 * This page is reachable only when `/api/capabilities` reports
 * `features.fleet: true`; the nav does not offer the link otherwise, so a
 * node-mode dashboard never presents a route the server has not mounted.
 *
 * Note the URL: the hub owns `/fleet` at the ROOT, not under `/api`. That is also
 * why the dashboard's own pages live under `/ui/…` — a client-side route called
 * `/fleet` would be swallowed by the hub.
 */
export function FleetPage(): JSX.Element {
  const [selected, setSelected] = useState<string | undefined>(undefined);
  const fleet = useAsync((signal) => nexus.fleet.get({ signal }), []);
  usePoll(fleet.reload, 10_000);

  const node = useAsync(
    (signal) => (selected ? nexus.fleet.node(selected, { signal }) : Promise.resolve(undefined)),
    [selected],
  );

  const nodes = fleet.data?.nodes ?? [];
  const liveCount = nodes.filter((n) => n.live).length;

  return (
    <>
      <PageHead
        title="Fleet"
        sub={
          fleet.data ? (
            <>
              As of {shortTime(fleet.data.generated_at)} · a node counts as live if it reported within{" "}
              {fleet.data.liveness_window_seconds}s
            </>
          ) : undefined
        }
        actions={<button onClick={fleet.reload}>Refresh</button>}
      />

      {fleet.error ? <ErrorBox error={fleet.error} what="GET /fleet" /> : null}
      {fleet.loading && !fleet.data ? <Spinner /> : null}

      {fleet.data ? (
        <>
          <div className="grid">
            <Stat label="Nodes" value={num(nodes.length)} />
            <Stat label="Live" value={num(liveCount)} hint={`${nodes.length - liveCount} stale`} />
            <Stat label="Agents across the fleet" value={num(nodes.reduce((a, n) => a + n.agents.length, 0))} />
            <Stat label="Recent runs reported" value={num(nodes.reduce((a, n) => a + n.recent_runs.length, 0))} />
          </div>

          {nodes.length === 0 ? <Empty>No nodes have enrolled with this hub yet.</Empty> : null}

          {nodes.length > 0 ? (
            <div className="table-wrap" style={{ marginTop: 12 }}>
              <table>
                <thead>
                  <tr>
                    <th>Node</th>
                    <th>Liveness</th>
                    <th>Last seen</th>
                    <th>Enrolled</th>
                    <th className="num">Agents</th>
                    <th className="num">Recent runs</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {nodes.map((n) => (
                    <tr key={n.name}>
                      <td className="nowrap">
                        <strong>{n.name}</strong>
                      </td>
                      <td>
                        <Badge kind={n.live ? "ok" : "bad"}>
                          <span className="dot" />
                          {n.live ? "live" : "stale"}
                        </Badge>
                      </td>
                      <td className="small nowrap" title={n.last_seen}>
                        {relTime(n.last_seen)}
                      </td>
                      <td className="small nowrap">{relTime(n.enrolled_at)}</td>
                      <td className="num small">{n.agents.length}</td>
                      <td className="num small">{n.recent_runs.length}</td>
                      <td>
                        <button onClick={() => setSelected(n.name === selected ? undefined : n.name)}>
                          {n.name === selected ? "Hide" : "Inspect"}
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}

          {selected ? (
            <>
              <h2>{selected}</h2>
              {node.error ? <ErrorBox error={node.error} what={`GET /fleet/nodes/${selected}`} /> : null}
              {node.loading && !node.data ? <Spinner /> : null}
              {node.data ? (
                <div className="stack">
                  <h3>Agents on this node</h3>
                  {node.data.agents.length === 0 ? (
                    <p className="dim small">None reported.</p>
                  ) : (
                    <div className="table-wrap">
                      <table>
                        <thead>
                          <tr>
                            <th>Name</th>
                            <th>Kind</th>
                            <th>URL</th>
                            <th>Labels</th>
                          </tr>
                        </thead>
                        <tbody>
                          {node.data.agents.map((a) => (
                            <tr key={a.name}>
                              <td className="nowrap">{a.name}</td>
                              <td className="small">{a.kind}</td>
                              <td className="mono small">{a.url || <span className="dim">—</span>}</td>
                              <td className="small">
                                {Object.entries(a.labels ?? {})
                                  .map(([k, v]) => `${k}=${v}`)
                                  .join(", ") || <span className="dim">—</span>}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}

                  <h3>Recent runs on this node</h3>
                  {node.data.recent_runs.length === 0 ? (
                    <p className="dim small">None reported.</p>
                  ) : (
                    <div className="table-wrap">
                      <table>
                        <thead>
                          <tr>
                            <th>Started</th>
                            <th>Agent</th>
                            <th>Workflow</th>
                            <th>Status</th>
                            <th>Ended</th>
                          </tr>
                        </thead>
                        <tbody>
                          {node.data.recent_runs.map((r, i) => (
                            <tr key={i}>
                              <td className="small nowrap">{relTime(r.started)}</td>
                              <td className="nowrap">{r.agent}</td>
                              <td className="small">{r.workflow || <span className="dim">—</span>}</td>
                              <td>
                                <StatusBadge status={r.status} />
                              </td>
                              <td className="small nowrap">{r.ended ? relTime(r.ended) : <span className="dim">—</span>}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}

                  <h3>Spend on this node</h3>
                  <ApiGap needs="per-node cost from the ledger">
                    The ledger stores a <code>node</code> column on every metered call, and{" "}
                    <code>CostByDimension(&quot;node&quot;)</code> already answers this question in Go — but no HTTP route
                    exposes it, and the fleet response carries liveness, agents and run receipts only. So per-node spend
                    is not shown. A run receipt is opaque JSON by design, so it is not a substitute.
                  </ApiGap>
                </div>
              ) : null}
            </>
          ) : null}
        </>
      ) : null}
    </>
  );
}
