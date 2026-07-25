import { useMemo, useState } from "react";

import { formatBurn } from "@agentic-nexus/client";
import type { Budget, CostByResponse, CostDimension, CostEntry, CostTotal, MetricSeries, Run } from "@agentic-nexus/client";

import { ApiGap, Badge, Bar, ErrorBox, PageHead, Spinner, Stat, VerdictBadge } from "../components/ui";
import { duration, num, percent, relTime, runLatencyMs, usd } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { useFeature } from "../App";

/**
 * The ops view.
 *
 * WHAT IT READS:
 *
 *  - `GET /api/cost` — the authoritative money and token totals for the selected
 *    window, plus the ledger rows beneath them;
 *  - `GET /api/cost/by/{agent|model|token|node}` — the four breakdowns;
 *  - `GET /api/cost/budgets` — budget burn;
 *  - `GET /api/runs` — verdict trend, latency and failure rate (the ledger meters
 *    LLM calls, not run outcomes, so verdicts are a runs question);
 *  - `GET /metrics` — tool-call counts, which live nowhere else.
 *
 * THE ONE RULE THAT MATTERS ON THIS PAGE: **never compute money.** Every dollar
 * shown is a number the ledger returned. In particular the page renders the
 * server's `total` rather than re-summing `entries`, because `entries` is a page
 * of rows while `total` covers the whole filtered slice — adding up the visible
 * rows would under-report spend the moment the ledger outgrows one page, and it
 * would do it silently. A model with no price yields `cost_usd: 0` and the row is
 * still counted; that zero is an answer, not a gap to fill with an estimate.
 */

/** The windows the ops view offers, as offsets from now. */
const WINDOWS: { label: string; hours: number }[] = [
  { label: "1h", hours: 1 },
  { label: "24h", hours: 24 },
  { label: "7d", hours: 24 * 7 },
  { label: "30d", hours: 24 * 30 },
  { label: "all", hours: 0 },
];

const DIMENSIONS: { dim: CostDimension; label: string; hint: string }[] = [
  { dim: "agent", label: "Agent", hint: "where the money goes" },
  { dim: "model", label: "Model", hint: "what each model costs" },
  { dim: "token", label: "Token", hint: "which caller — token IDs, never values" },
  { dim: "node", label: "Node", hint: "which machine; empty on one node" },
];

export function OpsPage(): JSX.Element {
  const costOn = useFeature("cost");
  const runsOn = useFeature("runs");
  const metricsOn = useFeature("metrics");

  const [windowIdx, setWindowIdx] = useState(1);
  const win = WINDOWS[windowIdx]!;
  // `since` is recomputed only when the window changes, so the filter that
  // produced a number stays the filter that is displayed beside it.
  const since = useMemo(
    () => (win.hours === 0 ? undefined : new Date(Date.now() - win.hours * 3600_000).toISOString()),
    [win.hours],
  );

  const cost = useAsync(
    (signal) => (costOn ? nexus.cost.list({ since, limit: 200 }, { signal }) : Promise.resolve(undefined)),
    [costOn, since],
  );
  const byDim = useAsync(
    (signal) =>
      costOn
        ? Promise.all(DIMENSIONS.map((d) => nexus.cost.by(d.dim, { since }, { signal })))
        : Promise.resolve([] as CostByResponse[]),
    [costOn, since],
  );
  const budgets = useAsync(
    (signal) => (costOn ? nexus.cost.budgets({ signal }) : Promise.resolve([] as Budget[])),
    [costOn],
  );
  const runs = useAsync((signal) => (runsOn ? nexus.runs.list({}, { signal }) : Promise.resolve([] as Run[])), [runsOn]);
  const metrics = useAsync(
    (signal) => (metricsOn ? nexus.metrics.series({ signal }) : Promise.resolve([] as MetricSeries[])),
    [metricsOn],
  );

  const agg = useMemo(() => aggregate(runs.data ?? []), [runs.data]);
  const tools = useMemo(() => toolCalls(metrics.data ?? []), [metrics.data]);
  const total: CostTotal | undefined = cost.data?.total;

  const reload = (): void => {
    cost.reload();
    byDim.reload();
    budgets.reload();
    runs.reload();
    metrics.reload();
  };

  return (
    <>
      <PageHead
        title="Ops"
        sub="Money from the cost ledger; verdicts and latency from the runs API. Nothing here is estimated."
        actions={
          <>
            <div className="row" style={{ gap: 4 }}>
              {WINDOWS.map((w, i) => (
                <button
                  key={w.label}
                  className={i === windowIdx ? "primary" : undefined}
                  onClick={() => setWindowIdx(i)}
                >
                  {w.label}
                </button>
              ))}
            </div>
            <button onClick={reload}>Refresh</button>
          </>
        }
      />

      {!costOn ? (
        <div className="notice info">
          <h4>The cost ledger is not readable on this server</h4>
          <p className="small">
            <code>/api/capabilities</code> reports <code>features.cost: false</code>, so spend and budget burn are not
            shown. The verdict, latency and tool figures below come from the runs API and <code>/metrics</code>.
          </p>
        </div>
      ) : null}
      {cost.error ? <ErrorBox error={cost.error} what="GET /api/cost" /> : null}
      {byDim.error ? <ErrorBox error={byDim.error} what="GET /api/cost/by/…" /> : null}
      {budgets.error ? <ErrorBox error={budgets.error} what="GET /api/cost/budgets" /> : null}
      {runs.error ? <ErrorBox error={runs.error} what="GET /api/runs" /> : null}
      {(cost.loading || runs.loading) && !cost.data && !runs.data ? <Spinner /> : null}

      <div className="grid">
        <Stat
          label={`Spend (${win.label})`}
          value={total ? usd(total.cost_usd) : "—"}
          hint={total ? `${num(total.calls)} metered call${total.calls === 1 ? "" : "s"}` : "ledger unavailable"}
        />
        <Stat
          label={`Tokens (${win.label})`}
          value={total ? num(total.total_tokens) : num(agg.tokens)}
          hint={
            total
              ? `${num(total.prompt_tokens)} in · ${num(total.completion_tokens)} out`
              : "summed from run rows (no ledger)"
          }
        />
        <Stat
          label="Runs (latest page)"
          value={num(agg.total)}
          hint={agg.failed > 0 ? `${agg.failed} failed · ${percent(agg.failed, agg.total)}` : "none failed"}
        />
        <Stat
          label="Median latency"
          value={agg.p50 === undefined ? "—" : duration(agg.p50)}
          hint={agg.p95 === undefined ? undefined : `p95 ${duration(agg.p95)} · max ${duration(agg.max ?? 0)}`}
        />
      </div>

      {total ? (
        <p className="small dim">
          Spend and tokens are the ledger&apos;s own totals for this window: they cover every matching row, not just the{" "}
          {cost.data?.entries.length ?? 0} shown further down, so they stay correct as the ledger grows.
        </p>
      ) : null}

      {costOn ? (
        <>
          <h2>Budget burn</h2>
          <Budgets budgets={budgets.data ?? []} loading={budgets.loading} />

          <h2>Spend by dimension</h2>
          {byDim.loading && !byDim.data ? <Spinner /> : null}
          <div className="grid">
            {(byDim.data ?? []).map((res, i) => (
              <Dimension key={DIMENSIONS[i]!.dim} meta={DIMENSIONS[i]!} res={res} />
            ))}
          </div>
        </>
      ) : null}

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
            signal to look at grounding coverage or at how the agent is asked to answer — it is not a hallucination
            count.
          </p>
        </div>
      )}

      <h2>Verdict trend</h2>
      {agg.trend.length < 2 ? (
        <p className="dim small">Not enough runs to show a trend.</p>
      ) : (
        <div className="card">
          <TrendBars trend={agg.trend} />
          <p className="small dim" style={{ marginBottom: 0 }}>
            Oldest to newest, in {agg.trend.length} buckets. Green is supported, amber is flagged (unsupported /
            no-evidence / refused), grey is unchecked. This trend does NOT follow the window selector above:{" "}
            <code>/api/runs</code> takes no time range, so it covers the latest page of runs whatever window the money
            figures show.
          </p>
        </div>
      )}

      <h2>Latency</h2>
      {agg.buckets.length === 0 ? (
        <p className="dim small">No finished runs to measure.</p>
      ) : (
        <div className="card">
          {agg.buckets.map((b) => (
            <Bar
              key={b.label}
              label={b.label}
              value={b.count}
              max={b.max}
              display={`${b.count}`}
              kind={b.slow && b.count > 0 ? "warn" : undefined}
            />
          ))}
          <p className="small dim" style={{ marginBottom: 0 }}>
            Wall-clock per run, from <code>started_at</code> to <code>finished_at</code>. A run still in flight is
            excluded rather than counted as fast.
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
                <th className="num">Run tokens</th>
                <th className="num">Median latency</th>
                <th className="num">Supported</th>
                <th className="num">Ledger spend</th>
              </tr>
            </thead>
            <tbody>
              {agg.agents.map((a) => {
                const spend = agentSpend(byDim.data, a.name);
                return (
                  <tr key={a.name}>
                    <td className="nowrap">{a.name}</td>
                    <td className="num small">{num(a.runs)}</td>
                    <td className="num small">{a.failed || "—"}</td>
                    <td className="num small">{num(a.tokens)}</td>
                    <td className="num small nowrap">{a.p50 === undefined ? "—" : duration(a.p50)}</td>
                    <td className="num small">{a.verdicts.supported ? percent(a.verdicts.supported, a.runs) : "—"}</td>
                    <td className="num small nowrap">{spend === undefined ? "—" : usd(spend)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {byDim.data && byDim.data.length > 0 ? (
        <p className="small dim">
          Run tokens are the run rows&apos; own counts; ledger spend is the ledger&apos;s, over the selected window. They
          answer different questions and will not line up when the window and the run page cover different periods.
        </p>
      ) : null}

      {costOn ? (
        <>
          <h2>Recent ledger rows</h2>
          <LedgerRows entries={cost.data?.entries ?? []} />
        </>
      ) : null}

      <h2>Tool calls</h2>
      {!metricsOn ? (
        <p className="dim small">
          <code>/metrics</code> is not mounted, so tool-call counts are unavailable.
        </p>
      ) : tools.length === 0 ? (
        <p className="dim small">
          No <code>nexus_tool_calls_total</code> series yet. These counters are in-process and reset on restart.
        </p>
      ) : (
        <div className="card">
          {tools.map((t) => (
            <Bar
              key={t.key}
              label={<span className="mono">{t.key}</span>}
              value={t.value}
              max={tools[0]!.value}
              display={num(t.value)}
              kind={t.errors > 0 ? "warn" : undefined}
              title={t.errors > 0 ? `${t.errors} of these returned an error` : undefined}
            />
          ))}
        </div>
      )}

      <h2>Still not renderable</h2>
      <ApiGap needs="a time-range filter and a cursor on /api/runs">
        Spend now follows the window selector, but the verdict trend, the latency histogram and the per-agent run columns
        cannot: <code>store.RunFilter</code> carries only agent, status and limit, and the server pins the limit to 100.
        Those panels therefore describe the latest 100 runs whichever window is selected — said here rather than implied
        by a control that silently does nothing.
      </ApiGap>
    </>
  );
}

// ---- cost panels ----

function Budgets({ budgets, loading }: { budgets: Budget[]; loading: boolean }): JSX.Element {
  if (loading && budgets.length === 0) return <Spinner />;
  if (budgets.length === 0) {
    return (
      <p className="dim small">
        No budget counters exist. A counter appears once a token carrying a <code>budget_usd</code> makes a gateway call,
        so an empty list means nothing has been capped and metered yet — not that a cap was missed.
      </p>
    );
  }
  const over = budgets.filter((b) => b.exceeded);
  return (
    <>
      {over.length > 0 ? (
        <div className="notice bad">
          <h4>
            {over.length} budget{over.length === 1 ? "" : "s"} exhausted
          </h4>
          <p className="small">
            Calls against {over.length === 1 ? "this counter" : "these counters"} are refused with a terminal{" "}
            <code>budget_exceeded</code> until the window rolls. Retrying cannot change that.
          </p>
        </div>
      ) : null}
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>Scope</th>
              <th>Subject</th>
              <th className="num">Spent</th>
              <th className="num">Limit</th>
              <th className="num">Burn</th>
              <th>Window</th>
              <th className="num">Calls</th>
              <th>State</th>
            </tr>
          </thead>
          <tbody>
            {budgets.map((b) => (
              <tr key={`${b.scope}:${b.subject}:${b.tenant ?? ""}`}>
                <td className="small nowrap">{b.scope}</td>
                <td className="mono small nowrap">{b.subject}</td>
                <td className="num small nowrap">{usd(b.spent_usd)}</td>
                <td className="num small nowrap">{b.limit_usd > 0 ? usd(b.limit_usd) : "—"}</td>
                <td className="num small nowrap" style={{ minWidth: 120 }}>
                  {b.limit_usd > 0 ? (
                    <span className="row" style={{ gap: 6, justifyContent: "flex-end" }}>
                      <span className="bar-track" style={{ width: 60 }}>
                        <span
                          className={`bar-fill${b.exceeded ? " bad" : b.burn > 0.8 ? " warn" : " ok"}`}
                          style={{ width: `${Math.min(100, Math.round(b.burn * 100))}%` }}
                        />
                      </span>
                      {formatBurn(b)}
                    </span>
                  ) : (
                    formatBurn(b)
                  )}
                </td>
                <td className="small nowrap">
                  {b.window_seconds > 0 ? `${duration(b.window_seconds * 1000)} from ${relTime(b.window_start)}` : "—"}
                </td>
                <td className="num small">{num(b.calls)}</td>
                <td>
                  {b.exceeded ? (
                    <Badge kind="bad">exhausted</Badge>
                  ) : b.limit_usd > 0 && b.burn > 0.8 ? (
                    <Badge kind="warn">nearly spent</Badge>
                  ) : (
                    <Badge kind="ok">ok</Badge>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

function Dimension({
  meta,
  res,
}: {
  meta: { dim: CostDimension; label: string; hint: string };
  res: CostByResponse;
}): JSX.Element {
  const groups = res.groups ?? [];
  const maxCost = groups.reduce((m, g) => Math.max(m, g.cost_usd), 0);
  const maxTokens = groups.reduce((m, g) => Math.max(m, g.total_tokens), 0);
  const anySpend = maxCost > 0;
  return (
    <div className="card">
      <h3 style={{ marginTop: 0 }}>
        {meta.label}{" "}
        <span className="dim" style={{ textTransform: "none", letterSpacing: 0 }}>
          — {meta.hint}
        </span>
      </h3>
      {groups.length === 0 ? (
        <p className="dim small">No rows in this window.</p>
      ) : (
        <>
          {groups.slice(0, 12).map((g) => (
            <Bar
              key={g.key || "(none)"}
              label={<span className="mono">{g.key || "(unattributed)"}</span>}
              // With nothing priced, ranking by dollars would draw a column of
              // empty bars; tokens still show where the work went.
              value={anySpend ? g.cost_usd : g.total_tokens}
              max={anySpend ? maxCost : maxTokens}
              display={anySpend ? usd(g.cost_usd) : `${num(g.total_tokens)} tok`}
              title={`${num(g.calls)} calls · ${num(g.total_tokens)} tokens · ${usd(g.cost_usd)}`}
            />
          ))}
          {groups.length > 12 ? <p className="small dim">…and {groups.length - 12} more.</p> : null}
          {!anySpend ? (
            <p className="small dim" style={{ marginBottom: 0 }}>
              Every row here priced at $0, so the bars show tokens. That is what the ledger holds — no price was invented
              to fill the gap.
            </p>
          ) : null}
        </>
      )}
    </div>
  );
}

function LedgerRows({ entries }: { entries: CostEntry[] }): JSX.Element {
  if (entries.length === 0) return <p className="dim small">No ledger rows in this window.</p>;
  return (
    <>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>At</th>
              <th>Agent</th>
              <th>Model</th>
              <th>Status</th>
              <th className="num">Tokens</th>
              <th className="num">Cost</th>
              <th className="num">Latency</th>
              <th>Run</th>
            </tr>
          </thead>
          <tbody>
            {entries.slice(0, 50).map((e) => (
              <tr key={e.id}>
                <td className="small nowrap">{relTime(e.at)}</td>
                <td className="small nowrap">{e.agent || <span className="dim">—</span>}</td>
                <td className="mono small nowrap">{e.model || <span className="dim">—</span>}</td>
                <td className="small nowrap">
                  {e.cache_hit ? (
                    <Badge kind="info" title="Served from the response cache: no upstream call, no spend.">
                      cache hit
                    </Badge>
                  ) : e.status ? (
                    e.status
                  ) : (
                    <span className="dim">—</span>
                  )}
                </td>
                <td className="num small">{num(e.total_tokens)}</td>
                <td className="num small nowrap">{usd(e.cost_usd)}</td>
                <td className="num small nowrap">{e.latency_ms ? duration(e.latency_ms) : "—"}</td>
                <td className="mono small nowrap">{e.run_id ? e.run_id.slice(0, 12) : <span className="dim">—</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {entries.length > 50 ? (
        <p className="small dim">
          Showing 50 of {entries.length} fetched rows. The totals above are the ledger&apos;s and cover the whole window
          regardless.
        </p>
      ) : null}
    </>
  );
}

/** agentSpend pulls one agent's ledger spend out of the by-agent aggregate. */
function agentSpend(byDim: CostByResponse[] | undefined, agent: string): number | undefined {
  const res = (byDim ?? []).find((r) => r.dimension === "agent");
  if (!res) return undefined;
  return res.groups.find((g) => g.key === agent)?.cost_usd;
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

interface LatencyBucket {
  label: string;
  count: number;
  max: number;
  slow: boolean;
}

function aggregate(runs: Run[]): {
  total: number;
  failed: number;
  tokens: number;
  p50: number | undefined;
  p95: number | undefined;
  max: number | undefined;
  verdicts: { key: string; count: number }[];
  agents: AgentAgg[];
  trend: TrendBucket[];
  buckets: LatencyBucket[];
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
  const bucketCount = Math.min(12, Math.max(0, Math.floor(ordered.length / 3)));
  const trend: TrendBucket[] = [];
  if (bucketCount >= 2) {
    const size = Math.ceil(ordered.length / bucketCount);
    for (let i = 0; i < ordered.length; i += size) {
      const slice = ordered.slice(i, i + size);
      trend.push({
        supported: slice.filter((r) => r.verdict === "supported").length,
        flagged: slice.filter(
          (r) => r.verdict === "unsupported" || r.verdict === "no-evidence" || r.verdict === "refused",
        ).length,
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
    max: latencies.length > 0 ? Math.max(...latencies) : undefined,
    verdicts: [...verdicts.entries()].map(([key, count]) => ({ key, count })).sort((a, b) => b.count - a.count),
    agents,
    trend,
    buckets: histogram(latencies),
  };
}

/** histogram buckets run latencies on a coarse scale. */
function histogram(latencies: number[]): LatencyBucket[] {
  if (latencies.length === 0) return [];
  const edges: [string, number, boolean][] = [
    ["< 1s", 1000, false],
    ["1–5s", 5000, false],
    ["5–15s", 15_000, false],
    ["15–60s", 60_000, true],
    ["> 60s", Infinity, true],
  ];
  let lower = 0;
  const out: LatencyBucket[] = [];
  for (const [label, upper, slow] of edges) {
    const count = latencies.filter((ms) => ms >= lower && ms < upper).length;
    out.push({ label, count, max: latencies.length, slow });
    lower = upper;
  }
  return out;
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

// ---- /metrics ----

/** toolCalls sums nexus_tool_calls_total by tool, tracking the error share. */
function toolCalls(series: MetricSeries[]): { key: string; value: number; errors: number }[] {
  const acc = new Map<string, { value: number; errors: number }>();
  for (const s of series) {
    if (s.name !== "nexus_tool_calls_total") continue;
    const key = s.labels.tool ?? "";
    const slot = acc.get(key) ?? { value: 0, errors: 0 };
    slot.value += s.value;
    if (s.labels.is_error === "true") slot.errors += s.value;
    acc.set(key, slot);
  }
  return [...acc.entries()]
    .map(([key, v]) => ({ key, ...v }))
    .filter((r) => r.value > 0)
    .sort((a, b) => b.value - a.value);
}
