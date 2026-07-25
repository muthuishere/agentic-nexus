import { useCallback, useState } from "react";

import { NexusError } from "@agentic-nexus/client";

import { Badge, Empty, ErrorBox, PageHead, Spinner } from "../components/ui";
import { relTime, shortTime, truncate } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link } from "../lib/router";

/**
 * Schedules — `GET /api/schedules?agent=`, `POST /api/schedules`,
 * `DELETE /api/schedules/{id}`.
 *
 * `source` matters and is shown: a `manifest` schedule is declared in an agent
 * folder and is REPLACED on every recompile of that folder, so deleting it here
 * is temporary. A `tool` schedule was created through the API (this page, or an
 * agent's own cron tool) and survives recompiles. Hiding that distinction would
 * make a deleted manifest schedule look like a bug when it reappears.
 */
export function SchedulesPage(): JSX.Element {
  const [agentFilter, setAgentFilter] = useState("");
  const schedules = useAsync((signal) => nexus.schedules.list(agentFilter || undefined, { signal }), [agentFilter]);
  const agents = useAsync((signal) => nexus.agents.list({ signal }), []);

  const [form, setForm] = useState({ agent: "", cron: "0 9 * * *", prompt: "" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<NexusError | undefined>(undefined);

  const create = useCallback(async () => {
    setError(undefined);
    setBusy(true);
    try {
      await nexus.schedules.create({ agent: form.agent, cron: form.cron.trim(), prompt: form.prompt.trim() });
      setForm((f) => ({ ...f, prompt: "" }));
      schedules.reload();
    } catch (err) {
      if (err instanceof NexusError) setError(err);
    } finally {
      setBusy(false);
    }
  }, [form, schedules]);

  const remove = useCallback(
    async (id: number) => {
      setError(undefined);
      try {
        await nexus.schedules.delete(id);
        schedules.reload();
      } catch (err) {
        if (err instanceof NexusError) setError(err);
      }
    },
    [schedules],
  );

  return (
    <>
      <PageHead
        title="Schedules"
        sub="Cron entries the platform runs. Five fields, server time."
        actions={<button onClick={schedules.reload}>Refresh</button>}
      />

      {error ? <ErrorBox error={error} what="Schedules" /> : null}

      <div className="card stack">
        <h3 style={{ margin: 0 }}>Create</h3>
        <form
          className="row"
          onSubmit={(e) => {
            e.preventDefault();
            void create();
          }}
        >
          <label style={{ flex: "1 1 150px" }}>
            Agent
            <select value={form.agent} onChange={(e) => setForm((f) => ({ ...f, agent: e.target.value }))}>
              <option value="">choose…</option>
              {(agents.data ?? []).map((a) => (
                <option key={a.name} value={a.name}>
                  {a.name}
                </option>
              ))}
            </select>
          </label>
          <label style={{ flex: "0 1 140px" }}>
            Cron
            <input
              value={form.cron}
              onChange={(e) => setForm((f) => ({ ...f, cron: e.target.value }))}
              placeholder="0 9 * * *"
              spellCheck={false}
            />
          </label>
          <label style={{ flex: "2 1 260px" }}>
            Prompt
            <input
              value={form.prompt}
              onChange={(e) => setForm((f) => ({ ...f, prompt: e.target.value }))}
              placeholder="what the agent should do on each tick"
            />
          </label>
          <button className="primary" type="submit" disabled={busy || !form.agent || !form.prompt.trim()}>
            {busy ? "Creating…" : "Create"}
          </button>
        </form>
        <p className="small dim" style={{ margin: 0 }}>
          The server validates the cron expression and rejects an unknown agent, so a bad entry fails here rather than at
          the next tick.
        </p>
      </div>

      <div className="filters">
        <label>
          Agent
          <select value={agentFilter} onChange={(e) => setAgentFilter(e.target.value)}>
            <option value="">all</option>
            {(agents.data ?? []).map((a) => (
              <option key={a.name} value={a.name}>
                {a.name}
              </option>
            ))}
          </select>
        </label>
      </div>

      {schedules.error ? <ErrorBox error={schedules.error} what="GET /api/schedules" /> : null}
      {schedules.loading && !schedules.data ? <Spinner /> : null}
      {schedules.data && schedules.data.length === 0 ? <Empty>No schedules.</Empty> : null}

      {schedules.data && schedules.data.length > 0 ? (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th className="num">ID</th>
                <th>Agent</th>
                <th>Cron</th>
                <th>Prompt</th>
                <th>Source</th>
                <th>Next run</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {schedules.data.map((s) => (
                <tr key={s.id}>
                  <td className="num small mono">{s.id}</td>
                  <td className="nowrap">
                    <Link to={`/agents/${encodeURIComponent(s.agent)}`}>{s.agent}</Link>
                  </td>
                  <td className="mono small nowrap">{s.cron}</td>
                  <td className="small">{truncate(s.prompt, 60)}</td>
                  <td>
                    <Badge
                      kind={s.source === "manifest" ? "neutral" : "info"}
                      title={
                        s.source === "manifest"
                          ? "Declared in the agent folder. A recompile of that folder replaces it, so deleting it here is temporary."
                          : "Created through the API. It survives folder recompiles."
                      }
                    >
                      {s.source}
                    </Badge>
                  </td>
                  <td className="small nowrap" title={shortTime(s.next_run)}>
                    {relTime(s.next_run)}
                  </td>
                  <td className="nowrap">
                    <button className="danger" onClick={() => void remove(s.id)}>
                      Delete
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </>
  );
}
