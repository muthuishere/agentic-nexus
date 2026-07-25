import { describe, expect, it } from "vitest";

import { SSEDecoder } from "./sse.js";

/** Feeds text to a decoder one character at a time and collects every frame. */
function drip(text: string): ReturnType<SSEDecoder["push"]> {
  const d = new SSEDecoder();
  const frames = [];
  for (const ch of text) frames.push(...d.push(ch));
  return frames;
}

describe("SSEDecoder", () => {
  it("decodes the exact framing internal/stream writes", () => {
    const frames = drip("id: 1\nevent: chunk\ndata: hello\n\n");
    expect(frames).toEqual([{ id: "1", event: "chunk", data: "hello" }]);
  });

  it("rejoins one data: line per payload line with newlines", () => {
    // stream.WriteSSE splits a multi-line payload across data: lines; a client
    // that does not rejoin them silently truncates every stack trace.
    const frames = drip("id: 4\nevent: status\ndata: failed: boom\ndata:   at x\ndata: \ndata: tail\n\n");
    expect(frames).toHaveLength(1);
    expect(frames[0]!.data).toBe("failed: boom\n  at x\n\ntail");
  });

  it("ignores comment heartbeats without disturbing the id cursor", () => {
    const d = new SSEDecoder();
    const first = d.push("id: 7\nevent: chunk\ndata: a\n\n");
    expect(first).toHaveLength(1);
    const beat = d.push(": heartbeat\n\n");
    expect(beat).toEqual([]);
    expect(d.lastEventId).toBe("7");
    const second = d.push("id: 8\nevent: chunk\ndata: b\n\n");
    expect(second).toEqual([{ id: "8", event: "chunk", data: "b" }]);
  });

  it("surfaces the retry: hint without emitting a bogus event", () => {
    const frames = drip("retry: 2000\n\nid: 1\nevent: status\ndata: running\n\n");
    expect(frames).toHaveLength(2);
    expect(frames[0]).toEqual({ event: "", data: "", retry: 2000 });
    expect(frames[1]).toMatchObject({ id: "1", event: "status", data: "running" });
  });

  it("does not report an id on a frame that carried none", () => {
    // Otherwise a de-duplicating consumer mistakes the frame for a replay of the
    // previous one and drops it.
    const frames = drip("id: 3\nevent: chunk\ndata: a\n\nevent: chunk\ndata: b\n\n");
    expect(frames[0]!.id).toBe("3");
    expect(frames[1]!.id).toBeUndefined();
  });

  it("accepts CRLF line endings, split at every byte", () => {
    expect(drip("id: 1\r\nevent: chunk\r\ndata: x\r\n\r\n")).toEqual([{ id: "1", event: "chunk", data: "x" }]);
  });

  it("accepts bare CR line endings once the byte after the CR arrives", () => {
    // A trailing CR is held back on purpose: it may be the first half of a CRLF
    // that has not been received yet, and guessing would split one line into two.
    // So a bare-CR frame is decoded as soon as ANY following byte lands — which
    // is always true in a live stream, and is why the frame here needs a next
    // line for the terminator to resolve. The platform sends LF.
    const d = new SSEDecoder();
    expect(d.push("id: 2\revent: chunk\rdata: y\r\r")).toEqual([]);
    expect(d.push("id: 3\n")).toEqual([{ id: "2", event: "chunk", data: "y" }]);
  });

  it("treats a value with no leading space and an empty value correctly", () => {
    expect(drip("id:9\nevent:chunk\ndata:z\n\n")).toEqual([{ id: "9", event: "chunk", data: "z" }]);
    expect(drip("id: 10\nevent: chunk\ndata:\n\n")).toEqual([{ id: "10", event: "chunk", data: "" }]);
  });

  it("reports a half-received frame as pending rather than dispatching it", () => {
    const d = new SSEDecoder();
    expect(d.push("id: 5\nevent: chunk\ndata: half")).toEqual([]);
    expect(d.pending).toBe(true);
  });
});
