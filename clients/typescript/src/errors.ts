/**
 * Typed errors carrying the platform's MACHINE-READABLE reason (client-sdk spec:
 * "typed errors carry the platform's reasons ... rather than a bare status").
 *
 * The platform speaks two error dialects today, and this module normalises both:
 *
 *  1. The LLM gateway (`internal/gateway`) is already machine-readable. It answers
 *     a JSON body `{"error":{"type","code","message","retryable"}}` where `code`
 *     is one of the audit reasons, and mirrors the code in the `X-Nexus-Denied`
 *     header with `X-Nexus-Retryable`. A denial there is TERMINAL — 403, never
 *     429 — so this module marks it non-retryable and callers must not retry it.
 *
 *  2. The core REST API (`internal/server`, `internal/authz`) answers
 *     `http.Error` PLAIN TEXT. There is no code to switch on, so the reason is
 *     recovered from the status plus a small set of exact sentinel strings that
 *     the Go source owns. This mapping is a documented API GAP, not a design:
 *     when the core API grows a JSON error envelope, delete `reasonFromText`
 *     and read `error.code` like the gateway path does.
 */

/**
 * The machine-readable reasons a caller can switch on.
 *
 * The `gateway.*` group is verbatim `internal/gateway/audit.go`; those strings
 * are contract and are persisted in the audit ledger.
 */
export const NexusReason = {
  // ---- gateway (internal/gateway/audit.go — contract, persisted) ----
  ModelMissing: "model_missing",
  ModelNotAllowed: "model_not_allowed",
  BudgetExceeded: "budget_exceeded",
  AgentNotPermitted: "agent_not_permitted",
  NoGatewayPolicy: "no_gateway_policy",
  BadRequest: "bad_request",
  ProviderKeyMissing: "provider_key_missing",
  UpstreamUnavailable: "upstream_unavailable",
  UpstreamError: "upstream_error",

  // ---- core API (derived from status + sentinel text; see module doc) ----
  MissingToken: "missing_token",
  UnknownToken: "unknown_token",
  InsufficientScope: "insufficient_scope",
  UnknownAgent: "unknown_agent",
  NotFound: "not_found",
  RunNotSuspended: "run_not_suspended",
  /** The run is suspended, but not on the event the caller tried to deliver. */
  WrongResumeEvent: "wrong_resume_event",
  /**
   * The agent folder declares `managed: code`: the repository owns it and it is
   * read-only over the API. NOT a permission problem — no token can edit it.
   */
  AgentCodeManaged: "agent_code_managed",
  /** A create would overwrite an existing agent; edit it instead. */
  AgentExists: "agent_exists",
  /** The submitted manifest does not parse or compile. */
  InvalidManifest: "invalid_manifest",
  NoLiveStream: "no_live_stream",
  NotConfigured: "not_configured",
  RateLimited: "rate_limited",
  BodyTooLarge: "body_too_large",
  BadLastEventId: "bad_last_event_id",
  WebhookRejected: "webhook_rejected",
  ServerError: "server_error",
  Network: "network",
  Unknown: "unknown",
} as const;

export type NexusReasonValue = (typeof NexusReason)[keyof typeof NexusReason] | (string & {});

/** The reasons that are TERMINAL: retrying them cannot change the answer. */
const TERMINAL: ReadonlySet<string> = new Set([
  NexusReason.ModelMissing,
  NexusReason.ModelNotAllowed,
  NexusReason.BudgetExceeded,
  NexusReason.AgentNotPermitted,
  NexusReason.NoGatewayPolicy,
  NexusReason.BadRequest,
  NexusReason.MissingToken,
  NexusReason.UnknownToken,
  NexusReason.InsufficientScope,
  NexusReason.UnknownAgent,
  NexusReason.NotFound,
  NexusReason.RunNotSuspended,
  NexusReason.WrongResumeEvent,
  NexusReason.AgentCodeManaged,
  NexusReason.AgentExists,
  NexusReason.InvalidManifest,
  NexusReason.BodyTooLarge,
  NexusReason.BadLastEventId,
  NexusReason.WebhookRejected,
]);

export interface NexusErrorInit {
  status: number;
  reason: NexusReasonValue;
  message: string;
  /** The request method + path, for a message a human can act on. */
  method?: string;
  url?: string;
  retryable?: boolean;
  /** Gateway error envelope `type`, when the response carried one. */
  type?: string;
  /** The scope the token was missing, parsed from an insufficient-scope 403. */
  neededScope?: string;
  /** Raw response body (text), trimmed. Never contains a credential. */
  body?: string;
}

/** Every failure the client raises is a NexusError. */
export class NexusError extends Error {
  readonly status: number;
  readonly reason: NexusReasonValue;
  readonly retryable: boolean;
  readonly type?: string;
  readonly neededScope?: string;
  readonly method?: string;
  readonly url?: string;
  readonly body?: string;

  constructor(init: NexusErrorInit) {
    const where = init.method && init.url ? ` (${init.method} ${init.url})` : "";
    super(`${init.reason}: ${init.message}${where}`);
    this.name = "NexusError";
    this.status = init.status;
    this.reason = init.reason;
    this.retryable = init.retryable ?? !TERMINAL.has(String(init.reason));
    this.type = init.type;
    this.neededScope = init.neededScope;
    this.method = init.method;
    this.url = init.url;
    this.body = init.body;
  }

  /** True when the platform refused on policy grounds (scope, budget, model, agent). */
  get denied(): boolean {
    return this.status === 401 || this.status === 403;
  }

  /** True when this run/call was refused for budget — a terminal condition. */
  get overBudget(): boolean {
    return this.reason === NexusReason.BudgetExceeded;
  }

  /**
   * True when the target agent folder is repository-owned (`managed: code`).
   *
   * Distinct from `denied` on purpose: a scope failure is fixable with a better
   * token, and this is not fixable with any token — it is fixed in git.
   */
  get codeManaged(): boolean {
    return this.reason === NexusReason.AgentCodeManaged;
  }
}

/** Thrown when a stream or request is aborted by the caller's AbortSignal. */
export class NexusAbortError extends Error {
  readonly reason = "aborted" as const;
  constructor(message = "aborted by caller") {
    super(message);
    this.name = "NexusAbortError";
  }
}

const scopeRE = /insufficient scope: need (\S+)/;

/**
 * reasonFromText maps a core-API plain-text `http.Error` body to a reason.
 *
 * The sentinels are exact strings from the Go source (`internal/authz/authz.go`,
 * `internal/server/*.go`). Anything unrecognised degrades to a status-derived
 * reason — never to a silent success.
 */
export function reasonFromText(status: number, text: string, path = ""): NexusReasonValue {
  const t = text.toLowerCase();
  if (status === 401) {
    if (t.includes("missing bearer token")) return NexusReason.MissingToken;
    if (t.includes("unknown token")) return NexusReason.UnknownToken;
    return NexusReason.UnknownToken;
  }
  if (status === 403) {
    if (t.includes("insufficient scope")) return NexusReason.InsufficientScope;
    if (t.includes("agent not permitted")) return NexusReason.AgentNotPermitted;
    if (t.includes("signature") || t.includes("webhook")) return NexusReason.WebhookRejected;
    return NexusReason.InsufficientScope;
  }
  if (status === 404) {
    if (t.includes("no live stream")) return NexusReason.NoLiveStream;
    // /api/agents/{name} 404s via http.NotFound, whose body is "404 page not
    // found" — the path is the only thing that says WHICH object was unknown.
    if (/\/api\/agents\//.test(path)) return NexusReason.UnknownAgent;
    return NexusReason.NotFound;
  }
  if (status === 409) {
    // Both agent-write refusals are 409, because both are conflicts with the
    // resource's state rather than with the caller's permissions. They are told
    // apart by the message, which is the only signal the route gives — and they
    // need telling apart, because one says "edit the existing one" and the other
    // says "no token can ever edit this".
    if (t.includes("managed: code")) return NexusReason.AgentCodeManaged;
    if (t.includes("already exists")) return NexusReason.AgentExists;
    if (t.includes("not suspended")) return NexusReason.RunNotSuspended;
    return NexusReason.BadRequest;
  }
  if (status === 413) return NexusReason.BodyTooLarge;
  if (status === 429) return NexusReason.RateLimited;
  if (status === 503) return NexusReason.NotConfigured;
  if (status === 400) {
    if (t.includes("last-event-id")) return NexusReason.BadLastEventId;
    // A resume naming an event the run is not waiting on. The platform used to
    // accept this with a 202 and silently do nothing; it now refuses and names
    // both the awaited event and the one that was sent.
    if (t.includes("waiting for event") || t.includes("is waiting")) return NexusReason.WrongResumeEvent;
    if (path.includes("/api/agents") && (t.includes("manifest") || t.includes("agent.yaml") || t.includes("managed"))) {
      return NexusReason.InvalidManifest;
    }
    return NexusReason.BadRequest;
  }
  if (status >= 500) return NexusReason.ServerError;
  return NexusReason.Unknown;
}

/** The gateway's JSON error envelope. */
interface GatewayEnvelope {
  error?: { type?: string; code?: string; message?: string; retryable?: boolean };
}

/**
 * errorFromResponse builds the typed error for a non-2xx response. `text` is the
 * already-read body (the caller owns reading it, because a streaming request
 * must not consume the body twice).
 */
export function errorFromResponse(
  res: { status: number; headers: { get(name: string): string | null } },
  text: string,
  method: string,
  url: string,
): NexusError {
  const trimmed = (text ?? "").trim();

  // 1. Gateway dialect: header first (it is set on every denial and survives an
  //    unparseable body), then the JSON envelope for message + retryable.
  const headerReason = res.headers.get("X-Nexus-Denied");
  let envelope: GatewayEnvelope | undefined;
  if (trimmed.startsWith("{")) {
    try {
      envelope = JSON.parse(trimmed) as GatewayEnvelope;
    } catch {
      envelope = undefined;
    }
  }
  const code = headerReason || envelope?.error?.code;
  if (code) {
    const retryHeader = res.headers.get("X-Nexus-Retryable");
    return new NexusError({
      status: res.status,
      reason: code,
      message: envelope?.error?.message || trimmed || `HTTP ${res.status}`,
      type: envelope?.error?.type,
      retryable:
        retryHeader !== null ? retryHeader === "true" : (envelope?.error?.retryable ?? !TERMINAL.has(code)),
      method,
      url,
      body: trimmed,
    });
  }

  // 2. Core-API dialect: plain text.
  const reason = reasonFromText(res.status, trimmed, url);
  const scope = reason === NexusReason.InsufficientScope ? scopeRE.exec(trimmed)?.[1] : undefined;
  return new NexusError({
    status: res.status,
    reason,
    message: trimmed || `HTTP ${res.status}`,
    neededScope: scope,
    method,
    url,
    body: trimmed,
  });
}

/** Wraps a transport-level failure (DNS, refused connection, torn stream). */
export function networkError(err: unknown, method: string, url: string): NexusError {
  const message = err instanceof Error ? err.message : String(err);
  return new NexusError({
    status: 0,
    reason: NexusReason.Network,
    message,
    retryable: true,
    method,
    url,
  });
}
