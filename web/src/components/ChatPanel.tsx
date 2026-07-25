import { useCallback, useEffect, useRef, useState } from "react";

import { NexusAbortError, NexusError, stripGateAnnotation } from "@agentic-nexus/client";
import type { RunOutcome, StreamResult } from "@agentic-nexus/client";

import { Badge, ErrorBox, VerdictBadge } from "./ui";
import { Link } from "../lib/router";
import { nexus } from "../lib/nexus";

/**
 * The chat panel: an agent run over the RESUMABLE stream.
 *
 * Two different kinds of resume happen here, and they are not the same thing:
 *
 *  1. **A dropped connection mid-run.** The SDK handles it: it reconnects to
 *     `GET /api/runs/{id}/stream` with `Last-Event-ID`, and the server replays
 *     from that cursor under the same lock it registers the live tail with — no
 *     gap, no duplicate. The panel only has to SAY it is reconnecting, which it
 *     does from `onReconnect`, rather than looking frozen.
 *
 *  2. **The page itself reloading.** The SDK cannot help with that, because the
 *     JS context is gone. So the panel parks `{runId, lastEventId}` in
 *     `sessionStorage` (a run id, never a token) and re-attaches on mount with
 *     `runs.stream(id, { lastEventId })`. Without this, a refresh mid-answer
 *     loses the rest of a run that is still being paid for.
 */

interface Turn {
  role: "you" | "agent";
  text: string;
}

const RESUME_KEY = "nexus.dashboard.activeRun";

interface ParkedRun {
  agent: string;
  runId: string;
  lastEventId: string;
  prompt: string;
  partial: string;
}

function park(v: ParkedRun | undefined): void {
  try {
    if (v) window.sessionStorage.setItem(RESUME_KEY, JSON.stringify(v));
    else window.sessionStorage.removeItem(RESUME_KEY);
  } catch {
    // Private mode / storage disabled: resume-after-reload is a nicety, not a
    // requirement, so losing it must never break the panel.
  }
}

function parked(agent: string): ParkedRun | undefined {
  try {
    const raw = window.sessionStorage.getItem(RESUME_KEY);
    if (!raw) return undefined;
    const v = JSON.parse(raw) as ParkedRun;
    return v.agent === agent && v.runId ? v : undefined;
  } catch {
    return undefined;
  }
}

export function ChatPanel({ agent }: { agent: string }): JSX.Element {
  const [prompt, setPrompt] = useState("");
  const [turns, setTurns] = useState<Turn[]>([]);
  const [statuses, setStatuses] = useState<string[]>([]);
  const [streaming, setStreaming] = useState(false);
  const [reconnecting, setReconnecting] = useState<string | undefined>(undefined);
  const [outcome, setOutcome] = useState<RunOutcome | undefined>(undefined);
  const [error, setError] = useState<NexusError | undefined>(undefined);
  const [runId, setRunId] = useState<string | undefined>(undefined);
  const abortRef = useRef<AbortController | undefined>(undefined);
  const scrollRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    scrollRef.current?.scrollTo({ top: scrollRef.current.scrollHeight });
  }, [turns, statuses]);

  useEffect(() => () => abortRef.current?.abort(), []);

  /**
   * Wires stream callbacks onto the panel's state. `getId` is a getter rather
   * than a value because for a fresh run the id only arrives with the POST
   * response, after the handlers have been built.
   */
  const handlers = useCallback(
    (getId: () => string, promptText: string, seed: string) => {
      let text = seed;
      let cursor = "";
      return {
        onChunk: (chunk: string) => {
          text += chunk;
          setTurns((prev) => replaceLastAgent(prev, text));
        },
        onStatus: (s: string) => setStatuses((prev) => [...prev, s]),
        onRunId: (id: string) => setRunId(id),
        onEvent: (ev: { id: string }) => {
          if (!ev.id) return;
          cursor = ev.id;
          const id = getId();
          // No id yet ⇒ nothing to re-attach TO, so nothing is parked. Parking a
          // cursor without a run id would produce a resume that cannot resolve.
          if (id) park({ agent, runId: id, lastEventId: cursor, prompt: promptText, partial: text });
        },
        onDone: (raw: string) => {
          park(undefined);
          try {
            const out = JSON.parse(raw) as RunOutcome;
            setOutcome(out);
            // The gate may have APPENDED its own note to the answer. Showing the
            // agent's words and the platform's note as one blob would misattribute
            // the note to the model.
            if (out.answer) setTurns((prev) => replaceLastAgent(prev, stripGateAnnotation(out.answer).answer));
          } catch {
            setStatuses((prev) => [...prev, "done (unparseable outcome payload)"]);
          }
        },
        onReconnect: ({ attempt, lastEventId }: { attempt: number; lastEventId: string }) =>
          setReconnecting(`reconnecting (attempt ${attempt}) from event ${lastEventId || "the start"}…`),
        onOpen: () => setReconnecting(undefined),
      };
    },
    [agent],
  );

  const finish = useCallback((result: StreamResult | undefined, err: unknown) => {
    setStreaming(false);
    setReconnecting(undefined);
    abortRef.current = undefined;
    if (err instanceof NexusAbortError) {
      setStatuses((prev) => [...prev, "stopped watching (the run itself continues on the server)"]);
      return;
    }
    if (err instanceof NexusError) {
      setError(err);
      return;
    }
    if (result && !result.completed) setStatuses((prev) => [...prev, "stream ended without a terminal event"]);
  }, []);

  const start = useCallback(async () => {
    const text = prompt.trim();
    if (!text || streaming) return;
    const ac = new AbortController();
    abortRef.current = ac;
    setPrompt("");
    setError(undefined);
    setOutcome(undefined);
    setStatuses([]);
    setRunId(undefined);
    setTurns((prev) => [...prev, { role: "you", text }, { role: "agent", text: "" }]);
    setStreaming(true);

    // The run id arrives with the POST response's X-Run-ID header, which the SDK
    // reports through onRunId BEFORE the first event — so the reload cursor is
    // parked from event 1 rather than only once the run is over.
    let id = "";
    try {
      const result = await nexus.agents.run(
        agent,
        { prompt: text },
        {
          signal: ac.signal,
          ...handlers(
            () => id,
            text,
            "",
          ),
          onRunId: (v: string) => {
            id = v;
            setRunId(v);
          },
        },
      );
      finish(result, undefined);
    } catch (err) {
      finish(undefined, err);
    }
  }, [agent, prompt, streaming, handlers, finish]);

  /** Re-attaches to a run this tab was watching before a reload. */
  const reattach = useCallback(
    async (p: ParkedRun) => {
      const ac = new AbortController();
      abortRef.current = ac;
      setTurns([
        { role: "you", text: p.prompt },
        { role: "agent", text: p.partial },
      ]);
      setRunId(p.runId);
      setStreaming(true);
      setStatuses([`re-attaching to ${p.runId} from event ${p.lastEventId}…`]);
      try {
        const result = await nexus.runs.stream(p.runId, {
          signal: ac.signal,
          lastEventId: p.lastEventId,
          ...handlers(() => p.runId, p.prompt, p.partial),
        });
        finish(result, undefined);
      } catch (err) {
        park(undefined);
        finish(undefined, err);
      }
    },
    [handlers, finish],
  );

  const resumable = !streaming && turns.length === 0 ? parked(agent) : undefined;

  return (
    <div className="chat">
      {resumable ? (
        <div className="notice info">
          <h4>A run from before the reload is still parked</h4>
          <p className="small">
            <code className="mono">{resumable.runId}</code>, last seen at event {resumable.lastEventId}. Re-attaching
            replays from that cursor, so nothing between then and now is lost.
          </p>
          <div className="row">
            <button className="primary" onClick={() => void reattach(resumable)}>
              Re-attach and resume
            </button>
            <button onClick={() => park(undefined)}>Discard</button>
          </div>
        </div>
      ) : null}

      <div className="turns" ref={scrollRef}>
        {turns.length === 0 ? <p className="dim small">Ask this agent something. The answer streams as it is produced.</p> : null}
        {turns.map((t, i) => (
          <div key={i} className={`turn ${t.role === "you" ? "you" : ""}`}>
            <div className="who">
              {t.role === "you" ? "you" : agent}
              {t.role === "agent" && i === turns.length - 1 && streaming ? <Badge kind="info">streaming</Badge> : null}
            </div>
            <div className={`body${t.role === "agent" && i === turns.length - 1 && streaming ? " cursor" : ""}`}>
              {t.text}
            </div>
          </div>
        ))}
      </div>

      {reconnecting ? (
        <div className="notice warn">
          <h4>Connection dropped — resuming</h4>
          <p className="small">
            {reconnecting} The server replays from the last event this page actually received, so the answer continues
            where it stopped rather than starting again.
          </p>
        </div>
      ) : null}

      {statuses.length > 0 ? (
        <details>
          <summary className="small dim">Run status events ({statuses.length})</summary>
          <div className="statuses" style={{ marginTop: 6 }}>
            {statuses.map((s, i) => (
              <span key={i}>{s}</span>
            ))}
          </div>
        </details>
      ) : null}

      {error ? <ErrorBox error={error} what="Run" /> : null}

      {outcome ? (
        <div className="card row" style={{ justifyContent: "space-between" }}>
          <div className="row">
            <VerdictBadge verdict={outcome.verdict} />
            <span className="small dim">
              {outcome.tokens} tokens · {outcome.turns} turn{outcome.turns === 1 ? "" : "s"} · status {outcome.status}
            </span>
          </div>
          <div className="row">
            {(outcome.sources ?? []).length > 0 ? (
              <span className="small dim">{outcome.sources!.length} passage(s) retrieved</span>
            ) : null}
            {runId ? <Link to={`/runs/${encodeURIComponent(runId)}`}>Open run →</Link> : null}
          </div>
        </div>
      ) : null}

      {/* The `done` event is the ONLY place retrieved passages appear: the stored
          run row does not carry them, and no route returns them afterwards. So
          they are shown here, while they exist. */}
      {outcome && (outcome.sources ?? []).length > 0 ? (
        <details>
          <summary className="small dim">Retrieved passages this answer was checked against</summary>
          {outcome.sources!.map((p, i) => (
            <div className="passage" key={i}>
              <div className="src">
                [{i}] {p.source || "unnamed source"}
              </div>
              <div className="small">{p.text}</div>
            </div>
          ))}
        </details>
      ) : null}

      <form
        className="row"
        onSubmit={(e) => {
          e.preventDefault();
          void start();
        }}
      >
        <input
          style={{ flex: 1 }}
          placeholder={`Ask ${agent}…`}
          value={prompt}
          onChange={(e) => setPrompt(e.target.value)}
          disabled={streaming}
        />
        <button className="primary" type="submit" disabled={streaming || prompt.trim() === ""}>
          Send
        </button>
        <button type="button" disabled={!streaming} onClick={() => abortRef.current?.abort()}>
          Stop watching
        </button>
      </form>
      {streaming ? (
        <p className="small dim" style={{ margin: 0 }}>
          &ldquo;Stop watching&rdquo; abandons this stream; it does not cancel the run on the server, and the run keeps
          being billed until it finishes.
        </p>
      ) : null}
    </div>
  );
}

/** replaceLastAgent rewrites the trailing agent turn as the answer accumulates. */
function replaceLastAgent(turns: Turn[], text: string): Turn[] {
  const out = [...turns];
  for (let i = out.length - 1; i >= 0; i--) {
    if (out[i]!.role === "agent") {
      out[i] = { role: "agent", text };
      return out;
    }
  }
  out.push({ role: "agent", text });
  return out;
}
