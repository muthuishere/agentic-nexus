import { useState } from "react";

import type { CostGroup } from "@agentic-nexus/client";

import { Badge, Bar, Empty, ErrorBox, PageHead, Spinner, Stat, StatusBadge } from "../components/ui";
import { num, relTime, shortTime, usd } from "../lib/format";
import { useAsync, usePoll } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { useFeature } from "../App";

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
 *
 * PER-NODE SPEND is a JOIN, not a field: `/fleet` reports liveness, agents and run
 * receipts, while the money lives in the ledger. `GET /api/cost/by/node` groups it
 * by the same node name the hub uses, so the two are matched on that key here. Two
 * consequences the page states rather than hides:
 *
 *   - a ledger group whose node matches NO enrolled node is still shown, under
 *     "unattributed": it is real spend, and dropping it would make the fleet total
 *     quietly smaller than the ledger's;
 *   - an empty node label is this hub's own spend, not a missing value.
 */
export function FleetPage(): JSX.Element {
  const [selected, setSelected] = useState<string | undefined>(undefined);
  const costOn = useFeature("cost");
  const fleet = useAsync((signal) => nexus.fleet.get({ signal }), []);
  usePoll(fleet.reload, 10_000);

  const node = useAsync(
    (signal) => (selected ? nexus.fleet.node(selected, { signal }) : Promise.resolve(undefined)),
    [selected],
  );
  const byNode = useAsync(
    (signal) => (costOn ? nexus.cost.by("node", {}, { signal }) : Promise.resolve(undefined)),
    [costOn],
  );

  const nodes = fleet.data?.nodes ?? [];
  const liveCount = nodes.filter((n) => n.live).length;
  const spend = new Map<string, CostGroup>();
  for (const g of byNode.data?.groups ?? []) spend.set(g.key, g);
  const fleetSpend = nodes.reduce((a, n) => a + (spend.get(n.name)?.cost_usd ?? 0), 0);
  // Ledger groups with no matching enrolled node: real money that belongs to
  // nobody in the fleet list (this hub itself, or a node since removed).
  const unattributed = (byNode.data?.groups ?? []).filter((g) => !nodes.some((n) => n.name === g.key));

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
        actions={
          <button
            onClick={() => {
              fleet.reload();
              byNode.reload();
            }}
          >
            Refresh
          </button>
        }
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
            <Stat
              label="Fleet spend (all time)"
              value={costOn ? usd(fleetSpend) : "—"}
              hint={
                costOn
                  ? `${num(byNode.data?.total.calls ?? 0)} metered calls in the ledger`
                  : "cost ledger not readable here"
              }
            />
          </div>

          {byNode.error ? <ErrorBox error={byNode.error} what="GET /api/cost/by/node" /> : null}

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
                    <th className="num">Spend</th>
                    <th className="num">Tokens</th>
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
                      <td className="num small nowrap">
                        {!costOn ? (
                          <span className="dim">—</span>
                        ) : spend.has(n.name) ? (
                          usd(spend.get(n.name)!.cost_usd)
                        ) : (
                          <span className="dim" title="No ledger rows carry this node's name.">
                            no rows
                          </span>
                        )}
                      </td>
                      <td className="num small nowrap">
                        {spend.has(n.name) ? num(spend.get(n.name)!.total_tokens) : <span className="dim">—</span>}
                      </td>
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

          {costOn && unattributed.length > 0 ? (
            <div className="notice info">
              <h4>Ledger spend not attributed to an enrolled node</h4>
              <p className="small">
                These groups carry a node name that matches no node in the list above — this hub&apos;s own calls (the
                empty label) or a node that has since been removed. They are shown because the money is real; silently
                dropping them would make the fleet total smaller than the ledger&apos;s.
              </p>
              {unattributed.map((g) => (
                <Bar
                  key={g.key || "(this hub)"}
                  label={<span className="mono">{g.key || "(this hub)"}</span>}
                  value={g.cost_usd}
                  max={unattributed.reduce((m, x) => Math.max(m, x.cost_usd), 0)}
                  display={`${usd(g.cost_usd)} · ${num(g.total_tokens)} tok`}
                />
              ))}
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
                  <NodeSpend group={spend.get(selected)} enabled={costOn} node={selected} />
                </div>
              ) : null}
            </>
          ) : null}
        </>
      ) : null}
    </>
  );
}

/**
 * NodeSpend renders one node's ledger slice.
 *
 * "No ledger rows" and "$0.00" are deliberately different messages: the first
 * means nothing was ever metered under this node's name (a node that has not run
 * anything, or one whose calls are not labelled), and the second means calls were
 * metered and priced at zero. Collapsing them into "$0.00" would make an
 * unlabelled node look free.
 */
function NodeSpend({ group, enabled, node }: { group: CostGroup | undefined; enabled: boolean; node: string }): JSX.Element {
  if (!enabled) {
    return (
      <p className="dim small">
        The cost ledger is not readable on this server (<code>features.cost: false</code>), so per-node spend is
        unavailable.
      </p>
    );
  }
  if (!group) {
    return (
      <p className="dim small">
        No ledger rows carry the node name <code className="mono">{node}</code>. That is different from spending nothing:
        it means no metered call was attributed to this node at all. Check that the node&apos;s gateway calls go through
        this hub.
      </p>
    );
  }
  return (
    <div className="grid">
      <Stat label="Spend" value={usd(group.cost_usd)} hint={`${num(group.calls)} metered calls`} />
      <Stat
        label="Tokens"
        value={num(group.total_tokens)}
        hint={`${num(group.prompt_tokens)} in · ${num(group.completion_tokens)} out`}
      />
    </div>
  );
}
