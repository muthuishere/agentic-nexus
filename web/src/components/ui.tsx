import type { ReactNode } from "react";

import { explainVerdict } from "@agentic-nexus/client";
import type { NexusError, Verdict } from "@agentic-nexus/client";

export function PageHead({
  title,
  sub,
  actions,
}: {
  title: string;
  sub?: ReactNode;
  actions?: ReactNode;
}): JSX.Element {
  return (
    <>
      <div className="page-head">
        <h1>{title}</h1>
        {actions ? <div className="row">{actions}</div> : null}
      </div>
      {sub ? <p className="sub">{sub}</p> : <div style={{ height: 12 }} />}
    </>
  );
}

export function Spinner({ label = "Loading…" }: { label?: string }): JSX.Element {
  return <p className="dim small">{label}</p>;
}

export function Empty({ children }: { children: ReactNode }): JSX.Element {
  return <div className="empty">{children}</div>;
}

/**
 * ErrorBox renders a platform failure by its MACHINE-READABLE reason, and tells
 * the operator what would actually fix it. "HTTP 403" is not an explanation; the
 * SDK carries `insufficient_scope` + the scope that was needed, so the UI says so.
 */
export function ErrorBox({ error, what }: { error: NexusError; what?: string }): JSX.Element {
  const advice = adviceFor(error);
  return (
    <div className="notice bad">
      <h4>
        {what ? `${what}: ` : ""}
        <code>{error.reason}</code>
        {error.status > 0 ? <span className="dim small"> (HTTP {error.status})</span> : null}
      </h4>
      <p className="small">{error.message}</p>
      {advice ? <p className="small">{advice}</p> : null}
    </div>
  );
}

function adviceFor(error: NexusError): string | undefined {
  switch (error.reason) {
    case "missing_token":
    case "unknown_token":
      return "This server requires a token. Paste one above, or run the server in dev mode on loopback.";
    case "insufficient_scope":
      return error.neededScope
        ? `The token needs the "${error.neededScope}" scope. Ask for a token with it — the dashboard cannot widen its own scope.`
        : "The token lacks the scope this call needs.";
    case "agent_not_permitted":
      return "This token's agent allowlist does not include that agent.";
    case "not_configured":
      return "The server has not wired this subsystem, so the route answers 503. Nothing is broken here — the feature is simply off.";
    case "budget_exceeded":
      return "Terminal: the budget is spent. Retrying will not change the answer.";
    case "model_not_allowed":
      return "The gateway policy does not allow that model for this caller.";
    case "no_live_stream":
      return "This process holds no live stream for the run — it started elsewhere or before a restart. The stored run record is the answer.";
    case "network":
      return "The platform could not be reached. Is the server still running?";
    default:
      return undefined;
  }
}

export function Badge({
  kind = "neutral",
  children,
  title,
}: {
  kind?: "neutral" | "ok" | "warn" | "bad" | "info";
  children: ReactNode;
  title?: string;
}): JSX.Element {
  return (
    <span className={`badge ${kind}`} title={title}>
      {children}
    </span>
  );
}

const RUN_STATUS_KIND: Record<string, "neutral" | "ok" | "warn" | "bad" | "info"> = {
  running: "info",
  succeeded: "ok",
  done: "ok",
  failed: "bad",
  suspended: "warn",
  pending: "neutral",
};

export function StatusBadge({ status }: { status: string }): JSX.Element {
  return <Badge kind={RUN_STATUS_KIND[status] ?? "neutral"}>{status || "—"}</Badge>;
}

/**
 * VerdictBadge is the one place the dashboard states what a verdict means, and it
 * states it HONESTLY: the grounding gate is a tripwire for extractive answers, so
 * `unsupported` means "not found verbatim in a retrieved passage" — paraphrase
 * included. It does not mean the answer is wrong, and this UI never implies that.
 */
export function VerdictBadge({ verdict }: { verdict: Verdict | undefined }): JSX.Element {
  const v = verdict ?? "";
  const e = explainVerdict(v);
  const kind = v === "supported" ? "ok" : v === "off" || v === "" ? "neutral" : "warn";
  return (
    <Badge kind={kind} title={e.meaning}>
      {e.label}
    </Badge>
  );
}

/** VerdictExplainer spells the meaning out in full, where there is room for it. */
export function VerdictExplainer({ verdict }: { verdict: Verdict | undefined }): JSX.Element {
  const e = explainVerdict(verdict ?? "");
  return (
    <div className={`notice ${e.attention ? "warn" : "info"}`}>
      <h4>
        Grounding verdict: <code>{e.verdict || "none"}</code>
      </h4>
      <p className="small">{e.meaning}</p>
      <p className="small dim">
        The gate is deterministic and uses no model: it splits the answer into sentences and checks each one against a
        single retrieved passage. It measures whether an answer is <em>extractive</em>, not whether it is true.
      </p>
    </div>
  );
}

/** A horizontal bar row for the ops view. No chart library, no remote asset. */
export function Bar({
  label,
  value,
  max,
  display,
  kind,
  title,
}: {
  label: ReactNode;
  value: number;
  max: number;
  display?: string;
  kind?: "ok" | "warn" | "bad";
  title?: string;
}): JSX.Element {
  const pct = max > 0 ? Math.max(1, Math.round((value / max) * 100)) : 0;
  return (
    <div className="bar-row" title={title}>
      <span className="nowrap" style={{ overflow: "hidden", textOverflow: "ellipsis" }}>
        {label}
      </span>
      <span className="bar-track">
        <span className={`bar-fill${kind ? " " + kind : ""}`} style={{ width: `${pct}%` }} />
      </span>
      <span className="bar-val">{display ?? value.toLocaleString()}</span>
    </div>
  );
}

export function Stat({ label, value, hint }: { label: string; value: ReactNode; hint?: ReactNode }): JSX.Element {
  return (
    <div className="stat">
      <div className="label">{label}</div>
      <div className="value">{value}</div>
      {hint ? <div className="hint">{hint}</div> : null}
    </div>
  );
}

/**
 * ApiGap is how this dashboard handles data the HTTP API cannot give it.
 *
 * The M2 proposal is explicit: "no page gets a bespoke endpoint invented for it.
 * If a page needs data the API cannot give, that is an API gap to fix
 * deliberately." So the page says so, in the place the number would have been,
 * instead of hiding the hole or inventing a private route to fill it.
 */
export function ApiGap({ needs, children }: { needs: string; children?: ReactNode }): JSX.Element {
  return (
    <div className="notice warn">
      <h4>Not available from the API yet</h4>
      <p className="small">
        This view wants <strong>{needs}</strong>. No HTTP route returns it today, so it is shown as missing rather than
        estimated — and no dashboard-only endpoint was added to paper over it.
      </p>
      {children ? <p className="small dim">{children}</p> : null}
    </div>
  );
}

/** A copy-to-clipboard button. Clipboard only — nothing leaves the origin. */
export function CopyButton({ text, label = "Copy" }: { text: string; label?: string }): JSX.Element {
  return (
    <button
      onClick={() => {
        void navigator.clipboard?.writeText(text);
      }}
    >
      {label}
    </button>
  );
}
