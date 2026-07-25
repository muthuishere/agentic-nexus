import { describe, expect, it, vi } from "vitest";

import { NexusClient, parsePrometheus } from "./client.js";
import { NexusReason } from "./errors.js";
import { frame, retryLine } from "./testing/sse-server.js";

interface Recorded {
  url: string;
  method: string;
  headers: Headers;
  body?: string;
}

/** A fetch stub that records calls and answers from a route table. */
function stub(routes: Record<string, () => Response>) {
  const calls: Recorded[] = [];
  const fetchImpl = async (url: string, init?: RequestInit): Promise<Response> => {
    calls.push({
      url,
      method: init?.method ?? "GET",
      headers: new Headers(init?.headers as HeadersInit),
      body: typeof init?.body === "string" ? init.body : undefined,
    });
    const path = url.replace("http://nexus.test", "");
    const key = `${init?.method ?? "GET"} ${path}`;
    const handler = routes[key] ?? routes[key.split("?")[0]!];
    if (!handler) return new Response("404 page not found", { status: 404 });
    return handler();
  };
  return { calls, fetchImpl };
}

const json = (v: unknown, status = 200): Response =>
  new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

function client(fetchImpl: ReturnType<typeof stub>["fetchImpl"], token = "YOUR_TOKEN_HERE"): NexusClient {
  return new NexusClient({ baseUrl: "http://nexus.test", token, fetch: fetchImpl });
}

describe("NexusClient", () => {
  it("sends the token as a bearer header and never in the url", async () => {
    const { calls, fetchImpl } = stub({ "GET /api/agents": () => json({ agents: [] }) });
    await client(fetchImpl).agents.list();
    expect(calls[0]!.headers.get("Authorization")).toBe("Bearer YOUR_TOKEN_HERE");
    expect(calls[0]!.url).toBe("http://nexus.test/api/agents");
    expect(calls[0]!.url).not.toContain("YOUR_TOKEN_HERE");
  });

  it("omits the Authorization header entirely in dev mode", async () => {
    const { calls, fetchImpl } = stub({ "GET /api/agents": () => json({ agents: [] }) });
    const c = new NexusClient({ baseUrl: "http://nexus.test", fetch: fetchImpl });
    expect(c.hasToken()).toBe(false);
    await c.agents.list();
    expect(calls[0]!.headers.has("Authorization")).toBe(false);
  });

  it("lists agents", async () => {
    const { fetchImpl } = stub({
      "GET /api/agents": () => json({ agents: [{ name: "helper", does: "helps people", grounding: ["docs"] }] }),
    });
    const agents = await client(fetchImpl).agents.list();
    expect(agents).toEqual([{ name: "helper", does: "helps people", grounding: ["docs"] }]);
  });

  it("tolerates a null collection rather than throwing", async () => {
    const { fetchImpl } = stub({ "GET /api/runs": () => json({ runs: null }) });
    await expect(client(fetchImpl).runs.list()).resolves.toEqual([]);
  });

  it("builds run filters as query params and drops empty ones", async () => {
    const { calls, fetchImpl } = stub({ "GET /api/runs": () => json({ runs: [] }) });
    await client(fetchImpl).runs.list({ agent: "helper", status: "" });
    expect(calls[0]!.url).toBe("http://nexus.test/api/runs?agent=helper");
  });

  it("reads a run with its scores", async () => {
    const { fetchImpl } = stub({
      "GET /api/runs/run-1": () =>
        json({
          run: { id: "run-1", agent: "helper", verdict: "unsupported", status: "succeeded" },
          scores: [{ run_id: "run-1", scorer: "grounded-gate", verdict: "unsupported", reason: "unsupported claims: a | b" }],
        }),
    });
    const detail = await client(fetchImpl).runs.get("run-1");
    expect(detail.run.verdict).toBe("unsupported");
    expect(detail.scores).toHaveLength(1);
  });

  it("creates and deletes a schedule", async () => {
    const { calls, fetchImpl } = stub({
      "POST /api/schedules": () => json({ id: 7 }, 201),
      "DELETE /api/schedules/7": () => json({ deleted: 7 }),
    });
    const c = client(fetchImpl);
    const created = await c.schedules.create({ agent: "helper", cron: "0 9 * * *", prompt: "daily" });
    expect(created.id).toBe(7);
    expect(JSON.parse(calls[0]!.body!)).toEqual({ agent: "helper", cron: "0 9 * * *", prompt: "daily" });
    await expect(c.schedules.delete(7)).resolves.toEqual({ deleted: 7 });
  });

  it("resumes a suspended workflow run with the awaited event", async () => {
    const { calls, fetchImpl } = stub({
      "POST /api/workflow-runs/wr-1/resume": () =>
        json({ run_id: "wr-1", status: "resuming", stream: "/api/workflow-runs/wr-1/stream" }, 202),
    });
    const out = await client(fetchImpl).workflowRuns.resume("wr-1", "approval", { ok: true });
    expect(out.status).toBe("resuming");
    expect(JSON.parse(calls[0]!.body!)).toEqual({ event: "approval", payload: { ok: true } });
  });

  it("surfaces a 409 resume as run_not_suspended, not a bare status", async () => {
    const { fetchImpl } = stub({
      "POST /api/workflow-runs/wr-1/resume": () => new Response("run is not suspended\n", { status: 409 }),
    });
    await expect(client(fetchImpl).workflowRuns.resume("wr-1", "approval")).rejects.toMatchObject({
      reason: NexusReason.RunNotSuspended,
      retryable: false,
    });
  });

  it("treats a missing /api/capabilities as an older server, not an error", async () => {
    const { fetchImpl } = stub({});
    await expect(client(fetchImpl).capabilities()).resolves.toEqual({});
  });

  it("propagates an auth failure from /api/capabilities instead of degrading", async () => {
    // The route is read-scoped: 401 means "not authenticated", which must never
    // be mistaken for "this server has no features".
    const { fetchImpl } = stub({ "GET /api/capabilities": () => new Response("missing bearer token\n", { status: 401 }) });
    await expect(client(fetchImpl).capabilities()).rejects.toMatchObject({ reason: NexusReason.MissingToken });
  });

  it("reads the committed capabilities shape", async () => {
    const { fetchImpl } = stub({
      "GET /api/capabilities": () =>
        json({
          mode: "fleet",
          version: "1.2.3",
          dev_mode: false,
          features: { agents: true, workflows: true, hub: true, fleet: true, dashboard_bundle: false },
          routes: ["/api/capabilities"],
          reserved_prefixes: ["/api", "/runs", "/fleet"],
        }),
    });
    const caps = await client(fetchImpl).capabilities();
    expect(caps.mode).toBe("fleet");
    expect(caps.features?.fleet).toBe(true);
    expect(caps.features?.dashboard_bundle).toBe(false);
    expect(caps.reserved_prefixes).toContain("/runs");
  });

  it("reads the fleet", async () => {
    const { fetchImpl } = stub({
      "GET /fleet": () =>
        json({ generated_at: "2026-07-25T00:00:00Z", liveness_window_seconds: 90, nodes: [{ name: "n1", live: true, agents: [], recent_runs: [] }] }),
    });
    const fleet = await client(fetchImpl).fleet.get();
    expect(fleet.nodes[0]!.name).toBe("n1");
  });

  it("streams a run started by POST and reconnects on the run's stream url", async () => {
    // The critical wiring: the POST returns the SSE body and X-Run-ID, and a
    // resume is a GET on /api/runs/{id}/stream — never a repeat of the POST,
    // which would start (and bill) a second run.
    const postBody = retryLine(5) + frame({ id: 1, event: "status", data: "running" }) + frame({ id: 2, event: "chunk", data: "hi" });
    let n = 0;
    const fetchImpl = vi.fn(async (url: string, init?: RequestInit): Promise<Response> => {
      n++;
      if (n === 1) {
        expect(init?.method).toBe("POST");
        // A body that stops before `done`: the connection dropped.
        return new Response(postBody, { status: 200, headers: { "X-Run-ID": "run-42" } });
      }
      expect(url).toBe("http://nexus.test/api/runs/run-42/stream");
      expect(init?.method).toBe("GET");
      expect(new Headers(init?.headers as HeadersInit).get("Last-Event-ID")).toBe("2");
      return new Response(frame({ id: 3, event: "done", data: '{"verdict":"supported"}' }), { status: 200 });
    });

    let text = "";
    const result = await client(fetchImpl).agents.run(
      "helper",
      { prompt: "hello" },
      { sleep: async () => {}, retryMs: 1, onChunk: (t) => (text += t) },
    );
    expect(result.runId).toBe("run-42");
    expect(result.completed).toBe(true);
    expect(result.reconnects).toBe(1);
    expect(text).toBe("hi");
  });

  it("does not attempt resume when the server sent no X-Run-ID", async () => {
    const fetchImpl = vi.fn(async () => new Response(frame({ id: 1, event: "chunk", data: "a" }), { status: 200 }));
    await expect(
      client(fetchImpl).agents.run("helper", { prompt: "x" }, { sleep: async () => {} }),
    ).rejects.toMatchObject({ reason: NexusReason.Network });
    expect(fetchImpl).toHaveBeenCalledTimes(1);
  });

  it("raises a typed error when starting a run on an unknown agent", async () => {
    const { fetchImpl } = stub({});
    await expect(client(fetchImpl).agents.run("ghost", { prompt: "x" })).rejects.toMatchObject({
      reason: NexusReason.UnknownAgent,
    });
  });
});

describe("parsePrometheus", () => {
  it("parses the exposition internal/obs renders", () => {
    const page = [
      "# HELP nexus_llm_tokens_total Total LLM tokens, by direction.",
      "# TYPE nexus_llm_tokens_total counter",
      'nexus_llm_tokens_total{agent="helper",model="gpt-4o-mini",type="prompt"} 120',
      'nexus_llm_tokens_total{agent="helper",model="gpt-4o-mini",type="completion"} 45',
      "# TYPE nexus_runs_total counter",
      'nexus_runs_total{agent="helper",tenant="acme",token_id="t1",node=""} 3',
      "",
    ].join("\n");
    const series = parsePrometheus(page);
    expect(series).toHaveLength(3);
    expect(series[0]).toEqual({
      name: "nexus_llm_tokens_total",
      labels: { agent: "helper", model: "gpt-4o-mini", type: "prompt" },
      value: 120,
    });
    expect(series[2]!.labels.node).toBe("");
  });

  it("ignores comments and blank lines and survives a label value with a comma", () => {
    const series = parsePrometheus('nexus_tool_calls_total{agent="a",tool="grep,rg",source="x",is_error="false"} 2\n');
    expect(series[0]!.labels.tool).toBe("grep,rg");
    expect(series[0]!.value).toBe(2);
  });
});
