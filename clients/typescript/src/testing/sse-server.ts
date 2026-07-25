/**
 * A FAITHFUL fake of the platform's SSE endpoint, for tests.
 *
 * It is written against `internal/stream` rather than against the client, which
 * is the whole point: the resume test is only worth anything if the fake replays
 * the way the real ring does.
 *
 *   - a run is an append-only log with monotonic 1-based ids;
 *   - `Serve` writes `retry:` first, then replays every retained event with
 *     `id > after` (where `after` is the parsed `Last-Event-ID`), then tails;
 *   - framing is `id:` / `event:` / one `data:` line PER LINE of payload;
 *   - `: heartbeat` comments may appear at any point and carry no id;
 *   - a connection can be TORN at an arbitrary byte, mid-frame included.
 */

export interface FakeEvent {
  id: number;
  event: "chunk" | "status" | "done";
  data: string;
}

/** frame renders one event exactly as stream.WriteSSE does. */
export function frame(ev: FakeEvent): string {
  let out = `id: ${ev.id}\nevent: ${ev.event}\n`;
  for (const line of ev.data.split("\n")) out += `data: ${line}\n`;
  return out + "\n";
}

export const HEARTBEAT = ": heartbeat\n\n";
export const retryLine = (ms: number): string => `retry: ${ms}\n\n`;

/** A recorded request the fake served. */
export interface ServedRequest {
  url: string;
  method: string;
  lastEventId: string | null;
  authorization: string | null;
}

export interface Segment {
  /** Raw bytes to write, in order. `null` tears the connection. */
  writes: (string | null)[];
}

/**
 * FakeStreamServer answers a scripted sequence of connections and records what
 * each one asked for.
 */
export class FakeStreamServer {
  readonly requests: ServedRequest[] = [];
  private readonly segments: Segment[];

  constructor(segments: Segment[]) {
    this.segments = segments;
  }

  /** A fetch implementation to hand to the client. */
  get fetch() {
    return async (url: string, init?: RequestInit): Promise<Response> => {
      const headers = new Headers(init?.headers as HeadersInit);
      this.requests.push({
        url,
        method: init?.method ?? "GET",
        lastEventId: headers.get("Last-Event-ID"),
        authorization: headers.get("Authorization"),
      });
      const segment = this.segments[this.requests.length - 1];
      if (!segment) {
        // More reconnects than the script expects: behave like a server that is
        // simply gone, so the client's retry budget ends the test rather than
        // hanging it.
        throw new TypeError("fetch failed: no more scripted segments");
      }
      return new Response(this.streamOf(segment), {
        status: 200,
        headers: { "Content-Type": "text/event-stream" },
      });
    };
  }

  private streamOf(segment: Segment): ReadableStream<Uint8Array> {
    const encoder = new TextEncoder();
    let i = 0;
    return new ReadableStream<Uint8Array>({
      pull(controller) {
        for (;;) {
          if (i >= segment.writes.length) {
            controller.close();
            return;
          }
          const chunk = segment.writes[i++];
          if (chunk === null) {
            // A torn connection: the body ends with no terminal `done` event.
            controller.error(new TypeError("terminated"));
            return;
          }
          if (chunk === "") continue;
          controller.enqueue(encoder.encode(chunk));
          return;
        }
      },
    });
  }
}

/**
 * replayFrom is the server's replay rule: every retained event with id > after.
 * The client's correctness claim ("no gap, no duplicate") is exactly that this
 * rule, driven by the client's cursor, reconstructs the whole log in order.
 */
export function replayFrom(log: FakeEvent[], lastEventId: string | null): string {
  const after = lastEventId ? Number(lastEventId) : 0;
  return log
    .filter((e) => e.id > after)
    .map(frame)
    .join("");
}

/**
 * LogServer is the fake that actually PROVES resume: it holds one event log and,
 * on every connection, applies the server's real replay rule to whatever
 * `Last-Event-ID` the client sent — then tears the connection after `cutAfter`
 * bytes, at whatever byte boundary that lands on (mid-frame included).
 *
 * Nothing in it is coordinated with the client's internals, so a client that
 * mis-tracks its cursor produces a visibly wrong event sequence.
 */
export class LogServer {
  readonly requests: ServedRequest[] = [];
  private readonly log: FakeEvent[];
  /** Bytes to emit per connection before tearing it; `Infinity` = serve it all. */
  private readonly cuts: number[];
  /** Heartbeat comments injected before the replay of connection N. */
  readonly heartbeatEvery: number;

  constructor(log: FakeEvent[], cuts: number[], opts: { heartbeatEvery?: number } = {}) {
    this.log = log;
    this.cuts = cuts;
    this.heartbeatEvery = opts.heartbeatEvery ?? 0;
  }

  get fetch() {
    return async (url: string, init?: RequestInit): Promise<Response> => {
      const headers = new Headers(init?.headers as HeadersInit);
      const lastEventId = headers.get("Last-Event-ID");
      this.requests.push({
        url,
        method: init?.method ?? "GET",
        lastEventId,
        authorization: headers.get("Authorization"),
      });
      const n = this.requests.length - 1;

      let body = retryLine(5);
      const after = lastEventId ? Number(lastEventId) : 0;
      let count = 0;
      for (const ev of this.log) {
        if (ev.id <= after) continue;
        count++;
        if (this.heartbeatEvery > 0 && count % this.heartbeatEvery === 0) body += HEARTBEAT;
        body += frame(ev);
      }
      const cut = this.cuts[n] ?? Infinity;
      const truncated = Number.isFinite(cut);
      const payload = truncated ? body.slice(0, cut) : body;

      const encoder = new TextEncoder();
      // Deliberately one byte at a time: it forces the decoder to survive a split
      // in the middle of a field name, a value, and a line terminator.
      let i = 0;
      const bytes = encoder.encode(payload);
      const stream = new ReadableStream<Uint8Array>({
        pull(controller) {
          if (i < bytes.length) {
            controller.enqueue(bytes.subarray(i, i + 1));
            i++;
            return;
          }
          if (truncated) controller.error(new TypeError("terminated"));
          else controller.close();
        },
      });
      return new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } });
    };
  }
}
