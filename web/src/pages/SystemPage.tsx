import { ApiGap, Badge, ErrorBox, PageHead, Spinner } from "../components/ui";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { UI_PREFIX } from "../lib/router";
import { useCaps, useFeature } from "../App";

/**
 * System — `GET /api/capabilities`, `GET /api/routes`, `GET /healthz`.
 *
 * It exists because the dashboard's behaviour is driven entirely by the
 * capability report, and an operator who cannot see that report cannot tell "the
 * feature is off" apart from "the dashboard is broken". This page shows the
 * report, the folder-declared routes, and — in one place — every API gap the
 * dashboard is working around, so those are a list to act on rather than a rumour.
 */
export function SystemPage(): JSX.Element {
  const caps = useCaps();
  const customRoutesOn = useFeature("custom_routes");
  const routes = useAsync(
    (signal) => (customRoutesOn ? nexus.routes.list({ signal }) : Promise.resolve(undefined)),
    [customRoutesOn],
  );
  const health = useAsync((signal) => nexus.health({ signal }), []);

  const features = Object.entries(caps.features ?? {}).sort(([a], [b]) => a.localeCompare(b));

  return (
    <>
      <PageHead title="System" sub="What this server actually mounted, and what the dashboard cannot see." />

      <div className="card">
        <dl className="kv">
          <dt>Mode</dt>
          <dd>
            <Badge kind={caps.mode === "fleet" ? "info" : "neutral"}>{caps.mode ?? "unknown"}</Badge>{" "}
            <span className="small dim">
              {caps.mode === "fleet"
                ? "hub routes are mounted, so the fleet view is offered"
                : "single node; the fleet view is not offered"}
            </span>
          </dd>
          <dt>Version</dt>
          <dd className="mono small">{caps.version ?? "—"}</dd>
          <dt>Auth</dt>
          <dd>
            {caps.dev_mode ? (
              <Badge kind="warn">dev mode — auth bypassed (loopback only)</Badge>
            ) : (
              <Badge kind="ok">token required</Badge>
            )}
          </dd>
          <dt>Health</dt>
          <dd>
            {health.error ? (
              <Badge kind="bad">unreachable</Badge>
            ) : health.data?.ok ? (
              <Badge kind="ok">ok</Badge>
            ) : (
              <Spinner label="checking…" />
            )}
          </dd>
          <dt>UI namespace</dt>
          <dd className="mono small">{UI_PREFIX}/…</dd>
        </dl>
      </div>

      <h2>Features</h2>
      {features.length === 0 ? (
        <p className="dim small">
          The server returned no feature map. That happens on a build older than <code>/api/capabilities</code>; the
          dashboard falls back to the base node surface.
        </p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>Feature</th>
                <th>State</th>
              </tr>
            </thead>
            <tbody>
              {features.map(([k, v]) => (
                <tr key={k}>
                  <td className="mono small">{k}</td>
                  <td>
                    <Badge kind={v ? "ok" : "neutral"}>{v ? "on" : "off"}</Badge>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <h2>Mounted API routes</h2>
      {(caps.routes ?? []).length === 0 ? (
        <p className="dim small">The capability report listed no routes.</p>
      ) : (
        <div className="card">
          <div className="statuses">
            {caps.routes!.map((r) => (
              <span key={r}>{r}</span>
            ))}
          </div>
        </div>
      )}

      <h2>Reserved URL prefixes</h2>
      <p className="small dim">
        The API owns these namespaces and the dashboard&apos;s SPA fallback never answers for them — which is why every
        page in this app lives under <code>{UI_PREFIX}/</code>. Note <code>/runs</code> and <code>/fleet</code>: the hub
        owns those at the root.
      </p>
      <div className="row">
        {(caps.reserved_prefixes ?? []).map((p) => (
          <code className="mono" key={p}>
            {p}
          </code>
        ))}
        {(caps.reserved_prefixes ?? []).length === 0 ? <span className="dim small">Not reported.</span> : null}
      </div>

      <h2>Folder-declared routes</h2>
      {!customRoutesOn ? (
        <p className="dim small">No agent folder declares an HTTP route on this server.</p>
      ) : (
        <>
          {routes.error ? <ErrorBox error={routes.error} what="GET /api/routes" /> : null}
          {routes.loading && !routes.data ? <Spinner /> : null}
          {routes.data && routes.data.errors.length > 0 ? (
            <div className="notice bad">
              <h4>Folders whose routes could not be mounted</h4>
              {routes.data.errors.map((e, i) => (
                <p className="small mono" key={i}>
                  {e.folder}: {e.error}
                </p>
              ))}
            </div>
          ) : null}
          {routes.data && routes.data.routes.length > 0 ? (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>Pattern</th>
                    <th>Folder</th>
                    <th>Target</th>
                    <th>Auth</th>
                    <th>Async</th>
                  </tr>
                </thead>
                <tbody>
                  {routes.data.routes.map((r) => (
                    <tr key={r.pattern}>
                      <td className="mono small nowrap">{r.pattern}</td>
                      <td className="small">{r.folder}</td>
                      <td className="small">{r.target}</td>
                      <td>
                        <Badge kind={r.auth === "public" ? "warn" : r.auth === "webhook" ? "info" : "neutral"}>
                          {r.auth}
                        </Badge>
                      </td>
                      <td className="small">{r.async ? "yes" : "no"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </>
      )}

      <h2>Notifications</h2>
      <ApiGap needs="the notification dispatcher's subscriptions and adapters">
        <code>internal/notify</code> is wired (failed run, budget breach, workflow awaiting approval), and{" "}
        <code>Dispatcher.Subscriptions()</code>, <code>Adapters()</code> and <code>Dropped()</code> are all json-tagged
        and ready to serialise — but no HTTP route exposes them, so the subscription list the M2 proposal calls for
        cannot be rendered. A read route plus a subscribe/unsubscribe route would complete it.
      </ApiGap>

      <h2>API gaps this dashboard is working around</h2>
      <p className="small dim">
        Each of these is a place a page wants data the HTTP API does not return. None was papered over with a
        dashboard-only endpoint, because a private endpoint would make the UI the only client able to do the thing.
      </p>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>Missing</th>
              <th>Wanted by</th>
              <th>Exists in Go as</th>
            </tr>
          </thead>
          <tbody>
            {GAPS.map((g) => (
              <tr key={g.missing}>
                <td className="small">{g.missing}</td>
                <td className="small">{g.wanted}</td>
                <td className="mono small">{g.go}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <h3>Closed</h3>
      <p className="small dim">
        These were on the list above and are now real routes. Kept as a record so the list reads as a ledger rather than a
        standing complaint.
      </p>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>Was missing</th>
              <th>Now</th>
            </tr>
          </thead>
          <tbody>
            {CLOSED.map((c) => (
              <tr key={c.was}>
                <td className="small">{c.was}</td>
                <td className="mono small">{c.now}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

const GAPS: { missing: string; wanted: string; go: string }[] = [
  {
    missing: "Machine-readable error bodies on the core REST API",
    wanted: "Every page: a reason to switch on, not a status to guess from",
    go: "http.Error plain text (only internal/gateway emits a code)",
  },
  {
    missing: "Notification subscriptions over HTTP",
    wanted: "This page: the subscription list",
    go: "notify.Dispatcher.Subscriptions(), Adapters(), Dropped()",
  },
  {
    missing: "Time-range filter and pagination on /api/runs",
    wanted: "Runs history; the ops verdict trend and latency over a chosen window",
    go: "store.RunFilter{Agent,Status,Limit} — server pins Limit to 100",
  },
  {
    missing: "A route returning an agent's raw agent.yaml text",
    wanted: "Agent editor: change one key without rebuilding the file from a lossy summary",
    go: "manifest.Manifest is returned parsed; PUT takes the whole file",
  },
]

/** Gaps that WERE on this list and are now closed. Kept as a record, not a to-do. */
const CLOSED: { was: string; now: string }[] = [
  { was: "Cost ledger over HTTP", now: "GET /api/cost, /api/cost/by/{dimension}, /api/cost/budgets" },
  { was: "Retrieved passages on a stored run", now: "GET /api/runs/{id} returns sources + sources_dropped" },
  { was: "A write route for agent folders", now: "POST /api/agents, PUT /api/agents/{name}" },
  { was: "An ownership field on the manifest", now: "managed: ui|code, with an always-present editable flag" },
  { was: "Budget state from the gateway", now: "GET /api/cost/budgets reports limit, spend, burn and window" },
  { was: "waiting_for naming the step but resume needing the event", now: "waiting_event is published; a mismatch is a 400" },
]
