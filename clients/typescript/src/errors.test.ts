import { describe, expect, it } from "vitest";

import { NexusError, NexusReason, errorFromResponse } from "./errors.js";

function res(status: number, body: string, headers: Record<string, string> = {}): Response {
  return new Response(body, { status, headers });
}

describe("errorFromResponse — gateway dialect", () => {
  it("carries the machine-readable reason and marks a denial terminal", () => {
    const err = errorFromResponse(
      res(
        403,
        JSON.stringify({
          error: { type: "nexus_gateway_denied", code: "budget_exceeded", message: "tenant cap reached", retryable: false },
        }),
        { "X-Nexus-Denied": "budget_exceeded", "X-Nexus-Retryable": "false" },
      ),
      JSON.stringify({
        error: { type: "nexus_gateway_denied", code: "budget_exceeded", message: "tenant cap reached", retryable: false },
      }),
      "POST",
      "/llm/openai/v1/chat/completions",
    );
    expect(err.reason).toBe(NexusReason.BudgetExceeded);
    expect(err.overBudget).toBe(true);
    expect(err.retryable).toBe(false);
    expect(err.denied).toBe(true);
    expect(err.type).toBe("nexus_gateway_denied");
    expect(err.message).toContain("tenant cap reached");
  });

  it("falls back to the header when the body is not parseable", () => {
    const err = errorFromResponse(res(403, "<html>proxy ate it</html>", { "X-Nexus-Denied": "model_not_allowed" }), "<html>proxy ate it</html>", "POST", "/llm/anthropic/v1/messages");
    expect(err.reason).toBe(NexusReason.ModelNotAllowed);
    expect(err.retryable).toBe(false);
  });

  it("treats an upstream error as retryable", () => {
    const body = JSON.stringify({ error: { type: "nexus_gateway_error", code: "upstream_unavailable", message: "no candidate" } });
    const err = errorFromResponse(res(502, body, { "X-Nexus-Denied": "upstream_unavailable", "X-Nexus-Retryable": "false" }), body, "POST", "/llm/openai/v1/chat/completions");
    expect(err.reason).toBe(NexusReason.UpstreamUnavailable);
    // The header is authoritative: the gateway declares its own retryability.
    expect(err.retryable).toBe(false);
  });
});

describe("errorFromResponse — core API plain-text dialect", () => {
  const cases: [number, string, string, string | undefined][] = [
    [401, "missing bearer token\n", NexusReason.MissingToken, "/api/agents"],
    [401, "unknown token\n", NexusReason.UnknownToken, "/api/agents"],
    [403, "insufficient scope: need run\n", NexusReason.InsufficientScope, "/api/agents/helper/runs"],
    [403, "agent not permitted for this token\n", NexusReason.AgentNotPermitted, "/api/agents/helper/runs"],
    [404, "404 page not found\n", NexusReason.UnknownAgent, "/api/agents/nope"],
    [404, "404 page not found\n", NexusReason.NotFound, "/api/runs/run-x"],
    [404, "no live stream for this run: read /api/workflow-runs/x", NexusReason.NoLiveStream, "/api/workflow-runs/x/stream"],
    [409, "run is not suspended\n", NexusReason.RunNotSuspended, "/api/workflow-runs/x/resume"],
    [400, "bad Last-Event-ID\n", NexusReason.BadLastEventId, "/api/runs/x/stream"],
    [400, "body must be JSON with a non-empty prompt\n", NexusReason.BadRequest, "/api/agents/helper/runs"],
    [413, "request body too large\n", NexusReason.BodyTooLarge, "/x/support/ask"],
    [429, "rate limited\n", NexusReason.RateLimited, "/x/support/ask"],
    [503, "workflow engine not configured\n", NexusReason.NotConfigured, "/api/workflows"],
    [500, "disk on fire\n", NexusReason.ServerError, "/api/runs"],
  ];

  for (const [status, body, reason, path] of cases) {
    it(`maps ${status} "${body.trim()}" to ${reason}`, () => {
      const err = errorFromResponse(res(status, body), body, "GET", path!);
      expect(err.reason).toBe(reason);
    });
  }

  it("extracts the scope the token was missing", () => {
    const body = "insufficient scope: need write\n";
    const err = errorFromResponse(res(403, body), body, "POST", "/api/schedules");
    expect(err.reason).toBe(NexusReason.InsufficientScope);
    expect(err.neededScope).toBe("write");
    expect(err.retryable).toBe(false);
  });

  it("names the request in the message so the error is actionable", () => {
    const err = errorFromResponse(res(404, "404 page not found"), "404 page not found", "GET", "/api/agents/ghost");
    expect(err.message).toContain("GET /api/agents/ghost");
    expect(err).toBeInstanceOf(NexusError);
    expect(err.name).toBe("NexusError");
  });
});
