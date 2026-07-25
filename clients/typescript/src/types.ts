/**
 * Wire types for the agentic-nexus HTTP API.
 *
 * Every shape here mirrors a Go struct that an existing route already returns —
 * `internal/store` (Run, Score, Schedule, WorkflowRun, WorkflowStep, CostEntry),
 * `internal/server` (agentSummary, workflowSummary, CustomRoute) and
 * `internal/hub` (Fleet*). Nothing is aspirational: if a field is not in the Go
 * JSON tag set, it is not in here.
 */

// ---- agents ----

/** The `managed:` ownership label a folder may declare (manifest.Managed). */
export type Managed = "ui" | "code" | (string & {});

/** `GET /api/agents` element — internal/server.agentSummary. */
export interface AgentSummary {
  name: string;
  does: string;
  model?: string;
  provider?: string;
  /** Which grounding sources the folder declares: "docs" and/or "code". */
  grounding?: string[];
  /** The folder's ownership label; omitted when `managed:` is not declared. */
  managed?: Managed;
  /**
   * ALWAYS present. Whether the folder may be rewritten through the API.
   *
   * Gate edit controls on THIS, never on your own reading of `managed` — an
   * absent key is editable today, and a client that re-derives that rule is a
   * client that will disagree with the server the day the default changes.
   */
  editable: boolean;
}

export interface AgentListResponse {
  agents: AgentSummary[];
}

/** The verifier gate mode an agent folder declares (manifest.VerifyMode). */
export type VerifyMode = "off" | "annotate" | "refuse";

/** `GET /api/agents/{name}`. */
export interface AgentDetail {
  agent: AgentSummary;
  /** Absolute path of the agent folder on the server. */
  dir: string;
  soul_files?: string[];
  verify: VerifyMode | "";
  schedule?: ManifestSchedule[] | null;
}

/** One cron entry declared in the agent's manifest (manifest.ScheduleEntry). */
export interface ManifestSchedule {
  cron: string;
  prompt: string;
}

// ---- runs ----

/** store.RunStatus values as persisted. */
export type RunStatus = "running" | "succeeded" | "failed" | (string & {});

/**
 * The grounding gate's whole-answer verdict (internal/grounding.Gate).
 *
 * It is a TRIPWIRE for extractive answers, not a truth oracle:
 *  - `supported`   — every sentence was found verbatim-enough in a retrieved passage;
 *  - `unsupported` — at least one sentence was not; that means "not verbatim",
 *                    i.e. paraphrase counts as unsupported. It does NOT mean wrong;
 *  - `no-evidence` — nothing relevant was retrieved, so nothing could be checked;
 *  - `refused`     — mode `refuse` replaced the answer with the pinned refusal;
 *  - `off`         — the gate was disabled for this agent.
 */
export type Verdict = "supported" | "unsupported" | "no-evidence" | "refused" | "off" | "" | (string & {});

/** `GET /api/runs` element — store.Run. */
export interface Run {
  id: string;
  agent: string;
  prompt: string;
  status: RunStatus;
  answer: string;
  tokens: number;
  turns: number;
  verdict: Verdict;
  started_at: string;
  finished_at?: string;
}

export interface RunListResponse {
  runs: Run[];
}

/** `GET /api/runs/{id}` — the run, its score rows, and its persisted evidence. */
export interface RunDetail {
  run: Run;
  scores: Score[];
  /** The passages the verdict was measured against. Always an array. */
  sources: Passage[];
  /**
   * How many passages the per-run cap (64) omitted. Non-zero means the evidence
   * shown is INCOMPLETE, which a UI has to say out loud.
   */
  sources_dropped: number;
}

/** store.Score. The deterministic gate writes scorer `grounded-gate`. */
export interface Score {
  run_id: string;
  agent: string;
  scorer: string;
  value: number;
  verdict: Verdict;
  /**
   * Human-readable reason. For the `grounded-gate` scorer an unsupported run's
   * reason is `"unsupported claims: <a> | <b>"` — see `flaggedClaims()`, which
   * is the only way to recover the flagged claim list from the API today.
   */
  reason: string;
  created_at: string;
}

/**
 * One retrieved evidence passage (store.RunSource / grounding.Passage).
 *
 * `truncated` means the stored text was CLIPPED to the 8 KiB per-passage cap. It
 * matters: a clipped passage shown as complete makes a verdict misleading, because
 * the missing tail may be exactly the sentence that supported a claim.
 */
export interface Passage {
  source: string;
  text: string;
  truncated?: boolean;
}

/** executor.RunOutcome — the payload of a run stream's terminal `done` event. */
export interface RunOutcome {
  run_id: string;
  agent: string;
  status: RunStatus;
  answer: string;
  verdict: Verdict;
  tokens: number;
  turns: number;
  /** Retrieved passages the verdict was measured against. Live stream ONLY. */
  sources?: Passage[];
}

export interface RunFilter {
  agent?: string;
  status?: string;
}

// ---- schedules ----

export type ScheduleSource = "manifest" | "tool" | (string & {});

/** store.Schedule. */
export interface Schedule {
  id: number;
  agent: string;
  cron: string;
  prompt: string;
  source: ScheduleSource;
  next_run: string;
  created_at: string;
}

export interface ScheduleListResponse {
  schedules: Schedule[];
}

export interface ScheduleCreate {
  agent: string;
  cron: string;
  prompt: string;
}

// ---- workflows ----

export interface WorkflowSummary {
  name: string;
  steps: number;
  file?: string;
}

export interface WorkflowListResponse {
  workflows: WorkflowSummary[];
  /** Definition files that failed to compile — reported, never hidden. */
  errors: { file: string; error: string }[];
}

/**
 * The compiled graph as the engine holds it (workflow.Graph). Steps are
 * intentionally loosely typed: the step kinds are a Go-side union and the
 * dashboard renders them generically rather than duplicating the schema.
 */
export interface WorkflowGraph {
  Name?: string;
  name?: string;
  Flow?: WorkflowGraphStep[];
  flow?: WorkflowGraphStep[];
  [k: string]: unknown;
}

export interface WorkflowGraphStep {
  [k: string]: unknown;
}

export interface WorkflowDetail {
  workflow: WorkflowSummary;
  graph: WorkflowGraph;
}

export type WorkflowRunStatus = "running" | "done" | "failed" | "suspended" | (string & {});

/** store.WorkflowRun. */
export interface WorkflowRun {
  id: string;
  workflow: string;
  tenant?: string;
  status: WorkflowRunStatus;
  input?: string;
  output?: string;
  error?: string;
  /** The wait step the run is parked on, while suspended. */
  waiting_step?: string;
  started_at: string;
  updated_at: string;
  finished_at?: string;
}

/** store.WorkflowStep. */
export interface WorkflowStep {
  run_id: string;
  step_id: string;
  kind?: string;
  status: string;
  attempt: number;
  input?: string;
  output?: string;
  error?: string;
  /** Per-step grounding gate verdict. */
  verdict?: Verdict;
  started_at: string;
  finished_at?: string;
}

export interface WorkflowRunListResponse {
  runs: WorkflowRun[];
}

/** `GET /api/workflow-runs/{id}`. */
export interface WorkflowRunDetail {
  run: WorkflowRun;
  steps: WorkflowStep[];
  /** Present and true only while the run is suspended. */
  suspended?: boolean;
  /** The STEP id the run is parked on (= run.waiting_step). */
  waiting_for?: string;
  /**
   * The EVENT name that step waits for — what `resume` matches on.
   *
   * These are two different strings: for `- id: human` / `wait: approval` they are
   * "human" and "approval". Resume with `waiting_event`, not `waiting_for`.
   */
  waiting_event?: string;
}

export interface WorkflowRunFilter {
  workflow?: string;
  status?: string;
}

export interface ResumeResponse {
  run_id: string;
  status: string;
  /** The stream path to watch the continuation on. */
  stream: string;
}

// ---- custom (folder-declared) routes ----

export type APIAuth = "token" | "webhook" | "public" | (string & {});

/** internal/server.CustomRoute — a `/x/<folder>/<path>` route. */
export interface CustomRoute {
  pattern: string;
  method: string;
  path: string;
  folder: string;
  target: string;
  auth: APIAuth;
  async: boolean;
}

export interface RouteListResponse {
  routes: CustomRoute[];
  errors: { folder: string; dir?: string; error: string }[];
}

// ---- fleet (hub mode) ----

export type AgentKind = string;

export interface FleetAgent {
  name: string;
  kind: AgentKind;
  url?: string;
  labels?: Record<string, string>;
}

export interface FleetRun {
  node?: string;
  agent: string;
  workflow?: string;
  status: string;
  started: string;
  ended?: string;
  receipt?: unknown;
  reported_at?: string;
}

export interface FleetNode {
  id: number;
  name: string;
  enrolled_at: string;
  last_seen: string;
  live: boolean;
  agents: FleetAgent[];
  recent_runs: FleetRun[];
}

/** `GET /fleet`. */
export interface Fleet {
  generated_at: string;
  liveness_window_seconds: number;
  nodes: FleetNode[];
}

// ---- capabilities ----

/**
 * The feature flags `/api/capabilities` publishes.
 *
 * Every flag reflects the server's ACTUAL wiring, not its configuration — which
 * is what makes gating navigation on it correct rather than optimistic. A flag
 * this client does not know about is preserved by the index signature.
 */
export interface CapabilityFeatures {
  agents?: boolean;
  runs?: boolean;
  streaming?: boolean;
  schedules?: boolean;
  workflows?: boolean;
  hub?: boolean;
  fleet?: boolean;
  gateway?: boolean;
  metrics?: boolean;
  passthrough?: boolean;
  custom_routes?: boolean;
  /** The cost-ledger read API (/api/cost, /by/{dim}, /budgets). */
  cost?: boolean;
  /** The agent-folder write API (POST /api/agents, PUT /api/agents/{name}). */
  agent_write?: boolean;
  dashboard?: boolean;
  /** False when the server is serving the committed placeholder, not a real build. */
  dashboard_bundle?: boolean;
  [k: string]: boolean | undefined;
}

/**
 * `GET /api/capabilities` (M2 task 1.4, `internal/server`). READ-SCOPED: it
 * answers 401 without a token, so a client must treat "not yet authenticated"
 * and "route absent" as different things.
 *
 * The client treats every field as optional and a 404 as "an older server", so
 * the dashboard degrades to the base node surface rather than guessing.
 */
export interface Capabilities {
  /** `"fleet"` iff hub mode is on, else `"node"`. */
  mode?: "node" | "fleet" | (string & {});
  version?: string;
  /** True when auth is bypassed (loopback dev only). */
  dev_mode?: boolean;
  features?: CapabilityFeatures;
  /** The API routes actually mounted. */
  routes?: string[];
  /**
   * URL namespaces the API owns. The dashboard's client-side routes must never
   * live under one of these: the embed handler 404s them as API paths in EVERY
   * mode, so such a route would never reach the SPA.
   */
  reserved_prefixes?: string[];
  [k: string]: unknown;
}

// ---- cost ledger ----

/** store.CostEntry — one metered LLM call. A denial or cache hit is still a row. */
export interface CostEntry {
  id: number;
  entry_id?: string;
  tenant?: string;
  token_id?: string;
  agent?: string;
  model?: string;
  node?: string;
  run_id?: string;
  turn?: number;
  status?: string;
  latency_ms?: number;
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
  /**
   * Cost in USD. **Zero is a real answer**, not a missing one: an unpriced model
   * yields a zero-cost row and the row is still reported. Never substitute an
   * estimate — the ledger is the authority on what was spent.
   */
  cost_usd: number;
  cache_hit?: boolean;
  at: string;
}

/** A summed slice of the ledger (store.CostTotal). */
export interface CostTotal {
  calls: number;
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
  cost_usd: number;
}

/** One aggregate row: a dimension value and its totals (store.CostGroup). */
export interface CostGroup extends CostTotal {
  key: string;
}

/**
 * The grouping dimensions `/api/cost/by/{dimension}` accepts. `token` is the
 * friendly spelling of the ledger's `token_id` column; the response echoes the
 * canonical name. Anything outside this set is a 400 at the HTTP edge.
 */
export type CostDimension = "tenant" | "token" | "token_id" | "agent" | "model" | "node";

/** The filter the server echoes back, including the tenant it imposed. */
export interface CostFilterEcho {
  tenant?: string;
  token_id?: string;
  agent?: string;
  model?: string;
  node?: string;
  run_id?: string;
  since?: string;
  until?: string;
  limit: number;
}

/** Query parameters for both cost routes. */
export interface CostFilter {
  agent?: string;
  model?: string;
  /** A token IDENTIFIER, never a token value. */
  token?: string;
  node?: string;
  tenant?: string;
  run?: string;
  /** RFC3339, inclusive. */
  since?: string;
  /** RFC3339, inclusive. */
  until?: string;
  /** Rows to return (default 100, max 1000). Does NOT limit `total`. */
  limit?: number;
}

/**
 * `GET /api/cost`.
 *
 * `total` covers the WHOLE filtered slice even when `limit` truncates `entries`,
 * which is what makes an aggregate reconcile with the rows beneath it.
 */
export interface CostResponse {
  total: CostTotal;
  entries: CostEntry[];
  filter: CostFilterEcho;
}

/** `GET /api/cost/by/{dimension}`. */
export interface CostByResponse {
  /** The CANONICAL dimension name (so `token` comes back as `token_id`). */
  dimension: string;
  groups: CostGroup[];
  total: CostTotal;
  filter: CostFilterEcho;
}

/** One gateway budget counter with the two numbers an ops view renders. */
export interface Budget {
  scope: string;
  subject: string;
  tenant?: string;
  limit_usd: number;
  /** Nanoseconds (Go duration). Use `window_seconds` instead. */
  window: number;
  window_start: string;
  spent_usd: number;
  prompt_tokens: number;
  completion_tokens: number;
  calls: number;
  updated_at: string;
  /** Whether this counter is at or over its limit. */
  exceeded: boolean;
  /** spent/limit, 0 for an unlimited counter (never +Inf). */
  burn: number;
  window_seconds: number;
}

/** `GET /api/cost/budgets`. */
export interface BudgetsResponse {
  budgets: Budget[];
}

// ---- agent folder writes ----

/**
 * `GET /api/agents/{name}/manifest` — the agent.yaml file, BYTE FOR BYTE.
 *
 * This is what an edit must start from. The route reads the file rather than
 * re-serialising the parsed manifest, which matters twice over: re-serialising is
 * the lossy path the route exists to avoid, and reading the bytes means the text is
 * available even when the folder's current content does not compile — precisely
 * when someone needs to fix it.
 */
export interface AgentManifest {
  name: string;
  /** The manifest's path, relative to the agents tree. */
  path: string;
  /** The full file text: comments, `tools:`, `manage:`, `api:` — everything. */
  manifest: string;
  /** Whether the folder may be rewritten through the API. */
  editable: boolean;
  /** The ownership label; "" when `managed:` is not declared. */
  managed: Managed | "";
}

/** Body of `POST /api/agents`. */
export interface AgentCreateRequest {
  name: string;
  /**
   * The FULL agent.yaml text. A partial patch is deliberately unsupported: the
   * file is the source of truth, so a write states it completely and the returned
   * diff shows exactly what changed.
   *
   * Include `managed: ui` when writing from a UI. The server does NOT inject it —
   * injecting it would make the returned diff describe something the caller did
   * not send.
   */
  manifest: string;
}

/** Body of `PUT /api/agents/{name}`. */
export interface AgentUpdateRequest {
  manifest: string;
}

/**
 * The result of an agent-folder write.
 *
 * `unchanged: true` is a SUCCESS (HTTP 200): the submitted manifest was
 * byte-identical to what is on disk. It is a no-op the caller can see, not a
 * failure to report as one.
 */
export interface AgentWriteResult {
  name: string;
  /** Absolute path written. Absent on an unchanged write. */
  path?: string;
  /** Unified diff of what changed ("" when nothing did). */
  diff: string;
  /** The git commit the write landed in, when the tree is a repo. */
  commit?: string;
  /**
   * Set when the file was written but the git commit failed. The mutation is
   * REAL — treat this as a warning about history, not as a failed write.
   */
  commit_error?: string;
  applied_at?: string;
  /** Whether a rescan picked the folder up, so the platform now serves it. */
  discovered: boolean;
  /** The summary the registry now holds for the agent. */
  agent?: AgentSummary;
  unchanged?: boolean;
}

// ---- metrics ----

/** One Prometheus series parsed out of the `/metrics` exposition. */
export interface MetricSeries {
  name: string;
  labels: Record<string, string>;
  value: number;
}
