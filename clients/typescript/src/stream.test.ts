/**
 * Tests for the resumable stream helper.
 *
 * This is the file that has to be real. The dashboard's whole chat experience,
 * and the dashboard spec's "reconnect mid-run ⇒ no gap and no duplicate", rest
 * on this one loop; a test that asserted against a mock of the client itself
 * would hide exactly the bug that matters.
 *
 * So the fake server here (`LogServer`) implements the SERVER's rule — replay
 * every retained event with `id > Last-Event-ID` — and tears connections at
 * arbitrary byte offsets, including inside a frame. The client is judged only on
 * the event sequence it delivers.
 */

import { describe, expect, it, vi } from "vitest";

import { NexusAbortError, NexusError, NexusReason } from "./errors.js";
import { streamSSE, type StreamEvent } from "./stream.js";
import { FakeStreamServer, HEARTBEAT, LogServer, frame, retryLine, type FakeEvent } from "./testing/sse-server.js";

const URL_ = "http://nexus.test/api/runs/run-1/stream";
const noSleep = async (): Promise<void> => {};

/** A 12-event run: status, ten chunks (one multi-line, one non-ASCII), done. */
function makeLog(): FakeEvent[] {
  const log: FakeEvent[] = [{ id: 1, event: "status", data: "running" }];
  for (let i = 0; i < 9; i++) {
    log.push({ id: 2 + i, event: "chunk", data: `chunk-${i}` });
  }
  log.push({ id: 11, event: "chunk", data: "line one\nline two — with an em dash and 😀" });
  log.push({
    id: 12,
    event: "done",
    data: JSON.stringify({ run_id: "run-1", agent: "helper", status: "succeeded", verdict: "supported" }),
  });
  return log;
}

function collect() {
  const events: StreamEvent[] = [];
  return { events, onEvent: (ev: StreamEvent) => events.push(ev) };
}

describe("streamSSE", () => {
  it("delivers every event in order and stops on done", async () => {
    const log = makeLog();
    const server = new LogServer(log, []);
    const sink = collect();
    const result = await streamSSE(server.fetch, URL_, { ...sink, sleep: noSleep });

    expect(result.completed).toBe(true);
    expect(result.reconnects).toBe(0);
    expect(sink.events.map((e) => e.id)).toEqual(log.map((e) => String(e.id)));
    expect(sink.events.map((e) => e.data)).toEqual(log.map((e) => e.data));
    expect(result.lastEventId).toBe("12");
    expect(JSON.parse(result.done!).verdict).toBe("supported");
  });

  it("resumes after a mid-frame tear with no gap and no duplicate", async () => {
    const log = makeLog();
    // Cut points chosen to land INSIDE frames: the first connection dies partway
    // through an event, the second partway through another.
    const server = new LogServer(log, [70, 55]);
    const sink = collect();

    const result = await streamSSE(server.fetch, URL_, { ...sink, sleep: noSleep, retryMs: 1 });

    expect(result.completed).toBe(true);
    expect(result.reconnects).toBe(2);
    // The whole log, exactly once, in order — this is the acceptance criterion.
    expect(sink.events.map((e) => e.id)).toEqual(log.map((e) => String(e.id)));
    expect(sink.events.map((e) => e.data)).toEqual(log.map((e) => e.data));

    // And it resumed by ASKING, not by luck: connection 1 sent no cursor, and
    // each reconnect sent the id of the last WHOLE event it had delivered.
    expect(server.requests).toHaveLength(3);
    expect(server.requests[0]!.lastEventId).toBeNull();
    const idsAfterFirst = Number(server.requests[1]!.lastEventId);
    const idsAfterSecond = Number(server.requests[2]!.lastEventId);
    expect(idsAfterFirst).toBeGreaterThan(0);
    expect(idsAfterSecond).toBeGreaterThan(idsAfterFirst);
  });

  it("never delivers a torn frame's payload truncated", async () => {
    // Tear one byte before the blank line that terminates event 2: the event is
    // fully written except its terminator. A client that flushed its buffer on
    // disconnect would deliver "chunk-0" as a complete event AND receive it again
    // on replay — a duplicate. A client that dispatched the partial line would
    // deliver a truncated payload.
    const log: FakeEvent[] = [
      { id: 1, event: "status", data: "running" },
      { id: 2, event: "chunk", data: "chunk-0" },
      { id: 3, event: "done", data: "{}" },
    ];
    const head = retryLine(5) + frame(log[0]!) + frame(log[1]!);
    const server = new LogServer(log, [head.length - 1]);
    const sink = collect();

    await streamSSE(server.fetch, URL_, { ...sink, sleep: noSleep, retryMs: 1 });

    expect(sink.events.map((e) => e.id)).toEqual(["1", "2", "3"]);
    expect(sink.events.map((e) => e.data)).toEqual(["running", "chunk-0", "{}"]);
    // It re-asked from event 1, not from event 2: event 2 was never whole.
    expect(server.requests[1]!.lastEventId).toBe("1");
  });

  it("ignores heartbeat comments while resuming", async () => {
    const log = makeLog();
    const server = new LogServer(log, [120], { heartbeatEvery: 2 });
    const sink = collect();
    const result = await streamSSE(server.fetch, URL_, { ...sink, sleep: noSleep, retryMs: 1 });

    expect(result.completed).toBe(true);
    expect(sink.events.map((e) => e.id)).toEqual(log.map((e) => String(e.id)));
    // No heartbeat became an event, and none of them moved the cursor.
    expect(sink.events.every((e) => e.event !== "" && e.event !== "message")).toBe(true);
  });

  it("resumes from a caller-supplied cursor, receiving only later events", async () => {
    const log = makeLog();
    const server = new LogServer(log, []);
    const sink = collect();

    const result = await streamSSE(server.fetch, URL_, { ...sink, sleep: noSleep, lastEventId: "10" });

    expect(server.requests[0]!.lastEventId).toBe("10");
    expect(sink.events.map((e) => e.id)).toEqual(["11", "12"]);
    expect(result.completed).toBe(true);
  });

  it("drops a duplicate the server should never have sent", async () => {
    // Defence in depth: a server replaying INCLUSIVELY (id >= cursor) must not
    // make a chat panel repeat a sentence.
    const dup = new FakeStreamServer([
      { writes: [retryLine(5) + frame({ id: 1, event: "chunk", data: "a" }), null] },
      {
        writes: [
          // Replays event 1 as well — wrongly.
          frame({ id: 1, event: "chunk", data: "a" }) +
            frame({ id: 2, event: "chunk", data: "b" }) +
            frame({ id: 3, event: "done", data: "{}" }),
        ],
      },
    ]);
    const sink = collect();
    await streamSSE(dup.fetch, URL_, { ...sink, sleep: noSleep, retryMs: 1 });
    expect(sink.events.map((e) => e.id)).toEqual(["1", "2", "3"]);
  });

  it("honours the server's retry: hint for the reconnect delay", async () => {
    const delays: number[] = [];
    const sleep = async (ms: number): Promise<void> => {
      delays.push(ms);
    };
    const server = new FakeStreamServer([
      { writes: [retryLine(750) + frame({ id: 1, event: "chunk", data: "a" }), null] },
      { writes: [frame({ id: 2, event: "done", data: "{}" })] },
    ]);
    await streamSSE(server.fetch, URL_, { sleep, retryMs: 9999 });
    expect(delays).toEqual([750]);
  });

  it("reports each reconnect to the caller so a UI can say so honestly", async () => {
    const server = new LogServer(makeLog(), [60]);
    const seen: { attempt: number; lastEventId: string }[] = [];
    await streamSSE(server.fetch, URL_, {
      sleep: noSleep,
      retryMs: 1,
      onReconnect: ({ attempt, lastEventId }) => seen.push({ attempt, lastEventId }),
    });
    expect(seen).toHaveLength(1);
    expect(seen[0]!.attempt).toBe(1);
    expect(Number(seen[0]!.lastEventId)).toBeGreaterThan(0);
  });

  it("gives up after maxRetries and raises the underlying cause", async () => {
    const server = new FakeStreamServer([
      { writes: [frame({ id: 1, event: "chunk", data: "a" }), null] },
      { writes: [null] },
      { writes: [null] },
    ]);
    await expect(streamSSE(server.fetch, URL_, { sleep: noSleep, retryMs: 1, maxRetries: 2 })).rejects.toMatchObject({
      name: "NexusError",
      reason: NexusReason.Network,
    });
  });

  it("does not resume at all when maxRetries is 0", async () => {
    const server = new FakeStreamServer([{ writes: [frame({ id: 1, event: "chunk", data: "a" }), null] }]);
    await expect(streamSSE(server.fetch, URL_, { sleep: noSleep, maxRetries: 0 })).rejects.toBeInstanceOf(NexusError);
    expect(server.requests).toHaveLength(1);
  });

  it("aborts mid-stream and does not reconnect", async () => {
    const controller = new AbortController();
    const log = makeLog();
    const server = new LogServer(log, []);
    const events: StreamEvent[] = [];

    const promise = streamSSE(server.fetch, URL_, {
      sleep: noSleep,
      signal: controller.signal,
      onEvent: (ev) => {
        events.push(ev);
        if (ev.id === "3") controller.abort();
      },
    });

    await expect(promise).rejects.toBeInstanceOf(NexusAbortError);
    expect(events.map((e) => e.id)).toEqual(["1", "2", "3"]);
    expect(server.requests).toHaveLength(1);
  });

  it("aborts during the reconnect wait", async () => {
    const controller = new AbortController();
    const server = new FakeStreamServer([{ writes: [frame({ id: 1, event: "chunk", data: "a" }), null] }]);
    const sleep = async (): Promise<void> => {
      controller.abort();
    };
    await expect(
      streamSSE(server.fetch, URL_, { sleep, retryMs: 1, signal: controller.signal }),
    ).rejects.toBeInstanceOf(NexusAbortError);
    expect(server.requests).toHaveLength(1);
  });

  it("does not resume a terminal denial", async () => {
    // A gateway denial is 403 + machine-readable code and is TERMINAL: retrying
    // it burns budget on an answer that cannot change.
    const fetchImpl = vi.fn(
      async () =>
        new Response(JSON.stringify({ error: { type: "nexus_gateway_denied", code: "budget_exceeded", message: "cap" } }), {
          status: 403,
          headers: { "X-Nexus-Denied": "budget_exceeded", "X-Nexus-Retryable": "false" },
        }),
    );
    await expect(streamSSE(fetchImpl, URL_, { sleep: noSleep, retryMs: 1 })).rejects.toMatchObject({
      reason: NexusReason.BudgetExceeded,
      retryable: false,
    });
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it("does not resume a 404: there is no live segment to attach to", async () => {
    const fetchImpl = vi.fn(async () => new Response("no live stream for this run: read /api/workflow-runs/x", { status: 404 }));
    await expect(streamSSE(fetchImpl, URL_, { sleep: noSleep, retryMs: 1 })).rejects.toMatchObject({
      reason: NexusReason.NoLiveStream,
    });
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it("retries a transient 503 and then completes", async () => {
    let n = 0;
    const fetchImpl = async (): Promise<Response> => {
      n++;
      if (n === 1) return new Response("workflow engine not configured", { status: 503 });
      return new Response(frame({ id: 1, event: "done", data: "{}" }), { status: 200 });
    };
    const result = await streamSSE(fetchImpl, URL_, { sleep: noSleep, retryMs: 1 });
    expect(result.completed).toBe(true);
    expect(n).toBe(2);
  });

  it("routes chunk / status / done to their handlers", async () => {
    const server = new LogServer(
      [
        { id: 1, event: "status", data: "running" },
        { id: 2, event: "chunk", data: "hello " },
        { id: 3, event: "chunk", data: "world" },
        { id: 4, event: "done", data: '{"status":"succeeded"}' },
      ],
      [],
    );
    let text = "";
    const statuses: string[] = [];
    let done = "";
    await streamSSE(server.fetch, URL_, {
      sleep: noSleep,
      onChunk: (t) => (text += t),
      onStatus: (t) => statuses.push(t),
      onDone: (d) => (done = d),
    });
    expect(text).toBe("hello world");
    expect(statuses).toEqual(["running"]);
    expect(JSON.parse(done).status).toBe("succeeded");
  });

  it("sends the caller's headers, including auth, on every reconnect", async () => {
    const server = new LogServer(makeLog(), [60]);
    await streamSSE(server.fetch, URL_, {
      sleep: noSleep,
      retryMs: 1,
      headers: { Authorization: "Bearer YOUR_TOKEN_HERE" },
    });
    expect(server.requests).toHaveLength(2);
    for (const r of server.requests) expect(r.authorization).toBe("Bearer YOUR_TOKEN_HERE");
  });

  it("uses a response the caller already has as the first connection", async () => {
    // This is the POST-then-stream shape: POST /api/agents/{name}/runs returns
    // the SSE body itself, and resume must NOT re-POST (that would start a
    // second run) — it reconnects with GET on the run's stream url.
    const first = new Response(retryLine(5) + frame({ id: 1, event: "chunk", data: "a" }), { status: 200 });
    const server = new FakeStreamServer([{ writes: [frame({ id: 2, event: "done", data: "{}" })] }]);
    const sink = collect();
    const result = await streamSSE(server.fetch, URL_, {
      ...sink,
      sleep: noSleep,
      retryMs: 1,
      firstResponse: first,
    });
    expect(result.completed).toBe(true);
    expect(sink.events.map((e) => e.id)).toEqual(["1", "2"]);
    expect(server.requests).toHaveLength(1);
    expect(server.requests[0]!.method).toBe("GET");
    expect(server.requests[0]!.lastEventId).toBe("1");
  });

  it("survives a byte-level split inside a multi-byte character", async () => {
    // LogServer emits one byte at a time, so the em dash and the emoji in the
    // log are split across reads; TextDecoder must be used in streaming mode.
    const log: FakeEvent[] = [
      { id: 1, event: "chunk", data: "— 😀 ünïcödé" },
      { id: 2, event: "done", data: "{}" },
    ];
    const sink = collect();
    await streamSSE(new LogServer(log, []).fetch, URL_, { ...sink, sleep: noSleep });
    expect(sink.events[0]!.data).toBe("— 😀 ünïcödé");
  });

  it("does not treat a heartbeat-only connection as progress", async () => {
    const server = new FakeStreamServer([
      { writes: [retryLine(5) + HEARTBEAT + HEARTBEAT, null] },
      { writes: [frame({ id: 1, event: "done", data: "{}" })] },
    ]);
    const sink = collect();
    const result = await streamSSE(server.fetch, URL_, { ...sink, sleep: noSleep, retryMs: 1 });
    expect(result.completed).toBe(true);
    // No cursor was established, so the reconnect asks from the beginning.
    expect(server.requests[1]!.lastEventId).toBeNull();
    expect(sink.events.map((e) => e.id)).toEqual(["1"]);
  });
});
