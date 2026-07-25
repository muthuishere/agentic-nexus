/**
 * Tests for the cost-ledger and agent-write surfaces.
 *
 * The assertions worth having here are about the things a client gets QUIETLY
 * wrong: a zero cost that is real rather than missing, a total that must not be
 * recomputed from a truncated page of rows, an `unchanged: true` write that is a
 * success, and the two different 409s that mean opposite things to a user.
 */

import { describe, expect, it } from "vitest";

import { NexusClient } from "./client.js";
import { NexusReason, errorFromResponse } from "./errors.js";
import { formatBurn, isEditable } from "./agents.js";

interface Recorded {
  url: string;
  method: string;
  body?: string;
}

function stub(routes: Record<string, () => Response>) {
  const calls: Recorded[] = [];
  const fetchImpl = async (url: string, init?: RequestInit): Promise<Response> => {
    calls.push({ url, method: init?.method ?? "GET", body: typeof init?.body === "string" ? init.body : undefined });
    const path = url.replace("http://nexus.test", "");
    const handler = routes[`${init?.method ?? "GET"} ${path}`] ?? routes[`${init?.method ?? "GET"} ${path.split("?")[0]}`];
    return handler ? handler() : new Response("404 page not found", { status: 404 });
  };
  return { calls, fetchImpl };
}

const json = (v: unknown, status = 200): Response =>
  new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

const client = (fetchImpl: ReturnType<typeof stub>["fetchImpl"]): NexusClient =>
  new NexusClient({ baseUrl: "http://nexus.test", token: "YOUR_TOKEN_HERE", fetch: fetchImpl });

describe("cost.list", () => {
  const payload = {
    total: { calls: 500, prompt_tokens: 1000, completion_tokens: 300, total_tokens: 1300, cost_usd: 4.25 },
    entries: [
      { id: 2, agent: "helper", model: "gpt-4o-mini", prompt_tokens: 10, completion_tokens: 3, total_tokens: 13, cost_usd: 0.0001, at: "2026-07-25T10:00:00Z" },
      { id: 1, agent: "helper", model: "local-llama", prompt_tokens: 10, completion_tokens: 3, total_tokens: 13, cost_usd: 0, at: "2026-07-25T09:00:00Z" },
    ],
    filter: { limit: 100, tenant: "acme" },
  };

  it("keeps the server's total, which covers the whole slice", async () => {
    const { fetchImpl } = stub({ "GET /api/cost": () => json(payload) });
    const res = await client(fetchImpl).cost.list();
    // 500 calls summarised by 2 returned rows: re-adding the rows would report
    // $0.0001 instead of $4.25. The total is the server's answer, not a derived one.
    expect(res.total.cost_usd).toBe(4.25);
    expect(res.total.calls).toBe(500);
    expect(res.entries).toHaveLength(2);
  });

  it("preserves a genuine zero cost for an unpriced model", async () => {
    const { fetchImpl } = stub({ "GET /api/cost": () => json(payload) });
    const res = await client(fetchImpl).cost.list();
    const unpriced = res.entries.find((e) => e.model === "local-llama")!;
    expect(unpriced.cost_usd).toBe(0);
    // The row exists: "we spent nothing on this call" is an answer, not a gap.
    expect(unpriced.total_tokens).toBe(13);
  });

  it("echoes back the tenant the server imposed", async () => {
    const { fetchImpl } = stub({ "GET /api/cost": () => json(payload) });
    expect((await client(fetchImpl).cost.list()).filter.tenant).toBe("acme");
  });

  it("sends every filter parameter and omits the empty ones", async () => {
    const { calls, fetchImpl } = stub({ "GET /api/cost": () => json(payload) });
    await client(fetchImpl).cost.list({
      agent: "helper",
      model: "gpt-4o-mini",
      token: "t1",
      node: "n1",
      run: "run-1",
      since: "2026-07-01T00:00:00Z",
      until: "2026-07-31T00:00:00Z",
      limit: 250,
      tenant: "",
    });
    const url = new URL(calls[0]!.url);
    const params: Record<string, string> = {};
    url.searchParams.forEach((v, k) => (params[k] = v));
    expect(params).toEqual({
      agent: "helper",
      model: "gpt-4o-mini",
      token: "t1",
      node: "n1",
      run: "run-1",
      since: "2026-07-01T00:00:00Z",
      until: "2026-07-31T00:00:00Z",
      limit: "250",
    });
    expect(url.searchParams.has("tenant")).toBe(false);
  });
});

describe("cost.by", () => {
  it("groups by a dimension and reports the canonical name", async () => {
    const { calls, fetchImpl } = stub({
      "GET /api/cost/by/token": () =>
        json({
          // `token` is the friendly spelling; the server answers with the column.
          dimension: "token_id",
          groups: [{ key: "t1", calls: 3, prompt_tokens: 9, completion_tokens: 3, total_tokens: 12, cost_usd: 1.5 }],
          total: { calls: 3, prompt_tokens: 9, completion_tokens: 3, total_tokens: 12, cost_usd: 1.5 },
          filter: { limit: 100 },
        }),
    });
    const res = await client(fetchImpl).cost.by("token");
    expect(calls[0]!.url).toBe("http://nexus.test/api/cost/by/token");
    expect(res.dimension).toBe("token_id");
    expect(res.groups[0]!.key).toBe("t1");
    // The groups must sum to the total — that is the reconciliation guarantee.
    expect(res.groups.reduce((a, g) => a + g.cost_usd, 0)).toBeCloseTo(res.total.cost_usd);
  });

  it("surfaces an unknown dimension as a 400, not a silent empty result", async () => {
    const { fetchImpl } = stub({});
    await expect(client(fetchImpl).cost.by("nonsense" as "agent")).rejects.toMatchObject({
      reason: NexusReason.NotFound,
    });
  });
});

describe("cost.budgets", () => {
  it("returns the counters with burn and the exceeded flag", async () => {
    const { fetchImpl } = stub({
      "GET /api/cost/budgets": () =>
        json({
          budgets: [
            {
              scope: "token",
              subject: "t1",
              limit_usd: 10,
              window: 3_600_000_000_000,
              window_start: "2026-07-25T09:00:00Z",
              spent_usd: 2.5,
              prompt_tokens: 1,
              completion_tokens: 1,
              calls: 4,
              updated_at: "2026-07-25T09:30:00Z",
              exceeded: false,
              burn: 0.25,
              window_seconds: 3600,
            },
          ],
        }),
    });
    const budgets = await client(fetchImpl).cost.budgets();
    expect(budgets[0]!.burn).toBe(0.25);
    expect(budgets[0]!.exceeded).toBe(false);
    expect(budgets[0]!.window_seconds).toBe(3600);
  });

  it("tolerates an absent list", async () => {
    const { fetchImpl } = stub({ "GET /api/cost/budgets": () => json({ budgets: null }) });
    await expect(client(fetchImpl).cost.budgets()).resolves.toEqual([]);
  });
});

describe("formatBurn", () => {
  it("renders a limited counter as a percentage", () => {
    expect(formatBurn({ limit_usd: 10, burn: 0.25 })).toBe("25%");
    expect(formatBurn({ limit_usd: 10, burn: 1 })).toBe("100%");
  });

  it("does not render an unlimited counter as 0%", () => {
    // "0%" would read as "nothing spent" on a counter that has no limit at all.
    expect(formatBurn({ limit_usd: 0, burn: 0 })).toBe("no limit");
  });
});

describe("agents.create / agents.update", () => {
  const manifest = "managed: ui\ndoes: helps\n";

  it("creates a folder and reports the diff and commit", async () => {
    const { calls, fetchImpl } = stub({
      "POST /api/agents": () =>
        json(
          {
            name: "helper",
            path: "/p/agents/helper/agent.yaml",
            diff: "+does: helps",
            commit: "abc123",
            applied_at: "2026-07-25T10:00:00Z",
            discovered: true,
            agent: { name: "helper", does: "helps", editable: true, managed: "ui" },
          },
          201,
        ),
    });
    const res = await client(fetchImpl).agents.create({ name: "helper", manifest });
    expect(JSON.parse(calls[0]!.body!)).toEqual({ name: "helper", manifest });
    expect(res.discovered).toBe(true);
    expect(res.diff).toContain("does: helps");
    expect(res.agent?.editable).toBe(true);
  });

  it("treats unchanged: true as a success", async () => {
    const { fetchImpl } = stub({
      "PUT /api/agents/helper": () => json({ name: "helper", unchanged: true, diff: "", discovered: true }),
    });
    const res = await client(fetchImpl).agents.update("helper", { manifest });
    expect(res.unchanged).toBe(true);
    expect(res.diff).toBe("");
  });

  it("reports a write that landed but failed to commit as a real mutation", async () => {
    const { fetchImpl } = stub({
      "PUT /api/agents/helper": () =>
        json({ name: "helper", path: "/p/a.yaml", diff: "+x", commit_error: "git: not a repository", discovered: true }),
    });
    const res = await client(fetchImpl).agents.update("helper", { manifest });
    // The file IS written; only history is missing. A client must not roll this
    // back or report it as a failure.
    expect(res.path).toBeTruthy();
    expect(res.commit_error).toMatch(/git/);
    expect(res.commit).toBeUndefined();
  });

  it("raises agent_code_managed for a repository-owned folder", async () => {
    const body = 'agent "core" declares managed: code, so it is owned by the repository and read-only here; edit the folder in git instead\n';
    const { fetchImpl } = stub({ "PUT /api/agents/core": () => new Response(body, { status: 409 }) });
    try {
      await client(fetchImpl).agents.update("core", { manifest });
      throw new Error("expected a refusal");
    } catch (err) {
      const e = err as import("./errors.js").NexusError;
      expect(e.reason).toBe(NexusReason.AgentCodeManaged);
      expect(e.codeManaged).toBe(true);
      // Crucially NOT a scope problem: no token can edit this folder, so a UI
      // must not suggest asking for a wider token.
      expect(e.reason).not.toBe(NexusReason.InsufficientScope);
      expect(e.retryable).toBe(false);
    }
  });

  it("raises agent_exists for a create over an existing folder", async () => {
    const body = 'agent "helper" already exists; edit it instead\n';
    const { fetchImpl } = stub({ "POST /api/agents": () => new Response(body, { status: 409 }) });
    await expect(client(fetchImpl).agents.create({ name: "helper", manifest })).rejects.toMatchObject({
      reason: NexusReason.AgentExists,
    });
  });

  it("tells the two 409s apart, since they mean opposite things", () => {
    const managed = errorFromResponse(new Response("", { status: 409 }), "declares managed: code, so it is", "PUT", "/api/agents/core");
    const exists = errorFromResponse(new Response("", { status: 409 }), 'agent "x" already exists; edit it instead', "POST", "/api/agents");
    expect(managed.reason).toBe(NexusReason.AgentCodeManaged);
    expect(exists.reason).toBe(NexusReason.AgentExists);
  });

  it("raises invalid_manifest for YAML the parser rejects", async () => {
    const body = "agent.yaml: unknown managed owner \"cod\" (want ui or code)\n";
    const { fetchImpl } = stub({ "POST /api/agents": () => new Response(body, { status: 400 }) });
    await expect(client(fetchImpl).agents.create({ name: "x", manifest: "managed: cod\n" })).rejects.toMatchObject({
      reason: NexusReason.InvalidManifest,
    });
  });

  it("raises not_found when editing an agent that is not there", async () => {
    const { fetchImpl } = stub({
      "PUT /api/agents/ghost": () => new Response('agent "ghost" not found under the agents tree\n', { status: 404 }),
    });
    await expect(client(fetchImpl).agents.update("ghost", { manifest })).rejects.toMatchObject({
      reason: NexusReason.UnknownAgent,
    });
  });

  it("raises not_configured when the server has no managed agents tree", async () => {
    const { fetchImpl } = stub({
      "POST /api/agents": () => new Response("agent folder writes are not configured on this server\n", { status: 503 }),
    });
    await expect(client(fetchImpl).agents.create({ name: "x", manifest })).rejects.toMatchObject({
      reason: NexusReason.NotConfigured,
    });
  });
});

describe("agents.manifest", () => {
  // A manifest carrying exactly what a parsed summary throws away: a comment, and
  // the three keys `GET /api/agents/{name}` does not report.
  const raw = [
    "# owned by the platform team — do not retitle",
    "managed: ui",
    "does: helps people",
    "tools:",
    "  cron: true",
    "manage: [wiki]",
    "api:",
    "  - path: /ask",
    "    agent: helper",
    "    auth: token",
    "",
  ].join("\n");

  it("returns the file byte for byte", async () => {
    const { calls, fetchImpl } = stub({
      "GET /api/agents/helper/manifest": () =>
        json({ name: "helper", path: "helper/agent.yaml", manifest: raw, editable: true, managed: "ui" }),
    });
    const res = await client(fetchImpl).agents.manifest("helper");
    expect(calls[0]!.url).toBe("http://nexus.test/api/agents/helper/manifest");
    // Byte-for-byte is the whole point: anything the parsed summary drops has to
    // survive a round-trip, or a PUT silently deletes it.
    expect(res.manifest).toBe(raw);
    expect(res.manifest).toContain("# owned by the platform team");
    expect(res.manifest).toContain("tools:");
    expect(res.manifest).toContain("manage: [wiki]");
    expect(res.manifest).toContain("api:");
    expect(res.editable).toBe(true);
  });

  it("round-trips unchanged through update", async () => {
    const { calls, fetchImpl } = stub({
      "GET /api/agents/helper/manifest": () =>
        json({ name: "helper", path: "helper/agent.yaml", manifest: raw, editable: true, managed: "ui" }),
      "PUT /api/agents/helper": () => json({ name: "helper", unchanged: true, diff: "", discovered: true }),
    });
    const c = client(fetchImpl);
    const { manifest } = await c.agents.manifest("helper");
    const res = await c.agents.update("helper", { manifest });
    // Reading then writing the same bytes is a no-op, which is the proof that the
    // read is lossless: any dropped key would show up here as a real diff.
    expect(JSON.parse(calls[1]!.body!).manifest).toBe(raw);
    expect(res.unchanged).toBe(true);
  });

  it("reports an empty managed for a folder that declares none", async () => {
    const { fetchImpl } = stub({
      "GET /api/agents/plain/manifest": () =>
        json({ name: "plain", path: "plain/agent.yaml", manifest: "does: x\n", editable: true, managed: "" }),
    });
    const res = await client(fetchImpl).agents.manifest("plain");
    expect(res.managed).toBe("");
    expect(res.editable).toBe(true);
  });

  it("raises unknown_agent for a folder that is not there", async () => {
    const { fetchImpl } = stub({});
    await expect(client(fetchImpl).agents.manifest("ghost")).rejects.toMatchObject({
      reason: NexusReason.UnknownAgent,
    });
  });
});

describe("isEditable", () => {
  it("reads the server's flag and never re-derives it from managed", () => {
    expect(isEditable({ editable: true })).toBe(true);
    expect(isEditable({ editable: false })).toBe(false);
    // An absent flag is treated as NOT editable: withholding a control is
    // recoverable, offering one that 409s is not.
    expect(isEditable(undefined)).toBe(false);
    expect(isEditable({} as { editable: boolean })).toBe(false);
  });
});

describe("runs.get with evidence", () => {
  it("returns the passages and the dropped count", async () => {
    const { fetchImpl } = stub({
      "GET /api/runs/run-1": () =>
        json({
          run: { id: "run-1", agent: "helper", verdict: "unsupported" },
          scores: [],
          sources: [
            { source: "faq.md", text: "Reset from Settings." },
            { source: "big.md", text: "clipped…[truncated]", truncated: true },
          ],
          sources_dropped: 3,
        }),
    });
    const res = await client(fetchImpl).runs.get("run-1");
    expect(res.sources).toHaveLength(2);
    expect(res.sources[1]!.truncated).toBe(true);
    expect(res.sources_dropped).toBe(3);
  });

  it("gives an empty array, not undefined, for a run with no evidence", async () => {
    const { fetchImpl } = stub({
      "GET /api/runs/run-2": () => json({ run: { id: "run-2" }, scores: [], sources: [], sources_dropped: 0 }),
    });
    const res = await client(fetchImpl).runs.get("run-2");
    expect(res.sources).toEqual([]);
  });
});

describe("workflow resume event", () => {
  it("surfaces a mismatched resume event as a typed reason, not a bare 400", async () => {
    const body = 'run is waiting for event "approval", not "human"\n';
    const { fetchImpl } = stub({ "POST /api/workflow-runs/wr-1/resume": () => new Response(body, { status: 400 }) });
    await expect(client(fetchImpl).workflowRuns.resume("wr-1", "human")).rejects.toMatchObject({
      reason: NexusReason.WrongResumeEvent,
      retryable: false,
    });
  });
});
