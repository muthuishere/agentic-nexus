import { useMemo } from "react";

import type { MetricSeries, Run } from "@agentic-nexus/client";

import { ApiGap, Bar, ErrorBox, PageHead, Spinner, Stat, VerdictBadge } from "../components/ui";
import { duration, num, percent, runLatencyMs } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { useFeature } from "../App";

/**
 * The ops view.
 *
 * WHAT IT READS, AND WHY THOSE TWO ROUTES:
 *
 *  - `GET /api/runs` — per-run agent, status, verdict, tokens, turns and
 *    timestamps. Everything derived from it (tokens by agent, verdict trend,
 *    latency, failure rate) is a sum over rows a caller can fetch and re-add
 *    themselves, so the figures reconcile with their source by construction.
 *  - `GET /metrics` — the Prometheus exposition, which is the only route that
 *    exposes token counts broken down by MODEL (`nexus_llm_tokens_total{agent,
 *    model,type}`) and run counts by NODE and TOKEN ID
 *    (`nexus_runs_total{agent,tenant,token_id,node}`).
 *
 * WHAT IT CANNOT SHOW, AND WHY IT SAYS SO INSTEAD OF ESTIMATING:
 *
 * The M1 cost ledger (`store.CostEntry` — cost in USD, latency and cache-hit per
 * LLM call, grouped by tenant/token/agent/model/node) has NO HTTP route. There is
 * no `/api/cost`. So money — spend per agent, spend per model, budget burn — is
 * not renderable, and this page reports that as an API gap rather than inventing
 * a dashboard-only endpoint (which the M2 proposal forbids) or multiplying tokens
 * by a hard-coded price (which would be a fabricated number in an ops view).
 */
export function OpsPage(): JSX.Element {
  const runsOn = useFeature("runs");
  const metricsOn = useFeature("metrics");

  const runs = useAsync(
    (signal) => (runsOn ? nexus.runs.list({}, { signal }) : Promise.resolve([] as Run[])),
    [runsOn],
  );
  const metrics = useAsync(
    (signal) => (metricsOn ? nexus.metrics.series({ signal }) : Promise.resolve([] as MetricSeries[])),
    [metricsOn],
  );

  const agg = useMemo(() => aggregate(runs.data ?? []), [runs.data]);
  const m = useMemo(() => fromMetrics(metrics.data ?? []), [metrics.data]);

  return (
    <>
      <PageHead
        title="Ops"
        sub="Everything here is summed from the runs API and the metrics page. No number on this page is estimated."
        actions={
          <button
            onClick={() => {
              runs.reload();
              metrics.reload();
            }}
          >
            Refresh
          </button>
        }
      />

      {runs.error ? <ErrorBox error={runs.error} what="GET /api/runs" /> : null}
      {metrics.error ? <ErrorBox error={metrics.error} what="GET /metrics" /> : null}
      {runs.loading && !runs.data ? <Spinner /> : null}

      <div className="grid">
        <Stat label="Runs (latest page)" value={num(agg.total)} hint={`${agg.agents.length} agent(s)`} />
        <Stat
          label="Failed"
          value={num(agg.failed)}
          hint={agg.total > 0 ? `${percent(agg.failed, agg.total)} of runs` : undefined}
        />
        <Stat label="Tokens" value={num(agg.tokens)} hint="sum of run.tokens" />
        <Stat
          label="Median latency"
          value={agg.p50 === undefined ? "—" : duration(agg.p50)}
          hint={agg.p95 === undefined ? undefined : `p95 ${duration(agg.p95)}`}
        />
      </div>

      <h2>Spend</h2>
      <ApiGap needs="the cost ledger (cost in USD per call, by tenant / token / agent / model / node)">
        The ledger is written and queryable in Go (<code>store.CostEntry</code>, <code>CostByDimension</code>), but no
        HTTP route returns it — there is no <code>/api/cost</code>. Cost per agent, cost per model and budget burn
        therefore cannot be rendered. Deriving them from token counts and a price table baked into the UI was rejected
        deliberately: an ops view that invents money is worse than one that admits it cannot see it.
      </ApiGap>

      <h2>Verdict mix</h2>
      {agg.total === 0 ? (
        <p className="dim small">No runs to summarise.</p>
      ) : (
        <div className="card">
          {agg.verdicts.map((v) => (
            <Bar
              key={v.key || "none"}
              label={<VerdictBadge verdict={v.key} />}
              value={v.count}
              max={agg.total}
              display={`${v.count} · ${percent(v.count, agg.total)}`}
              kind={v.key === "supported" ? "ok" : v.key === "off" || v.key === "" ? undefined : "warn"}
            />
          ))}
          <p className="small dim" style={{ marginBottom: 0 }}>
            &ldquo;unsupported&rdquo; counts answers that were not verbatim in a retrieved passage. A rising share is a
            signal to look at grounding coverage or at how the agent is asked to answer — it is not a hallucination count.
          </p>
        </div>
      )}

      <h2>Verdict trend</h2>
      {agg.trend.length < 2 ? (
        <p className="dim small">
          Not enough runs to show a trend. The runs API returns at most 100 rows with no time-range filter, so this trend
          is over the latest page of runs, not over a chosen window.
        </p>
      ) : (
        <div className="card">
          <TrendBars trend={agg.trend} />
          <p className="small dim" style={{ marginBottom: 0 }}>
            Oldest to newest, in {agg.trend.length} buckets over the latest page of runs. A time-bucketed trend needs a
            time-range filter on <code>/api/runs</code>, which the route does not have.
          </p>
        </div>
      )}

      <h2>By agent</h2>
      {agg.agents.length === 0 ? (
        <p className="dim small">No runs.</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Agent</th>
                <th className="num">Runs</th>
                <th className="num">Failed</th>
                <th className="num">Tokens</th>
                <th className="num">Median latency</th>
                <th className="num">Supported</th>
              </tr>
            </thead>
            <tbody>
              {agg.agents.map((a) => (
                <tr key={a.name}>
                  <td className="nowrap">{a.name}</td>
                  <td className="num small">{num(a.runs)}</td>
                  <td className="num small">{a.failed || "—"}</td>
                  <td className="num small">{num(a.tokens)}</td>
                  <td className="num small nowrap">{a.p50 === undefined ? "—" : duration(a.p50)}</td>
                  <td className="num small">{a.verdicts.supported ? percent(a.verdicts.supported, a.runs) : "—"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <h2>Tokens by model</h2>
      {!metricsOn ? (
        <p className="dim small">
          <code>/metrics</code> is not mounted on this server, so the model breakdown is unavailable.
        </p>
      ) : m.byModel.length === 0 ? (
        <p className="dim small">
          No <code>nexus_llm_tokens_total</code> series yet. The counters are in-process and reset when the binary
          restarts.
        </p>
      ) : (
        <div className="card">
          {m.byModel.map((row) => (
            <Bar
              key={row.key}
              label={<span className="mono">{row.key}</span>}
              value={row.value}
              max={m.byModel[0]!.value}
              display={num(row.value)}
              title={`${num(row.value)} tokens attributed to ${row.key}`}
            />
          ))}
        </div>
      )}

      <h2>Runs by node and by token</h2>
      {!metricsOn ? (
        <p className="dim small">Unavailable without /metrics.</p>
      ) : (
        <div className="grid">
          <div className="card">
            <h3 style={{ marginTop: 0 }}>Node</h3>
            {m.byNode.length === 0 ? (
              <p className="dim small">
                No node labels recorded. A single-node server leaves this label empty, which is correct, not missing.
              </p>
            ) : (
              m.byNode.map((r) => (
                <Bar key={r.key} label={<span className="mono">{r.key || "(this node)"}</span>} value={r.value} max={m.byNode[0]!.value} display={num(r.value)} />
              ))
            )}
          </div>
          <div className="card">
            <h3 style={{ marginTop: 0 }}>Token id</h3>
            {m.byToken.length === 0 ? (
              <p className="dim small">
                No token labels recorded (dev mode has no identity). These are token IDENTIFIERS, never token values.
              </p>
            ) : (
              m.byToken.map((r) => (
                <Bar key={r.key} label={<span className="mono">{r.key || "(none)"}</span>} value={r.value} max={m.byToken[0]!.value} display={num(r.value)} />
              ))
            )}
          </div>
        </div>
      )}

      <h2>Budget burn</h2>
      <ApiGap needs="the gateway's budget state (cap, spent, window)">
        The gateway enforces per-caller budgets and refuses over-budget calls with a terminal{" "}
        <code>budget_exceeded</code>, but it publishes no route reporting the cap or how much of it is spent. So burn
        cannot be shown as a percentage of anything. What IS visible: a denied call carries the reason, and the SDK
        surfaces it, so a denial is never a mystery — only the run-up to it is invisible.
      </ApiGap>
    </>
  );
}

// ---- aggregation over the runs API ----

interface AgentAgg {
  name: string;
  runs: number;
  failed: number;
  tokens: number;
  p50: number | undefined;
  verdicts: Record<string, number>;
}

interface TrendBucket {
  supported: number;
  flagged: number;
  other: number;
  total: number;
}

function aggregate(runs: Run[]): {
  total: number;
  failed: number;
  tokens: number;
  p50: number | undefined;
  p95: number | undefined;
  verdicts: { key: string; count: number }[];
  agents: AgentAgg[];
  trend: TrendBucket[];
} {
  const byAgent = new Map<string, { runs: Run[]; latencies: number[] }>();
  const verdicts = new Map<string, number>();
  const latencies: number[] = [];
  let failed = 0;
  let tokens = 0;

  for (const r of runs) {
    tokens += r.tokens ?? 0;
    if (r.status === "failed") failed++;
    verdicts.set(r.verdict ?? "", (verdicts.get(r.verdict ?? "") ?? 0) + 1);
    const ms = runLatencyMs(r.started_at, r.finished_at);
    if (ms !== undefined) latencies.push(ms);
    const slot = byAgent.get(r.agent) ?? { runs: [], latencies: [] };
    slot.runs.push(r);
    if (ms !== undefined) slot.latencies.push(ms);
    byAgent.set(r.agent, slot);
  }

  const agents: AgentAgg[] = [...byAgent.entries()]
    .map(([name, slot]) => {
      const v: Record<string, number> = {};
      for (const r of slot.runs) v[r.verdict ?? ""] = (v[r.verdict ?? ""] ?? 0) + 1;
      return {
        name,
        runs: slot.runs.length,
        failed: slot.runs.filter((r) => r.status === "failed").length,
        tokens: slot.runs.reduce((a, r) => a + (r.tokens ?? 0), 0),
        p50: quantile(slot.latencies, 0.5),
        verdicts: v,
      };
    })
    .sort((a, b) => b.runs - a.runs);

  // `runs` arrives newest-first; the trend reads oldest to newest.
  const ordered = [...runs].reverse();
  const buckets = Math.min(12, Math.max(0, Math.floor(ordered.length / 3)));
  const trend: TrendBucket[] = [];
  if (buckets >= 2) {
    const size = Math.ceil(ordered.length / buckets);
    for (let i = 0; i < ordered.length; i += size) {
      const slice = ordered.slice(i, i + size);
      trend.push({
        supported: slice.filter((r) => r.verdict === "supported").length,
        flagged: slice.filter((r) => r.verdict === "unsupported" || r.verdict === "no-evidence" || r.verdict === "refused").length,
        other: slice.filter((r) => r.verdict === "off" || !r.verdict).length,
        total: slice.length,
      });
    }
  }

  return {
    total: runs.length,
    failed,
    tokens,
    p50: quantile(latencies, 0.5),
    p95: quantile(latencies, 0.95),
    verdicts: [...verdicts.entries()].map(([key, count]) => ({ key, count })).sort((a, b) => b.count - a.count),
    agents,
    trend,
  };
}

function quantile(values: number[], q: number): number | undefined {
  if (values.length === 0) return undefined;
  const sorted = [...values].sort((a, b) => a - b);
  const idx = Math.min(sorted.length - 1, Math.floor(q * (sorted.length - 1)));
  return sorted[idx];
}

/** A stacked bar per bucket, drawn with plain divs — no chart library, no assets. */
function TrendBars({ trend }: { trend: TrendBucket[] }): JSX.Element {
  return (
    <div className="row" style={{ alignItems: "flex-end", gap: 4, height: 90 }}>
      {trend.map((b, i) => {
        const h = (n: number): string => `${b.total > 0 ? (n / b.total) * 74 : 0}px`;
        return (
          <div
            key={i}
            title={`${b.supported} supported · ${b.flagged} flagged · ${b.other} unchecked (of ${b.total})`}
            style={{ display: "flex", flexDirection: "column", justifyContent: "flex-end", flex: 1, minWidth: 8 }}
          >
            <div style={{ height: h(b.other), background: "var(--border)" }} />
            <div style={{ height: h(b.flagged), background: "var(--warn)" }} />
            <div style={{ height: h(b.supported), background: "var(--ok)" }} />
          </div>
        );
      })}
    </div>
  );
}

// ---- aggregation over /metrics ----

function fromMetrics(series: MetricSeries[]): {
  byModel: { key: string; value: number }[];
  byNode: { key: string; value: number }[];
  byToken: { key: string; value: number }[];
} {
  const sum = (name: string, label: string, filter?: (s: MetricSeries) => boolean): { key: string; value: number }[] => {
    const acc = new Map<string, number>();
    for (const s of series) {
      if (s.name !== name) continue;
      if (filter && !filter(s)) continue;
      const key = s.labels[label] ?? "";
      acc.set(key, (acc.get(key) ?? 0) + s.value);
    }
    return [...acc.entries()]
      .map(([key, value]) => ({ key, value }))
      .filter((r) => r.value > 0)
      .sort((a, b) => b.value - a.value);
  };

  return {
    // `type` is prompt | completion | total; summing all three would double-count
    // the same tokens, so only the directional pair is added.
    byModel: sum("nexus_llm_tokens_total", "model", (s) => s.labels.type !== "total"),
    byNode: sum("nexus_runs_total", "node"),
    byToken: sum("nexus_runs_total", "token_id"),
  };
}
