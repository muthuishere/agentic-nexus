/**
 * The typed agentic-nexus client.
 *
 * Every method maps 1:1 onto a route the platform already mounts (see
 * `internal/server/server.go`'s route table and `internal/hub`). There is no
 * client-side composition that pretends to be an endpoint, and no method for a
 * route that does not exist — a missing capability is a documented gap, not a
 * fake accessor.
 *
 * SECURITY: the token is held in memory on this instance only. It is never
 * logged, never written to storage by this module, and never placed in a URL
 * (query strings land in proxy logs and browser history); it travels in the
 * `Authorization` header alone.
 */

import { NexusAbortError, NexusError, NexusReason, errorFromResponse, networkError } from "./errors.js";
import { streamSSE, type FetchLike, type StreamOptions, type StreamResult } from "./stream.js";
import type {
  AgentCreateRequest,
  AgentDetail,
  AgentManifest,
  AgentListResponse,
  AgentSummary,
  AgentUpdateRequest,
  AgentWriteResult,
  BudgetsResponse,
  Capabilities,
  CostByResponse,
  CostDimension,
  CostFilter,
  CostResponse,
  Fleet,
  FleetNode,
  MetricSeries,
  Run,
  RunDetail,
  RunFilter,
  RunListResponse,
  RouteListResponse,
  Schedule,
  ScheduleCreate,
  ScheduleListResponse,
  WorkflowDetail,
  WorkflowListResponse,
  WorkflowRunDetail,
  WorkflowRunFilter,
  WorkflowRunListResponse,
  ResumeResponse,
} from "./types.js";

export interface NexusClientOptions {
  /**
   * Platform base url. Defaults to the page origin in a browser, which is what
   * makes the embedded dashboard work with no configuration and keeps the strict
   * CSP's `connect-src 'self'` satisfied.
   */
  baseUrl?: string;
  /**
   * Bearer token. Optional: a dev-mode server on loopback needs none.
   * Prefer `tokenProvider` when the token can change at runtime.
   */
  token?: string;
  /** Resolves the token per request (returns "" / undefined for dev mode). */
  tokenProvider?: () => string | undefined;
  /** Injectable fetch (tests, non-browser runtimes). */
  fetch?: FetchLike;
  /** Extra headers sent on every request. */
  headers?: Record<string, string>;
}

interface RequestOptions {
  signal?: AbortSignal;
  query?: Record<string, string | number | undefined>;
}

export class NexusClient {
  readonly baseUrl: string;
  private readonly fetchImpl: FetchLike;
  private readonly baseHeaders: Record<string, string>;
  private token: string | undefined;
  private readonly tokenProvider: (() => string | undefined) | undefined;

  constructor(opts: NexusClientOptions = {}) {
    const origin = (globalThis as { location?: { origin?: string } }).location?.origin;
    this.baseUrl = stripTrailingSlash(opts.baseUrl ?? origin ?? "http://127.0.0.1:8080");
    const f = opts.fetch ?? (globalThis as { fetch?: FetchLike }).fetch;
    if (!f) throw new Error("no fetch implementation available: pass options.fetch");
    this.fetchImpl = f.bind(globalThis) as FetchLike;
    this.baseHeaders = opts.headers ?? {};
    this.token = opts.token;
    this.tokenProvider = opts.tokenProvider;
  }

  /**
   * Replaces the in-memory token. Nothing is persisted: a caller that wants the
   * token to survive a reload must decide that itself, deliberately.
   */
  setToken(token: string | undefined): void {
    this.token = token;
  }

  /** Whether a token is currently held (never returns the value itself). */
  hasToken(): boolean {
    return !!this.currentToken();
  }

  private currentToken(): string | undefined {
    const t = this.tokenProvider ? this.tokenProvider() : this.token;
    return t && t.length > 0 ? t : undefined;
  }

  private authHeaders(): Record<string, string> {
    const h: Record<string, string> = { ...this.baseHeaders };
    const t = this.currentToken();
    if (t) h["Authorization"] = `Bearer ${t}`;
    return h;
  }

  private url(path: string, query?: Record<string, string | number | undefined>): string {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(query ?? {})) {
      if (v !== undefined && v !== "") q.set(k, String(v));
    }
    const qs = q.toString();
    return `${this.baseUrl}${path}${qs ? `?${qs}` : ""}`;
  }

  // ---- transport ----

  /** request performs a JSON request and raises a typed NexusError on failure. */
  async request<T>(method: string, path: string, body?: unknown, opts: RequestOptions = {}): Promise<T> {
    const url = this.url(path, opts.query);
    const headers: Record<string, string> = { Accept: "application/json", ...this.authHeaders() };
    if (body !== undefined) headers["Content-Type"] = "application/json";
    let res: Response;
    try {
      res = await this.fetchImpl(url, {
        method,
        headers,
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
        ...(opts.signal ? { signal: opts.signal } : {}),
      });
    } catch (err) {
      if (opts.signal?.aborted) throw new NexusAbortError();
      throw networkError(err, method, url);
    }
    if (!res.ok) throw errorFromResponse(res, await safeText(res), method, url);
    if (res.status === 204) return undefined as T;
    const text = await safeText(res);
    if (text.trim() === "") return undefined as T;
    try {
      return JSON.parse(text) as T;
    } catch {
      throw new NexusError({
        status: res.status,
        reason: NexusReason.Unknown,
        message: "response was not JSON",
        method,
        url,
        body: text.slice(0, 500),
      });
    }
  }

  /** requestText performs a request expecting a text/plain body (`/metrics`). */
  async requestText(method: string, path: string, opts: RequestOptions = {}): Promise<string> {
    const url = this.url(path, opts.query);
    let res: Response;
    try {
      res = await this.fetchImpl(url, {
        method,
        headers: { Accept: "text/plain", ...this.authHeaders() },
        ...(opts.signal ? { signal: opts.signal } : {}),
      });
    } catch (err) {
      if (opts.signal?.aborted) throw new NexusAbortError();
      throw networkError(err, method, url);
    }
    const text = await safeText(res);
    if (!res.ok) throw errorFromResponse(res, text, method, url);
    return text;
  }

  // ---- health & capabilities ----

  /** `GET /healthz`. */
  health(opts: RequestOptions = {}): Promise<{ ok: boolean }> {
    return this.request<{ ok: boolean }>("GET", "/healthz", undefined, opts);
  }

  /**
   * `GET /api/capabilities` — which modes and routes the server mounted.
   *
   * A 404 means an older server that has no such route; the client returns `{}`
   * so the caller degrades to the base (node-mode) surface instead of guessing.
   * Any OTHER error propagates: an auth failure must not silently look like a
   * feature-poor server.
   */
  async capabilities(opts: RequestOptions = {}): Promise<Capabilities> {
    try {
      return await this.request<Capabilities>("GET", "/api/capabilities", undefined, opts);
    } catch (err) {
      if (err instanceof NexusError && err.status === 404) return {};
      throw err;
    }
  }

  // ---- agents ----

  readonly agents = {
    /** `GET /api/agents`. */
    list: async (opts: RequestOptions = {}): Promise<AgentSummary[]> =>
      (await this.request<AgentListResponse>("GET", "/api/agents", undefined, opts)).agents ?? [],

    /** `GET /api/agents/{name}`. */
    get: (name: string, opts: RequestOptions = {}): Promise<AgentDetail> =>
      this.request<AgentDetail>("GET", `/api/agents/${encodeURIComponent(name)}`, undefined, opts),

    /**
     * `POST /api/agents/{name}/runs` — starts a run and streams it.
     *
     * The POST response IS the SSE stream, and its `X-Run-ID` header names the
     * run. That header is what makes resume possible: a dropped connection
     * reconnects with `GET /api/runs/{id}/stream` and `Last-Event-ID`, instead of
     * re-POSTing (which would start a second run and bill it).
     */
    run: (name: string, body: { prompt: string } & Record<string, unknown>, opts: StreamOptions = {}) =>
      this.startRunStream(`/api/agents/${encodeURIComponent(name)}/runs`, body, opts),

    /**
     * `GET /api/agents/{name}/manifest` — the raw agent.yaml text.
     *
     * Read this before a `PUT`. Because `PUT` replaces the whole file, an editor
     * that rebuilds the manifest from `get()`'s parsed summary deletes every key
     * the summary does not carry (`tools:`, `manage:`, `api:`, comments). Starting
     * from these bytes makes an edit a true round-trip.
     */
    manifest: (name: string, opts: RequestOptions = {}): Promise<AgentManifest> =>
      this.request<AgentManifest>("GET", `/api/agents/${encodeURIComponent(name)}/manifest`, undefined, opts),

    /**
     * `POST /api/agents` — writes a NEW agent folder on disk (write scope).
     *
     * `manifest` is the full agent.yaml text. Include `managed: ui` in it: the
     * server deliberately does not inject the key, because injecting it would make
     * the returned diff describe something the caller never sent.
     *
     * Raises `agent_exists` (409) if the folder is already there, `invalid_manifest`
     * (400) if the YAML does not compile — validated in a temp overlay, so a
     * rejected write leaves the project byte-identical.
     */
    create: (body: AgentCreateRequest, opts: RequestOptions = {}): Promise<AgentWriteResult> =>
      this.request<AgentWriteResult>("POST", "/api/agents", body, opts),

    /**
     * `PUT /api/agents/{name}` — replaces an existing agent's agent.yaml.
     *
     * A byte-identical manifest answers 200 with `unchanged: true`; that is a
     * no-op, not a failure. Raises `agent_code_managed` (409) for a folder the
     * repository owns — check `AgentSummary.editable` before offering the control,
     * rather than discovering it here.
     */
    update: (name: string, body: AgentUpdateRequest, opts: RequestOptions = {}): Promise<AgentWriteResult> =>
      this.request<AgentWriteResult>("PUT", `/api/agents/${encodeURIComponent(name)}`, body, opts),
  };

  // ---- runs ----

  readonly runs = {
    /** `GET /api/runs?agent=&status=` (the server caps the page at 100). */
    list: async (filter: RunFilter = {}, opts: RequestOptions = {}): Promise<Run[]> =>
      (
        await this.request<RunListResponse>("GET", "/api/runs", undefined, {
          ...opts,
          query: { agent: filter.agent, status: filter.status, ...(opts.query ?? {}) },
        })
      ).runs ?? [],

    /** `GET /api/runs/{id}` — the run row plus its score rows. */
    get: (id: string, opts: RequestOptions = {}): Promise<RunDetail> =>
      this.request<RunDetail>("GET", `/api/runs/${encodeURIComponent(id)}`, undefined, opts),

    /**
     * `GET /api/runs/{id}/stream` — attach to a LIVE run, resuming from
     * `options.lastEventId`. 404 (reason `no_live_stream`) means this process
     * holds no live segment for the run: read the run row instead.
     */
    stream: (id: string, opts: StreamOptions = {}): Promise<StreamResult> =>
      streamSSE(this.fetchImpl, this.url(`/api/runs/${encodeURIComponent(id)}/stream`), {
        ...opts,
        headers: { ...this.authHeaders(), ...(opts.headers ?? {}) },
      }),
  };

  // ---- workflows ----

  readonly workflows = {
    /** `GET /api/workflows` — definitions plus files that failed to compile. */
    list: (opts: RequestOptions = {}): Promise<WorkflowListResponse> =>
      this.request<WorkflowListResponse>("GET", "/api/workflows", undefined, opts),

    /** `GET /api/workflows/{name}` — summary + the compiled graph. */
    get: (name: string, opts: RequestOptions = {}): Promise<WorkflowDetail> =>
      this.request<WorkflowDetail>("GET", `/api/workflows/${encodeURIComponent(name)}`, undefined, opts),

    /** `POST /api/workflows/{name}/runs` — starts a run and streams it. */
    run: (name: string, input: Record<string, unknown> = {}, opts: StreamOptions = {}) =>
      this.startRunStream(`/api/workflows/${encodeURIComponent(name)}/runs`, input, opts),
  };

  readonly workflowRuns = {
    /** `GET /api/workflow-runs?workflow=&status=`. */
    list: async (filter: WorkflowRunFilter = {}, opts: RequestOptions = {}) =>
      (
        await this.request<WorkflowRunListResponse>("GET", "/api/workflow-runs", undefined, {
          ...opts,
          query: { workflow: filter.workflow, status: filter.status, ...(opts.query ?? {}) },
        })
      ).runs ?? [],

    /** `GET /api/workflow-runs/{id}` — run, steps, and the suspension it is parked on. */
    get: (id: string, opts: RequestOptions = {}): Promise<WorkflowRunDetail> =>
      this.request<WorkflowRunDetail>("GET", `/api/workflow-runs/${encodeURIComponent(id)}`, undefined, opts),

    /** `GET /api/workflow-runs/{id}/stream`, resumable. */
    stream: (id: string, opts: StreamOptions = {}): Promise<StreamResult> =>
      streamSSE(this.fetchImpl, this.url(`/api/workflow-runs/${encodeURIComponent(id)}/stream`), {
        ...opts,
        headers: { ...this.authHeaders(), ...(opts.headers ?? {}) },
      }),

    /**
     * `POST /api/workflow-runs/{id}/resume` — deliver the awaited event.
     *
     * Answers 202 immediately: the continuation is asynchronous and observable
     * on the run stream. Note that a resume opens a NEW stream segment whose ids
     * restart at 1, so a watcher must start a fresh stream rather than resume
     * the old cursor.
     */
    resume: (id: string, event: string, payload: Record<string, unknown> = {}, opts: RequestOptions = {}) =>
      this.request<ResumeResponse>(
        "POST",
        `/api/workflow-runs/${encodeURIComponent(id)}/resume`,
        { event, payload },
        opts,
      ),
  };

  // ---- schedules ----

  readonly schedules = {
    /** `GET /api/schedules?agent=`. */
    list: async (agent?: string, opts: RequestOptions = {}): Promise<Schedule[]> =>
      (
        await this.request<ScheduleListResponse>("GET", "/api/schedules", undefined, {
          ...opts,
          query: { agent, ...(opts.query ?? {}) },
        })
      ).schedules ?? [],

    /** `POST /api/schedules` → the new id. */
    create: (body: ScheduleCreate, opts: RequestOptions = {}): Promise<{ id: number }> =>
      this.request<{ id: number }>("POST", "/api/schedules", body, opts),

    /** `DELETE /api/schedules/{id}`. */
    delete: (id: number, opts: RequestOptions = {}): Promise<{ deleted: number }> =>
      this.request<{ deleted: number }>("DELETE", `/api/schedules/${encodeURIComponent(String(id))}`, undefined, opts),
  };

  // ---- folder-declared routes ----

  readonly routes = {
    /** `GET /api/routes` — mounted `/x/…` routes and the folders that failed. */
    list: (opts: RequestOptions = {}): Promise<RouteListResponse> =>
      this.request<RouteListResponse>("GET", "/api/routes", undefined, opts),
  };

  // ---- fleet (hub mode only) ----

  readonly fleet = {
    /** `GET /fleet` — every enrolled node with liveness and recent runs. */
    get: (opts: RequestOptions = {}): Promise<Fleet> => this.request<Fleet>("GET", "/fleet", undefined, opts),

    /** `GET /fleet/nodes/{node}`. */
    node: (name: string, opts: RequestOptions = {}): Promise<FleetNode> =>
      this.request<FleetNode>("GET", `/fleet/nodes/${encodeURIComponent(name)}`, undefined, opts),
  };

  // ---- cost ledger ----

  readonly cost = {
    /**
     * `GET /api/cost` — the totals for a filtered slice AND the rows beneath them.
     *
     * `total` always covers the whole slice, even when `limit` truncates
     * `entries`, so an aggregate reconciles with its rows. Every read is
     * tenant-scoped by the server; asking for another tenant's slice is a 404.
     */
    list: (filter: CostFilter = {}, opts: RequestOptions = {}): Promise<CostResponse> =>
      this.request<CostResponse>("GET", "/api/cost", undefined, {
        ...opts,
        query: { ...costQuery(filter), ...(opts.query ?? {}) },
      }),

    /**
     * `GET /api/cost/by/{dimension}` — the slice grouped by one dimension,
     * biggest spend first. The dimension set is closed; anything else is a 400.
     */
    by: (dimension: CostDimension, filter: CostFilter = {}, opts: RequestOptions = {}): Promise<CostByResponse> =>
      this.request<CostByResponse>("GET", `/api/cost/by/${encodeURIComponent(dimension)}`, undefined, {
        ...opts,
        query: { ...costQuery(filter), ...(opts.query ?? {}) },
      }),

    /** `GET /api/cost/budgets` — the gateway budget counters, with burn. */
    budgets: async (opts: RequestOptions = {}): Promise<BudgetsResponse["budgets"]> =>
      (await this.request<BudgetsResponse>("GET", "/api/cost/budgets", undefined, opts)).budgets ?? [],
  };

  // ---- metrics ----

  readonly metrics = {
    /** `GET /metrics` — the raw Prometheus exposition. */
    raw: (opts: RequestOptions = {}): Promise<string> => this.requestText("GET", "/metrics", opts),

    /**
     * `GET /metrics`, parsed into series. This is the ONLY route that exposes
     * token counts per agent/model today (`nexus_llm_tokens_total`); the cost
     * ledger itself has no HTTP route — see the API-gap notes.
     */
    series: async (opts: RequestOptions = {}): Promise<MetricSeries[]> => parsePrometheus(await this.metrics.raw(opts)),
  };

  // ---- internals ----

  /**
   * startRunStream POSTs a run and then streams it, wiring resume to the run's
   * own stream url (which is why it needs the `X-Run-ID` header).
   */
  private async startRunStream(
    path: string,
    body: unknown,
    opts: StreamOptions,
  ): Promise<StreamResult & { runId: string }> {
    const url = this.url(path);
    let res: Response;
    try {
      res = await this.fetchImpl(url, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Accept: "text/event-stream",
          ...this.authHeaders(),
          ...(opts.headers ?? {}),
        },
        body: JSON.stringify(body ?? {}),
        ...(opts.signal ? { signal: opts.signal } : {}),
      });
    } catch (err) {
      if (opts.signal?.aborted) throw new NexusAbortError();
      throw networkError(err, "POST", url);
    }
    if (!res.ok) throw errorFromResponse(res, await safeText(res), "POST", url);

    const runId = res.headers.get("X-Run-ID") ?? "";
    if (runId !== "") opts.onRunId?.(runId);
    const isWorkflow = path.startsWith("/api/workflows/");
    const resumePath = isWorkflow
      ? `/api/workflow-runs/${encodeURIComponent(runId)}/stream`
      : `/api/runs/${encodeURIComponent(runId)}/stream`;
    const result = await streamSSE(this.fetchImpl, this.url(resumePath), {
      ...opts,
      firstResponse: res,
      // With no run id there is nothing to reconnect TO, so resume is disabled
      // rather than silently retried against a broken url.
      ...(runId === "" ? { maxRetries: 0 } : {}),
      headers: { ...this.authHeaders(), ...(opts.headers ?? {}) },
    });
    return { ...result, runId };
  }
}

/** costQuery maps the filter onto the query parameters both cost routes accept. */
function costQuery(f: CostFilter): Record<string, string | number | undefined> {
  return {
    agent: f.agent,
    model: f.model,
    token: f.token,
    node: f.node,
    tenant: f.tenant,
    run: f.run,
    since: f.since,
    until: f.until,
    limit: f.limit,
  };
}

function stripTrailingSlash(s: string): string {
  return s.endsWith("/") ? s.slice(0, -1) : s;
}

async function safeText(res: Response): Promise<string> {
  try {
    return await res.text();
  } catch {
    return "";
  }
}

const nameRE = /^[a-zA-Z_:][a-zA-Z0-9_:]*$/;

/**
 * parsePrometheus reads the exposition format the platform's `/metrics` renders
 * (counters only, no histograms, no timestamps — see `internal/obs`).
 *
 * The label block is scanned character by character rather than split on commas:
 * a label VALUE may legitimately contain a comma or a brace (a tool name, an
 * agent name), and a regex split turns `tool="grep,rg"` into `grep` — a silently
 * wrong number, which is the worst kind for an ops view.
 */
export function parsePrometheus(text: string): MetricSeries[] {
  const out: MetricSeries[] = [];
  for (const rawLine of text.split("\n")) {
    const line = rawLine.trim();
    if (line === "" || line.startsWith("#")) continue;

    const brace = line.indexOf("{");
    let name: string;
    let labels: Record<string, string> = {};
    let rest: string;
    if (brace === -1) {
      const sp = line.search(/\s/);
      if (sp === -1) continue;
      name = line.slice(0, sp);
      rest = line.slice(sp);
    } else {
      name = line.slice(0, brace);
      const parsed = parseLabels(line, brace + 1);
      if (!parsed) continue;
      labels = parsed.labels;
      rest = line.slice(parsed.end);
    }
    if (!nameRE.test(name)) continue;
    const value = Number(rest.trim().split(/\s+/)[0]);
    out.push({ name, labels, value: Number.isFinite(value) ? value : 0 });
  }
  return out;
}

/** parseLabels scans `k="v",k2="v2"}` starting at `i`, returning the index after `}`. */
function parseLabels(line: string, i: number): { labels: Record<string, string>; end: number } | undefined {
  const labels: Record<string, string> = {};
  for (;;) {
    while (i < line.length && (line[i] === " " || line[i] === ",")) i++;
    if (i >= line.length) return undefined;
    if (line[i] === "}") return { labels, end: i + 1 };
    const eq = line.indexOf("=", i);
    if (eq === -1) return undefined;
    const key = line.slice(i, eq).trim();
    let j = eq + 1;
    if (line[j] !== '"') return undefined;
    j++;
    let val = "";
    for (; j < line.length; j++) {
      const c = line[j];
      if (c === "\\") {
        const next = line[j + 1];
        val += next === "n" ? "\n" : next === '"' ? '"' : next === "\\" ? "\\" : (next ?? "");
        j++;
        continue;
      }
      if (c === '"') break;
      val += c;
    }
    if (line[j] !== '"') return undefined;
    labels[key] = val;
    i = j + 1;
  }
}
