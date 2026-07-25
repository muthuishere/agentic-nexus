/**
 * @agentic-nexus/client — the TypeScript client for the agentic-nexus platform.
 *
 * The embedded dashboard (`web/`) is this package's first consumer, which is how
 * the SDK stays honest: anything the UI can do, the SDK can do, because the UI
 * has no other way to reach the platform.
 *
 *   import { NexusClient } from "@agentic-nexus/client";
 *
 *   const nexus = new NexusClient({ baseUrl: "http://127.0.0.1:8080", token: "YOUR_TOKEN_HERE" });
 *   const agents = await nexus.agents.list();
 *
 *   await nexus.agents.run("support", { prompt: "how do I reset my password?" }, {
 *     onChunk: (text) => process.stdout.write(text),
 *     onDone:  (raw)  => console.log(JSON.parse(raw).verdict),
 *   });
 */

export { NexusClient, parsePrometheus } from "./client.js";
export type { NexusClientOptions } from "./client.js";

export {
  NexusError,
  NexusAbortError,
  NexusReason,
  reasonFromText,
  errorFromResponse,
  networkError,
} from "./errors.js";
export type { NexusReasonValue, NexusErrorInit } from "./errors.js";

export { streamSSE } from "./stream.js";
export type { FetchLike, StreamEvent, StreamHandlers, StreamOptions, StreamResult } from "./stream.js";

export { SSEDecoder } from "./sse.js";
export type { SSEFrame } from "./sse.js";

export { formatBurn, isEditable } from "./agents.js";

export {
  GROUNDED_GATE_SCORER,
  explainVerdict,
  flaggedClaims,
  gateScore,
  stripGateAnnotation,
} from "./grounding.js";
export type { VerdictExplanation } from "./grounding.js";

export type * from "./types.js";
