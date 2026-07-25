import { createContext, useCallback, useContext, useEffect, useState } from "react";
import type { ReactNode } from "react";

import type { Capabilities, NexusError } from "@agentic-nexus/client";

import { ErrorBox, Spinner } from "./components/ui";
import { useAsync } from "./lib/hooks";
import { nexus, setToken } from "./lib/nexus";
import { Link, Router, UI_PREFIX, match, useRouter } from "./lib/router";
import { AgentDetailPage } from "./pages/AgentDetailPage";
import { AgentEditorPage } from "./pages/AgentEditorPage";
import { AgentsPage } from "./pages/AgentsPage";
import { FleetPage } from "./pages/FleetPage";
import { OpsPage } from "./pages/OpsPage";
import { RunDetailPage } from "./pages/RunDetailPage";
import { RunsPage } from "./pages/RunsPage";
import { SchedulesPage } from "./pages/SchedulesPage";
import { SystemPage } from "./pages/SystemPage";
import { WorkflowDetailPage } from "./pages/WorkflowDetailPage";
import { WorkflowRunDetailPage } from "./pages/WorkflowRunDetailPage";
import { WorkflowsPage } from "./pages/WorkflowsPage";

// ---- capabilities ----

const CapsContext = createContext<Capabilities>({});

/** What the server actually mounted. Every nav decision reads this, not a guess. */
export function useCaps(): Capabilities {
  return useContext(CapsContext);
}

export function useFeature(name: string): boolean {
  const caps = useCaps();
  // Unknown ⇒ absent. A dashboard that guesses "probably on" is how you get a
  // nav link to a route that 404s.
  return caps.features?.[name] === true;
}

// ---- routes ----

interface Route {
  pattern: string;
  render(params: Record<string, string>): ReactNode;
  /** The capability flag this route needs, if any. */
  feature?: string;
}

const ROUTES: Route[] = [
  { pattern: "/agents", render: () => <AgentsPage />, feature: "agents" },
  { pattern: "/agents/new", render: () => <AgentEditorPage /> },
  { pattern: "/agents/:name/edit", render: (p) => <AgentEditorPage editing={p.name!} />, feature: "agents" },
  { pattern: "/agents/:name", render: (p) => <AgentDetailPage name={p.name!} />, feature: "agents" },
  { pattern: "/runs", render: () => <RunsPage />, feature: "runs" },
  { pattern: "/runs/:id", render: (p) => <RunDetailPage id={p.id!} />, feature: "runs" },
  { pattern: "/workflows", render: () => <WorkflowsPage />, feature: "workflows" },
  { pattern: "/workflows/:name", render: (p) => <WorkflowDetailPage name={p.name!} />, feature: "workflows" },
  { pattern: "/workflow-runs/:id", render: (p) => <WorkflowRunDetailPage id={p.id!} />, feature: "workflows" },
  { pattern: "/schedules", render: () => <SchedulesPage />, feature: "schedules" },
  { pattern: "/ops", render: () => <OpsPage /> },
  { pattern: "/fleet", render: () => <FleetPage />, feature: "fleet" },
  { pattern: "/system", render: () => <SystemPage /> },
];

function Routed(): JSX.Element {
  const { path } = useRouter();
  const caps = useCaps();
  for (const r of ROUTES) {
    const params = match(r.pattern, path);
    if (!params) continue;
    if (r.feature && caps.features && caps.features[r.feature] !== true) {
      return (
        <div className="notice warn">
          <h4>Not mounted on this server</h4>
          <p className="small">
            <code>{path}</code> needs the <code>{r.feature}</code> capability, and <code>/api/capabilities</code> reports
            it as off. The nav does not offer this link; you reached it directly.
          </p>
        </div>
      );
    }
    return <>{r.render(params)}</>;
  }
  return (
    <div className="empty">
      No such page: <code>{path}</code> — <Link to="/agents">back to agents</Link>
    </div>
  );
}

// ---- token gate ----

/**
 * The token gate.
 *
 * `/api/capabilities` is read-scoped, so a 401 from it is the cleanest possible
 * "this server needs a token" signal — the dashboard does not have to guess or
 * probe. In dev mode the call succeeds with no token and this never appears.
 *
 * The token is held in memory only (see lib/nexus.ts). It is never echoed back
 * into the DOM, never logged, and gone on reload — a deliberate trade of one
 * paste for not leaving a platform credential in browser storage.
 */
function TokenGate({ error, onSubmit }: { error?: NexusError; onSubmit(token: string): void }): JSX.Element {
  const [value, setValue] = useState("");
  return (
    <div className="main" style={{ maxWidth: 560, margin: "8vh auto" }}>
      <h1>agentic-nexus</h1>
      <p className="sub">This server requires an API token to read anything.</p>
      {error ? <ErrorBox error={error} /> : null}
      <form
        className="card stack"
        onSubmit={(e) => {
          e.preventDefault();
          if (value.trim()) onSubmit(value.trim());
        }}
      >
        <label>
          API token
          <input
            type="password"
            autoComplete="off"
            spellCheck={false}
            placeholder="YOUR_TOKEN_HERE"
            value={value}
            onChange={(e) => setValue(e.target.value)}
          />
        </label>
        <p className="small dim" style={{ margin: 0 }}>
          Kept in memory for this tab only. It is not written to browser storage, so a reload asks again — that is on
          purpose: a platform token in the browser&apos;s persistent local storage outlives the session and is readable
          by anything else served from this origin.
        </p>
        <div className="row">
          <button className="primary" type="submit" disabled={!value.trim()}>
            Continue
          </button>
        </div>
      </form>
    </div>
  );
}

// ---- shell ----

function Sidebar(): JSX.Element {
  const caps = useCaps();
  const { path } = useRouter();
  const item = (to: string, label: string, on = true): ReactNode =>
    on ? (
      <Link to={to} className={path === to || path.startsWith(to + "/") ? "active" : undefined}>
        {label}
      </Link>
    ) : null;

  return (
    <nav className="sidebar">
      <div className="brand">
        agentic-nexus
        {caps.version ? <span className="ver">{caps.version}</span> : null}
      </div>
      <div className="nav">
        <div className="nav-group">{caps.mode === "fleet" ? "Fleet" : "Node"}</div>
        {item("/agents", "Agents", caps.features?.agents !== false)}
        {item("/runs", "Runs", caps.features?.runs !== false)}
        {item("/workflows", "Workflows", caps.features?.workflows === true)}
        {item("/schedules", "Schedules", caps.features?.schedules === true)}
        <div className="nav-group">Operations</div>
        {item("/ops", "Ops")}
        {/* Fleet is offered ONLY when the hub routes are actually mounted, so the
            nav can never link to a 404 (dashboard spec: "without hub mode it does
            not offer a broken link to it"). */}
        {item("/fleet", "Fleet", caps.features?.fleet === true)}
        {item("/system", "System")}
      </div>
      <div style={{ marginTop: "auto" }} className="small dim">
        {caps.dev_mode ? (
          <Badgeish text="dev mode — auth off" kind="warn" />
        ) : (
          <Badgeish text="token authenticated" kind="ok" />
        )}
      </div>
    </nav>
  );
}

function Badgeish({ text, kind }: { text: string; kind: "ok" | "warn" }): JSX.Element {
  return (
    <span className={`badge ${kind}`}>
      <span className="dot" />
      {text}
    </span>
  );
}

function PlaceholderWarning(): JSX.Element | null {
  const caps = useCaps();
  if (caps.features?.dashboard_bundle !== false) return null;
  return (
    <div className="notice warn">
      <h4>This server is serving the placeholder shell, not a built dashboard</h4>
      <p className="small">
        <code>/api/capabilities</code> reports <code>features.dashboard_bundle: false</code>, which means the binary was
        built with no Vite bundle in <code>internal/web/dist</code>. Run <code>task web</code> and rebuild the binary. If
        you are reading this inside a working UI, you are on the dev server and the binary is the stale one.
      </p>
    </div>
  );
}

export function App(): JSX.Element {
  const [authed, setAuthed] = useState(false);
  const caps = useAsync((signal) => nexus.capabilities({ signal }), [authed]);

  const submitToken = useCallback((token: string) => {
    setToken(token);
    setAuthed(true);
  }, []);

  // A 401 is the server saying "read scope required" — show the gate, not an error
  // page. Any other failure is a real failure and is reported as one.
  const needsToken = caps.error?.status === 401;

  useEffect(() => {
    document.title = caps.data?.mode === "fleet" ? "agentic-nexus — fleet" : "agentic-nexus";
  }, [caps.data?.mode]);

  if (needsToken) return <TokenGate error={authed ? caps.error : undefined} onSubmit={submitToken} />;
  if (caps.loading && !caps.data) {
    return (
      <div className="main">
        <Spinner label="Reading /api/capabilities…" />
      </div>
    );
  }
  if (caps.error) {
    return (
      <div className="main">
        <h1>agentic-nexus</h1>
        <ErrorBox error={caps.error} what="Could not read /api/capabilities" />
        <p className="small dim">
          The dashboard needs the capability report to know which routes exist. Without it, every nav link would be a
          guess.
        </p>
        <button onClick={caps.reload}>Retry</button>
      </div>
    );
  }

  return (
    <CapsContext.Provider value={caps.data ?? {}}>
      <Router>
        <div className="shell">
          <Sidebar />
          <main className="main">
            <ReservedPrefixAssertion />
            <PlaceholderWarning />
            <Routed />
          </main>
        </div>
      </Router>
    </CapsContext.Provider>
  );
}

/**
 * ReservedPrefixAssertion turns a documented constraint into a runtime check.
 *
 * The API owns a set of URL prefixes and the SPA fallback 404s them in every
 * mode, so a client-side route under one of them is dead on arrival. Rather than
 * trusting a comment, the app asserts its own prefix against the server's
 * published list — and says so loudly if a future server ever reserves `/ui`.
 */
function ReservedPrefixAssertion(): JSX.Element | null {
  const caps = useCaps();
  const reserved = caps.reserved_prefixes ?? [];
  const clash = reserved.find((p) => UI_PREFIX === p || UI_PREFIX.startsWith(p + "/"));
  if (!clash) return null;
  return (
    <div className="notice bad">
      <h4>Route namespace collision</h4>
      <p className="small">
        This build serves its pages under <code>{UI_PREFIX}</code>, but the server reserves <code>{clash}</code> for the
        API. Deep links will 404 until the dashboard moves to a different prefix.
      </p>
    </div>
  );
}
