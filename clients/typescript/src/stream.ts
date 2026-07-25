/**
 * Resumable SSE streaming.
 *
 * The platform's stream kernel (`internal/stream`) is an append-only per-run
 * event log with monotonic 1-based ids in a ring buffer, and `Subscribe` takes a
 * cursor and does replay-then-live-tail UNDER ONE LOCK — so a client that
 * reconnects with the id of the last event it actually saw is guaranteed the
 * successor, with no gap and no duplicate.
 *
 * This module is the client half of that contract:
 *
 *  - it reads the body itself with `fetch` + a ReadableStream rather than using
 *    `EventSource`, because EventSource cannot send an `Authorization` header
 *    and cannot send an explicit `Last-Event-ID` on the first attempt (which is
 *    what resuming a run you were already watching requires);
 *  - it tracks the last id it DISPATCHED, not the last it received, so a frame
 *    torn in half by a dropped connection is re-requested rather than delivered
 *    truncated;
 *  - it ignores `:` comment heartbeats and honours the server's `retry:` hint;
 *  - it stops on the terminal `done` event and never reconnects after it: a
 *    completed run is immutable, so a reconnect would replay the whole segment.
 */

import { NexusAbortError, NexusError, NexusReason, errorFromResponse, networkError } from "./errors.js";
import { SSEDecoder, type SSEFrame } from "./sse.js";

export type FetchLike = (input: string, init?: RequestInit) => Promise<Response>;

/** One dispatched platform event. */
export interface StreamEvent {
  /** The monotonic event id as a string ("" when the server sent none). */
  id: string;
  /** `chunk` | `status` | `done`. */
  event: string;
  /** The payload, multi-line `data:` lines rejoined with "\n". */
  data: string;
}

export interface StreamHandlers {
  /** Every event, in order, exactly once. */
  onEvent?(ev: StreamEvent): void;
  /** `event: chunk` — a token/segment of the answer. */
  onChunk?(text: string, ev: StreamEvent): void;
  /** `event: status` — lifecycle narration ("running", "suspended: …", "failed: …"). */
  onStatus?(text: string, ev: StreamEvent): void;
  /** `event: done` — the terminal event; its data is the run outcome JSON. */
  onDone?(data: string, ev: StreamEvent): void;
  /** Called each time a connection is established (attempt 0 is the first). */
  onOpen?(info: { attempt: number; lastEventId: string }): void;
  /** Called before each reconnect, so a UI can say "reconnecting…" honestly. */
  onReconnect?(info: { attempt: number; lastEventId: string; delayMs: number; cause: NexusError }): void;
  /**
   * Called with the run id as soon as it is known — i.e. from the `X-Run-ID`
   * header of the POST that started the run, BEFORE the first event.
   *
   * Only `agents.run` / `workflows.run` fire it. It exists because a caller that
   * wants to survive its own restart (a browser reload, a crashed worker) must
   * record `{runId, lastEventId}` from the very first event, and waiting for the
   * call to return means recording nothing until the run is already over.
   */
  onRunId?(runId: string): void;
}

export interface StreamOptions extends StreamHandlers {
  /** Abort the stream (and any pending reconnect wait). */
  signal?: AbortSignal;
  /**
   * Resume from an id the caller already holds — e.g. a page reload that kept
   * the cursor. Absent ⇒ from the start of the retained ring.
   */
  lastEventId?: string;
  /** Max reconnect attempts after a drop (default 10). 0 disables resume. */
  maxRetries?: number;
  /** Initial reconnect delay in ms; the server's `retry:` overrides it. */
  retryMs?: number;
  /** Injectable sleep, so reconnect behaviour is testable without wall time. */
  sleep?: (ms: number) => Promise<void>;
  /** Extra request headers (the client supplies auth). */
  headers?: Record<string, string>;
}

const DEFAULT_RETRY_MS = 2000;
const DEFAULT_MAX_RETRIES = 10;

/** The outcome of a completed stream. */
export interface StreamResult {
  /** True when the terminal `done` event arrived. */
  completed: boolean;
  /** The `done` event's raw payload, when it arrived. */
  done?: string;
  /** The last dispatched event id — a resumable cursor. */
  lastEventId: string;
  /** How many times the connection was re-established. */
  reconnects: number;
}

const defaultSleep = (ms: number): Promise<void> => new Promise((r) => setTimeout(r, ms));

function aborted(signal?: AbortSignal): boolean {
  return signal?.aborted === true;
}

/**
 * Reasons on which reconnecting is pointless. A denial is terminal by contract
 * (the gateway answers 403 with a machine-readable code, never a 429), and a
 * 404 stream means the run has no live segment in this process — reconnecting
 * would just 404 again.
 */
const NO_RESUME: ReadonlySet<string> = new Set([
  NexusReason.MissingToken,
  NexusReason.UnknownToken,
  NexusReason.InsufficientScope,
  NexusReason.AgentNotPermitted,
  NexusReason.UnknownAgent,
  NexusReason.NotFound,
  NexusReason.NoLiveStream,
  NexusReason.BudgetExceeded,
  NexusReason.ModelNotAllowed,
  NexusReason.ModelMissing,
  NexusReason.NoGatewayPolicy,
  NexusReason.BadRequest,
  NexusReason.BadLastEventId,
  NexusReason.RunNotSuspended,
]);

/**
 * streamSSE opens `url`, dispatches every event, and reconnects with
 * `Last-Event-ID` until the terminal `done` event, the caller aborts, or the
 * retry budget is spent.
 *
 * `firstResponse` lets a caller hand over a response it already has — that is
 * how `POST /api/agents/{name}/runs` works: the POST itself returns the SSE
 * body, and its `X-Run-ID` header names the run to reconnect to. The initial
 * connection and every resume therefore use DIFFERENT urls, which is exactly
 * the platform's shape and not an accident.
 */
export async function streamSSE(
  fetchImpl: FetchLike,
  /** The RESUME url: a GET that replays after `Last-Event-ID`. */
  url: string,
  opts: StreamOptions & { firstResponse?: Response },
): Promise<StreamResult> {
  const sleep = opts.sleep ?? defaultSleep;
  const maxRetries = opts.maxRetries ?? DEFAULT_MAX_RETRIES;
  let retryMs = opts.retryMs ?? DEFAULT_RETRY_MS;
  // The cursor is the last DISPATCHED id. A frame that was cut in half never
  // updates it, so the reconnect asks for that frame again.
  let cursor = opts.lastEventId ?? "";
  let lastNumeric = numericId(cursor);
  let attempt = 0;
  let reconnects = 0;
  let pending: Response | undefined = opts.firstResponse;

  for (;;) {
    if (aborted(opts.signal)) throw new NexusAbortError();

    let res: Response;
    if (pending) {
      res = pending;
      pending = undefined;
    } else {
      const headers: Record<string, string> = {
        Accept: "text/event-stream",
        "Cache-Control": "no-cache",
        ...(opts.headers ?? {}),
      };
      if (cursor !== "") headers["Last-Event-ID"] = cursor;
      try {
        res = await fetchImpl(url, {
          method: "GET",
          headers,
          ...(opts.signal ? { signal: opts.signal } : {}),
        });
      } catch (err) {
        if (aborted(opts.signal)) throw new NexusAbortError();
        const netErr = networkError(err, "GET", url);
        attempt = await backoff({ attempt, maxRetries, retryMs, cursor, cause: netErr, sleep, opts });
        reconnects++;
        continue;
      }
    }

    if (!res.ok) {
      const text = await safeText(res);
      const err = errorFromResponse(res, text, "GET", url);
      if (NO_RESUME.has(String(err.reason)) || !err.retryable) throw err;
      attempt = await backoff({ attempt, maxRetries, retryMs, cursor, cause: err, sleep, opts });
      reconnects++;
      continue;
    }

    opts.onOpen?.({ attempt, lastEventId: cursor });
    const decoder = new SSEDecoder();
    let doneData: string | undefined;
    let torn: unknown;

    try {
      for await (const chunk of readBody(res)) {
        for (const frame of decoder.push(chunk)) {
          if (frame.retry !== undefined && frame.retry > 0) retryMs = frame.retry;
          const dispatched = dispatch(frame, lastNumeric, opts);
          if (!dispatched) continue;
          cursor = dispatched.id !== "" ? dispatched.id : cursor;
          const n = numericId(dispatched.id);
          if (n !== undefined) lastNumeric = n;
          if (dispatched.event === "done") {
            doneData = dispatched.data;
            break;
          }
        }
        if (doneData !== undefined) break;
        if (aborted(opts.signal)) throw new NexusAbortError();
      }
    } catch (err) {
      if (err instanceof NexusAbortError || aborted(opts.signal)) throw new NexusAbortError();
      torn = err;
    }

    if (doneData !== undefined) {
      return { completed: true, done: doneData, lastEventId: cursor, reconnects };
    }
    // A trailing frame with no blank line after it is INCOMPLETE — the
    // connection died mid-event. Deliberately not flushed: delivering half an
    // event is worse than re-requesting it, and the cursor already points at the
    // last whole one.
    if (aborted(opts.signal)) throw new NexusAbortError();

    const cause =
      torn !== undefined
        ? networkError(torn, "GET", url)
        : new NexusError({
            status: 0,
            reason: NexusReason.Network,
            message: "stream ended before the terminal done event",
            retryable: true,
            method: "GET",
            url,
          });
    if (maxRetries === 0) throw cause;
    attempt = await backoff({ attempt, maxRetries, retryMs, cursor, cause, sleep, opts });
    reconnects++;
  }
}

interface BackoffArgs {
  attempt: number;
  maxRetries: number;
  retryMs: number;
  cursor: string;
  cause: NexusError;
  sleep: (ms: number) => Promise<void>;
  opts: StreamOptions;
}

/** backoff waits before the next attempt, or rethrows when the budget is spent. */
async function backoff(a: BackoffArgs): Promise<number> {
  const next = a.attempt + 1;
  if (next > a.maxRetries) throw a.cause;
  // Linear-capped growth: the server's own hint is the unit, and a run stream
  // is cheap to re-attach to, so there is nothing to protect with exponential
  // backoff beyond a sane ceiling.
  const delayMs = Math.min(a.retryMs * next, 30_000);
  a.opts.onReconnect?.({ attempt: next, lastEventId: a.cursor, delayMs, cause: a.cause });
  await a.sleep(delayMs);
  if (aborted(a.opts.signal)) throw new NexusAbortError();
  return next;
}

/**
 * dispatch delivers one frame unless it is a duplicate or carries nothing.
 *
 * The duplicate guard is defence in depth: the server replays strictly `id >
 * cursor`, so a duplicate should be impossible — but a silently-dropped
 * duplicate is a far better failure than a chat panel that repeats a sentence.
 */
function dispatch(frame: SSEFrame, lastNumeric: number | undefined, h: StreamHandlers): StreamEvent | undefined {
  if (frame.event === "" && frame.data === "" && frame.id === undefined) return undefined;
  const n = numericId(frame.id ?? "");
  if (n !== undefined && lastNumeric !== undefined && n <= lastNumeric) return undefined;
  const ev: StreamEvent = { id: frame.id ?? "", event: frame.event || "message", data: frame.data };
  h.onEvent?.(ev);
  switch (ev.event) {
    case "chunk":
      h.onChunk?.(ev.data, ev);
      break;
    case "status":
      h.onStatus?.(ev.data, ev);
      break;
    case "done":
      h.onDone?.(ev.data, ev);
      break;
    default:
      break;
  }
  return ev;
}

function numericId(id: string): number | undefined {
  if (id === "" || !/^\d+$/.test(id)) return undefined;
  const n = Number(id);
  return Number.isSafeInteger(n) ? n : undefined;
}

async function safeText(res: Response): Promise<string> {
  try {
    return await res.text();
  } catch {
    return "";
  }
}

/**
 * readBody yields decoded text chunks from a response body, working with both a
 * WHATWG ReadableStream (browsers, undici) and an async-iterable body.
 */
async function* readBody(res: Response): AsyncGenerator<string> {
  const body = res.body as unknown;
  if (!body) {
    const text = await safeText(res);
    if (text) yield text;
    return;
  }
  const decoder = new TextDecoder();
  const asStream = body as ReadableStream<Uint8Array>;
  if (typeof asStream.getReader === "function") {
    const reader = asStream.getReader();
    try {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        if (value) yield decoder.decode(value, { stream: true });
      }
    } finally {
      try {
        reader.releaseLock();
      } catch {
        /* already released */
      }
    }
    const tail = decoder.decode();
    if (tail) yield tail;
    return;
  }
  const iterable = body as AsyncIterable<Uint8Array | string>;
  if (typeof iterable[Symbol.asyncIterator] === "function") {
    for await (const chunk of iterable) {
      yield typeof chunk === "string" ? chunk : decoder.decode(chunk, { stream: true });
    }
    const tail = decoder.decode();
    if (tail) yield tail;
    return;
  }
  const text = await safeText(res);
  if (text) yield text;
}
