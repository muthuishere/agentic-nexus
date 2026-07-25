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

/** `GET /api/agents` element — internal/server.agentSummary. */
export interface AgentSummary {
  name: string;
  does: string;
  model?: string;
  provider?: string;
  /** Which grounding sources the folder declares: "docs" and/or "code". */
  grounding?: string[];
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

/** `GET /api/runs/{id}` — store.Run plus its score rows. */
export interface RunDetail {
  run: Run;
  scores: Score[];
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

/** One retrieved passage (grounding.Passage). */
export interface Passage {
  source: string;
  text: string;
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
  /** The event name a suspended run is waiting for. */
  waiting_for?: string;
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

// ---- cost ledger (see docs: NOT exposed by any HTTP route yet) ----

/**
 * store.CostEntry. Present in the SDK types because the ops view is specified
 * against it, but NO HTTP route returns it today — see `ops` notes in the
 * dashboard and the API-gap list. The client deliberately exposes no method
 * for it rather than inventing an endpoint.
 */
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
  cost_usd: number;
  cache_hit?: boolean;
  at: string;
}

export interface CostTotal {
  calls: number;
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
  cost_usd: number;
}

export interface CostGroup extends CostTotal {
  key: string;
}

// ---- metrics ----

/** One Prometheus series parsed out of the `/metrics` exposition. */
export interface MetricSeries {
  name: string;
  labels: Record<string, string>;
  value: number;
}
