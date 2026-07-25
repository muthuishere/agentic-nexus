/**
 * Incremental SSE decoder.
 *
 * It is deliberately its own unit, with no transport in it, because the two
 * things that go wrong in SSE clients are both parser bugs:
 *
 *  1. **Comment lines.** The platform sends `: heartbeat` every 15s to keep
 *     proxies from closing an idle stream (`stream.WriteComment`). A conformant
 *     client MUST ignore them — and crucially must NOT let them disturb the
 *     `Last-Event-ID` cursor, because they carry no id.
 *  2. **Multi-line payloads.** `stream.WriteSSE` emits one `data:` line per line
 *     of payload (a raw newline would end the field, and a blank line would end
 *     the event). The client has to rejoin them with "\n" or every multi-line
 *     answer — an error with a stack, a formatted answer — arrives truncated.
 *
 * Framing rules follow the WHATWG event-stream grammar: LF / CR / CRLF line
 * ends, an optional single space after the colon, a blank line dispatches.
 */

export interface SSEFrame {
  /** The `id:` field, when the frame carried one. */
  id?: string;
  /** The `event:` field; the platform sends `chunk` | `status` | `done`. */
  event: string;
  /** All `data:` lines of the frame, rejoined with "\n". */
  data: string;
  /** The `retry:` reconnect hint in ms, when this block carried one. */
  retry?: number;
}

export class SSEDecoder {
  private buf = "";
  private data: string[] = [];
  private event = "";
  /** The `id:` of the block being assembled (reset on every dispatch). */
  private id: string | undefined;
  /** The persistent last-event-id cursor, per the event-stream spec. */
  private lastId = "";
  private retry: number | undefined;
  /** Whether the current block carried a dispatchable field. */
  private dirty = false;

  /**
   * push feeds a decoded text chunk and returns every frame it completed. A
   * partial line is retained for the next push.
   */
  push(chunk: string): SSEFrame[] {
    this.buf += chunk;
    const out: SSEFrame[] = [];
    // Split on any line terminator, keeping a trailing partial line in the
    // buffer. A lone trailing "\r" is also partial: it may be the first half of
    // a CRLF that has not arrived yet.
    let start = 0;
    for (let i = 0; i < this.buf.length; i++) {
      const c = this.buf[i];
      if (c !== "\n" && c !== "\r") continue;
      if (c === "\r" && i === this.buf.length - 1) break; // maybe CRLF, wait
      const line = this.buf.slice(start, i);
      if (c === "\r" && this.buf[i + 1] === "\n") i++;
      start = i + 1;
      const frame = this.line(line);
      if (frame) out.push(frame);
    }
    this.buf = this.buf.slice(start);
    return out;
  }

  /** flush completes a frame left unterminated by a closed connection. */
  flush(): SSEFrame[] {
    const out: SSEFrame[] = [];
    if (this.buf.length > 0) {
      const frame = this.line(this.buf);
      this.buf = "";
      if (frame) out.push(frame);
    }
    return out;
  }

  /** Whether a partially-received frame is pending (a torn stream mid-event). */
  get pending(): boolean {
    return this.dirty || this.buf.length > 0;
  }

  /**
   * The last event id seen, "" if none. It survives comment and retry blocks,
   * which is what makes it a safe `Last-Event-ID` on reconnect.
   */
  get lastEventId(): string {
    return this.lastId;
  }

  private line(line: string): SSEFrame | undefined {
    if (line === "") return this.dispatch();
    if (line.startsWith(":")) {
      // Comment (the heartbeat). Ignored entirely: it neither dispatches nor
      // touches the id cursor.
      return undefined;
    }
    const colon = line.indexOf(":");
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? "" : line.slice(colon + 1);
    if (value.startsWith(" ")) value = value.slice(1);

    switch (field) {
      case "data":
        this.data.push(value);
        this.dirty = true;
        break;
      case "event":
        this.event = value;
        this.dirty = true;
        break;
      case "id":
        // Per spec an id containing NUL is ignored. The platform's ids are
        // decimal integers.
        if (!value.includes("\u0000")) {
          this.id = value;
          this.lastId = value;
          this.dirty = true;
        }
        break;
      case "retry": {
        const ms = Number(value);
        if (Number.isFinite(ms) && ms >= 0 && /^\d+$/.test(value.trim())) this.retry = ms;
        break;
      }
      default:
        // Unknown field: ignored, per spec.
        break;
    }
    return undefined;
  }

  private dispatch(): SSEFrame | undefined {
    const retry = this.retry;
    this.retry = undefined;
    if (!this.dirty) {
      // A blank line after a comment-only or retry-only block. The retry hint
      // still has to reach the caller, so it rides on a frame with no event.
      if (retry !== undefined) return { event: "", data: "", retry };
      return undefined;
    }
    const frame: SSEFrame = {
      event: this.event,
      data: this.data.join("\n"),
    };
    if (this.id !== undefined) frame.id = this.id;
    if (retry !== undefined) frame.retry = retry;
    this.data = [];
    this.event = "";
    // `frame.id` is per-block, so a frame that carried no `id:` reports none and
    // a de-duplicating consumer cannot mistake it for a replay of the previous
    // one. The PERSISTENT cursor lives in `lastEventId`, per the spec.
    this.id = undefined;
    this.dirty = false;
    return frame;
  }
}
