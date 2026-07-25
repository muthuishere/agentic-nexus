import { useCallback, useEffect, useRef, useState } from "react";

import { NexusAbortError, NexusError, NexusReason } from "@agentic-nexus/client";
import type { WorkflowGraph, WorkflowStep } from "@agentic-nexus/client";

import { Badge, ErrorBox, PageHead, Spinner, StatusBadge, VerdictBadge } from "../components/ui";
import { duration, prettyJSON, relTime, runLatencyMs, shortTime } from "../lib/format";
import { useAsync, usePoll } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link } from "../lib/router";

/**
 * Workflow run — `GET /api/workflow-runs/{id}` (`{run, steps, suspended,
 * waiting_for}`), `GET /api/workflow-runs/{id}/stream`, and
 * `POST /api/workflow-runs/{id}/resume`.
 *
 * Three things this page has to get right:
 *
 *  1. **A suspended run is not an error.** It shows the wait step by name and
 *     offers a control to deliver that event, because the API states the
 *     suspension outright rather than leaving it to be inferred.
 *  2. **Resume does not re-run completed steps.** The engine owns that, and the
 *     step table is the evidence: after a resume the already-done steps keep
 *     their original attempt and timestamps.
 *  3. **A resume opens a NEW stream segment** whose event ids restart at 1. So
 *     watching the continuation means starting a fresh stream, never resuming the
 *     old cursor — resuming the old cursor would skip the new segment's events.
 *
 * AND ONE FORMER TRAP, worth remembering because this page is why it was found:
 *
 *   `waiting_for` (= `run.waiting_step`) is the STEP ID; `POST /resume` matches on
 *   the wait node's EVENT NAME. For `- id: human` / `wait: approval` those are two
 *   different strings, and resuming with the step id used to answer 202 and then
 *   silently do nothing.
 *
 *   The API now publishes `waiting_event` alongside `waiting_for`, and a mismatched
 *   resume is a 400 naming both. So this page prefers `waiting_event`, and keeps
 *   resolving the event from the definition only as a FALLBACK for a server that
 *   predates the fix — cheap, already tested, and the difference between a working
 *   resume button and a dead one on an older binary.
 */
export function WorkflowRunDetailPage({ id }: { id: string }): JSX.Element {
  const { data, error, loading, reload } = useAsync((signal) => nexus.workflowRuns.get(id, { signal }), [id]);
  const run = data?.run;
  const live = run?.status === "running";

  // A running workflow's step rows change in the store, so poll while it runs.
  usePoll(reload, 3000, live);

  return (
    <>
      <PageHead
        title="Workflow run"
        sub={<code className="mono">{id}</code>}
        actions={
          <>
            <Link to="/workflows" className="btn">
              ← Workflows
            </Link>
            <button onClick={reload}>Refresh</button>
          </>
        }
      />

      {error ? <ErrorBox error={error} what={`GET /api/workflow-runs/${id}`} /> : null}
      {loading && !data ? <Spinner /> : null}

      {run ? (
        <div className="stack">
          <div className="card">
            <dl className="kv">
              <dt>Workflow</dt>
              <dd>
                <Link to={`/workflows/${encodeURIComponent(run.workflow)}`}>{run.workflow}</Link>
              </dd>
              <dt>Status</dt>
              <dd>
                <StatusBadge status={run.status} />
              </dd>
              <dt>Started</dt>
              <dd className="small">
                {shortTime(run.started_at)} <span className="dim">({relTime(run.started_at)})</span>
              </dd>
              <dt>Updated</dt>
              <dd className="small">{relTime(run.updated_at)}</dd>
              {run.finished_at ? (
                <>
                  <dt>Finished</dt>
                  <dd className="small">
                    {shortTime(run.finished_at)}
                    <span className="dim"> · {duration(runLatencyMs(run.started_at, run.finished_at) ?? 0)}</span>
                  </dd>
                </>
              ) : null}
              {run.tenant ? (
                <>
                  <dt>Tenant</dt>
                  <dd className="small mono">{run.tenant}</dd>
                </>
              ) : null}
            </dl>
          </div>

          {data?.suspended ? (
            <ResumePanel
              id={id}
              workflow={run.workflow}
              waitingStep={data.waiting_for ?? run.waiting_step ?? ""}
              waitingEvent={data.waiting_event ?? ""}
              onResumed={reload}
            />
          ) : null}

          {run.error ? (
            <div className="notice bad">
              <h4>The run failed</h4>
              <pre style={{ marginTop: 6 }}>{run.error}</pre>
            </div>
          ) : null}

          <h2>Steps</h2>
          <StepGraph steps={data!.steps} waitingStep={run.waiting_step} />

          {run.input ? (
            <>
              <h2>Input</h2>
              <pre>{prettyJSON(run.input)}</pre>
            </>
          ) : null}
          {run.output ? (
            <>
              <h2>Output</h2>
              <pre>{prettyJSON(run.output)}</pre>
            </>
          ) : null}

          <h2>Live stream</h2>
          <StreamTail id={id} />
        </div>
      ) : null}
    </>
  );
}

/** The step graph: per-step status, verdict, attempt and timing. */
function StepGraph({ steps, waitingStep }: { steps: WorkflowStep[] | undefined; waitingStep?: string }): JSX.Element {
  const rows = steps ?? [];
  if (rows.length === 0) return <p className="dim small">No step rows recorded yet.</p>;

  return (
    <div className="steps">
      {rows.map((s, i) => {
        const ms = runLatencyMs(s.started_at, s.finished_at);
        const parked = waitingStep && s.step_id === waitingStep;
        return (
          <div key={s.step_id + i}>
            {i > 0 ? <div className="connector" /> : null}
            <div className={`step${parked ? " suspended" : s.status === "failed" ? " failed" : ""}`}>
              <span className="idx">{i + 1}</span>
              <span>
                <span className="mono">{s.step_id}</span>
                {s.kind ? <span className="small dim"> · {s.kind}</span> : null}
                {parked ? (
                  <>
                    {" "}
                    <Badge kind="warn">waiting here</Badge>
                  </>
                ) : null}
                {s.attempt > 1 ? <span className="small dim"> · attempt {s.attempt}</span> : null}
                {s.error ? <div className="small" style={{ color: "var(--bad)" }}>{s.error}</div> : null}
              </span>
              <span className="row" style={{ gap: 6 }}>
                <StatusBadge status={s.status} />
                {s.verdict ? <VerdictBadge verdict={s.verdict} /> : null}
              </span>
              <span className="small dim nowrap">{ms === undefined ? "—" : duration(ms)}</span>
            </div>
          </div>
        );
      })}
    </div>
  );
}

/**
 * ResumePanel delivers the awaited event.
 *
 * The event NAME is pre-filled from `waiting_for`, which the API states outright —
 * so the operator is not guessing at the name of the wait step they must satisfy.
 * The resume answers 202 and the continuation happens on the stream; the page
 * reloads the record and starts a fresh stream rather than pretending the answer
 * is synchronous.
 */
function ResumePanel({
  id,
  workflow,
  waitingStep,
  waitingEvent,
  onResumed,
}: {
  id: string;
  workflow: string;
  waitingStep: string;
  waitingEvent: string;
  onResumed(): void;
}): JSX.Element {
  // Prefer the event the API states. The definition lookup is the fallback for a
  // server that predates `waiting_event`; it costs one cached read and keeps the
  // resume button working there instead of pre-filling the wrong string.
  const needsFallback = waitingEvent === "";
  const def = useAsync(
    (signal) => (needsFallback ? nexus.workflows.get(workflow, { signal }) : Promise.resolve(undefined)),
    [workflow, needsFallback],
  );
  const resolvedEvent = waitingEvent || waitEventFor(def.data?.graph, waitingStep);

  const [event, setEvent] = useState("");
  const [touched, setTouched] = useState(false);
  useEffect(() => {
    if (!touched && resolvedEvent) setEvent(resolvedEvent);
  }, [resolvedEvent, touched]);
  const [payload, setPayload] = useState("{}");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<NexusError | string | undefined>(undefined);
  const [accepted, setAccepted] = useState(false);

  const submit = useCallback(async () => {
    let parsed: Record<string, unknown>;
    try {
      parsed = payload.trim() === "" ? {} : (JSON.parse(payload) as Record<string, unknown>);
    } catch {
      setError("Payload must be a JSON object.");
      return;
    }
    setError(undefined);
    setBusy(true);
    try {
      await nexus.workflowRuns.resume(id, event.trim(), parsed);
      setAccepted(true);
      onResumed();
    } catch (err) {
      if (err instanceof NexusError) setError(err);
      else setError(String(err));
    } finally {
      setBusy(false);
    }
  }, [id, event, payload, onResumed]);

  return (
    <div className="notice warn">
      <h4>Suspended — waiting for an event</h4>
      <p className="small">
        This run is parked on step{" "}
        {waitingStep ? (
          <code className="mono">{waitingStep}</code>
        ) : (
          <span className="dim">a wait step the record does not name</span>
        )}
        {resolvedEvent ? (
          <>
            , which waits for the event <code className="mono">{resolvedEvent}</code>
          </>
        ) : null}
        . Delivering that event continues the run from where it stopped; the steps already completed are not re-executed.
      </p>
      {waitingStep && resolvedEvent && resolvedEvent !== waitingStep ? (
        <p className="small dim">
          The step and the event have different names: <code>waiting_for</code> is the STEP (
          <code className="mono">{waitingStep}</code>) and resume matches the EVENT (
          <code className="mono">{resolvedEvent}</code>).{" "}
          {needsFallback
            ? "This server does not publish waiting_event, so the event was read from the workflow definition."
            : "Both come from the API."}
        </p>
      ) : null}
      {!resolvedEvent ? (
        <p className="small dim">
          Neither <code>waiting_event</code> nor the definition names an event for this step, so the field below could not
          be pre-filled. Resume matches the <code>wait:</code> value in the definition, not the step id.
        </p>
      ) : null}
      <div className="stack" style={{ marginTop: 8 }}>
        <div className="row">
          <label style={{ flex: "1 1 180px" }}>
            Event name
            <input
              value={event}
              onChange={(e) => {
                setTouched(true);
                setEvent(e.target.value);
              }}
              placeholder={resolvedEvent || "the wait node's event name"}
            />
          </label>
          <label style={{ flex: "2 1 260px" }}>
            Payload (JSON)
            <input value={payload} onChange={(e) => setPayload(e.target.value)} spellCheck={false} />
          </label>
        </div>
        {error ? (
          typeof error === "string" ? (
            <p className="small" style={{ color: "var(--bad)" }}>
              {error}
            </p>
          ) : error.reason === NexusReason.WrongResumeEvent ? (
            <div className="notice bad">
              <h4>That is not the event this run is waiting for</h4>
              <p className="small">
                Nothing was delivered and the run is untouched — it is still parked on{" "}
                <code className="mono">{waitingStep}</code>.
              </p>
              <p className="small dim">{error.message}</p>
            </div>
          ) : (
            <ErrorBox error={error} what="POST resume" />
          )
        ) : null}
        {accepted ? (
          <p className="small">
            Accepted (202). The continuation runs asynchronously and appears on the stream below as a NEW segment — its
            event ids start again at 1. An event the run is not waiting on is refused with a 400 naming both, so a 202
            here means the event matched.
          </p>
        ) : null}
        <div className="row">
          <button className="primary" disabled={busy || event.trim() === ""} onClick={() => void submit()}>
            {busy ? "Delivering…" : "Deliver event and resume"}
          </button>
        </div>
      </div>
    </div>
  );
}

/**
 * StreamTail attaches to the run's live stream on demand.
 *
 * `GET /api/workflow-runs/{id}/stream` answers 404 when this process holds no live
 * segment for the run — it started elsewhere, or before a restart. That is
 * reported as what it is (`no_live_stream`) rather than as a broken page, because
 * the durable run record is still the answer.
 */
function StreamTail({ id }: { id: string }): JSX.Element {
  const [events, setEvents] = useState<{ id: string; event: string; data: string }[]>([]);
  const [watching, setWatching] = useState(false);
  const [error, setError] = useState<NexusError | undefined>(undefined);
  const [reconnecting, setReconnecting] = useState<string | undefined>(undefined);
  const abortRef = useRef<AbortController | undefined>(undefined);

  useEffect(() => () => abortRef.current?.abort(), []);

  const watch = useCallback(async () => {
    const ac = new AbortController();
    abortRef.current = ac;
    setEvents([]);
    setError(undefined);
    setWatching(true);
    try {
      await nexus.workflowRuns.stream(id, {
        signal: ac.signal,
        onEvent: (ev) => setEvents((prev) => [...prev, { id: ev.id, event: ev.event, data: ev.data }]),
        onReconnect: ({ attempt, lastEventId }) =>
          setReconnecting(`reconnecting (attempt ${attempt}) from event ${lastEventId || "the start"}…`),
        onOpen: () => setReconnecting(undefined),
      });
    } catch (err) {
      if (!(err instanceof NexusAbortError) && err instanceof NexusError) setError(err);
    } finally {
      setWatching(false);
      setReconnecting(undefined);
      abortRef.current = undefined;
    }
  }, [id]);

  return (
    <div className="card stack">
      <div className="row">
        <button disabled={watching} onClick={() => void watch()}>
          {watching ? "Watching…" : "Attach to stream"}
        </button>
        <button disabled={!watching} onClick={() => abortRef.current?.abort()}>
          Detach
        </button>
        <span className="small dim">
          Drops are resumed with <code>Last-Event-ID</code>, so attaching mid-run misses nothing after the point it
          attached.
        </span>
      </div>
      {reconnecting ? <p className="small">{reconnecting}</p> : null}
      {error ? <ErrorBox error={error} what="Stream" /> : null}
      {events.length > 0 ? (
        <div className="statuses" style={{ maxHeight: "30vh", overflowY: "auto" }}>
          {events.map((e, i) => (
            <span key={i}>
              #{e.id} {e.event}: {e.data.length > 200 ? e.data.slice(0, 200) + "…" : e.data}
            </span>
          ))}
        </div>
      ) : null}
    </div>
  );
}

/**
 * waitEventFor finds the event name a wait step waits for, from the compiled
 * graph: the flow node whose id is `stepId`, and its `wait` field.
 *
 * Field names are probed in both Go and JSON casing because the graph is returned
 * as the engine holds it, and only the yaml tags are guaranteed.
 */
function waitEventFor(graph: WorkflowGraph | undefined, stepId: string): string {
  if (!graph || !stepId) return "";
  const flow = (graph.Flow ?? graph.flow ?? []) as Record<string, unknown>[];
  for (const node of flow) {
    const id = firstString(node, ["ID", "id", "Id"]);
    if (id !== stepId) continue;
    return firstString(node, ["Wait", "wait"]);
  }
  return "";
}

function firstString(o: Record<string, unknown>, keys: string[]): string {
  for (const k of keys) {
    const v = o[k];
    if (typeof v === "string" && v !== "") return v;
  }
  return "";
}
