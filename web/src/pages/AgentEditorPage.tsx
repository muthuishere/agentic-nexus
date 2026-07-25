import { useMemo, useState } from "react";

import { ApiGap, CopyButton, PageHead } from "../components/ui";
import { Link } from "../lib/router";

/**
 * The agent editor.
 *
 * THE HONEST STATE OF THIS PAGE. The dashboard spec asks that creating an agent
 * here WRITE the folder on disk ("an agent created in the dashboard SHALL write
 * the agent folder"). The platform API has no route that writes an agent: the
 * agent surface is `GET /api/agents`, `GET /api/agents/{name}` and
 * `POST /api/agents/{name}/runs`. There is no POST, PUT or PATCH for a folder.
 *
 * The M2 proposal is explicit about what to do in that situation: "If a page needs
 * data the API cannot give, that is an API gap to fix deliberately, not a reason
 * for a private endpoint." So this page does NOT invent one. It composes the exact
 * folder the platform's strict manifest parser accepts, shows every file, and
 * hands it over as a copyable file set plus the one shell command that writes it.
 * The moment those files land on disk the existing hot reload picks them up, which
 * is the same end state — one manual step short.
 *
 * On READ-ONLY-ness: the manifest has no ownership field (`managed: code` does not
 * exist in `internal/manifest`), so the UI cannot distinguish a code-managed agent
 * from any other. In practice every agent is read-only here, which satisfies the
 * spirit of "a code-managed agent shows without edit controls" for the wrong
 * reason — worth fixing alongside the write route.
 */
export function AgentEditorPage(): JSX.Element {
  const [name, setName] = useState("");
  const [does, setDoes] = useState("");
  const [soul, setSoul] = useState("Be brief. Answer from the documents you are given, and say when you cannot.\n");
  const [provider, setProvider] = useState("");
  const [model, setModel] = useState("");
  const [maxTurns, setMaxTurns] = useState("");
  const [docs, setDocs] = useState(true);
  const [verify, setVerify] = useState("annotate");
  const [cron, setCron] = useState("");
  const [cronPrompt, setCronPrompt] = useState("");

  const slug = useMemo(() => slugify(name), [name]);
  const manifest = useMemo(
    () => buildManifest({ does, provider, model, maxTurns, docs, verify, cron, cronPrompt }),
    [does, provider, model, maxTurns, docs, verify, cron, cronPrompt],
  );

  const script = useMemo(() => {
    if (!slug) return "";
    return [
      `mkdir -p agents/${slug}${docs ? `/docs` : ""}`,
      `cat > agents/${slug}/agent.yaml <<'YAML'`,
      manifest.trimEnd(),
      "YAML",
      `cat > agents/${slug}/SOUL.md <<'MD'`,
      soul.trimEnd(),
      "MD",
    ].join("\n");
  }, [slug, manifest, soul, docs]);

  return (
    <>
      <PageHead
        title="New agent"
        sub="An agent is a folder. This composes one the platform will accept."
        actions={
          <Link to="/agents" className="btn">
            ← All agents
          </Link>
        }
      />

      <ApiGap needs="a write route for agent folders">
        The API can read agents and run them, but not create or edit one — there is no{" "}
        <code>POST /api/agents</code>. Rather than adding a dashboard-only endpoint, this page generates the folder and
        the command that writes it. Add the route (API, CLI and SDK together) and this form can save directly.
      </ApiGap>

      <div className="stack">
        <div className="card stack">
          <div className="row">
            <label style={{ flex: "1 1 180px" }}>
              Folder / agent name
              <input value={name} onChange={(e) => setName(e.target.value)} placeholder="support" spellCheck={false} />
            </label>
            <label style={{ flex: "2 1 300px" }}>
              Does (one line — this is what other agents and the UI see)
              <input value={does} onChange={(e) => setDoes(e.target.value)} placeholder="answers support questions from the docs" />
            </label>
          </div>
          {name && slug !== name ? (
            <p className="small dim" style={{ margin: 0 }}>
              The folder will be <code className="mono">{slug}</code> — the name comes from the directory, and the
              manifest parser is strict about it.
            </p>
          ) : null}

          <div className="row">
            <label style={{ flex: "0 1 140px" }}>
              Provider
              <select value={provider} onChange={(e) => setProvider(e.target.value)}>
                <option value="">platform default</option>
                <option value="openai">openai</option>
                <option value="anthropic">anthropic</option>
              </select>
            </label>
            <label style={{ flex: "1 1 180px" }}>
              Model
              <input value={model} onChange={(e) => setModel(e.target.value)} placeholder="(inherit)" spellCheck={false} />
            </label>
            <label style={{ flex: "0 1 120px" }}>
              Max turns
              <input value={maxTurns} onChange={(e) => setMaxTurns(e.target.value.replace(/\D/g, ""))} placeholder="(unset)" />
            </label>
          </div>

          <div className="row">
            <label style={{ flex: "0 1 200px" }}>
              Verifier mode
              <select value={verify} onChange={(e) => setVerify(e.target.value)}>
                <option value="off">off — no grounding check</option>
                <option value="annotate">annotate — flag unsupported claims</option>
                <option value="refuse">refuse — replace an ungrounded answer</option>
              </select>
            </label>
            <label style={{ flex: "0 1 200px", flexDirection: "row", alignItems: "center", gap: 6 }}>
              <input type="checkbox" checked={docs} onChange={(e) => setDocs(e.target.checked)} />
              Ground on this folder&apos;s <code>docs/</code>
            </label>
          </div>
          {verify !== "off" && !docs ? (
            <p className="small" style={{ color: "var(--warn)", margin: 0 }}>
              With no grounding source, every run retrieves nothing, so the gate can only answer{" "}
              <code>no-evidence</code> — which annotates a perfectly good answer, or refuses it outright in{" "}
              <code>refuse</code> mode. Either add docs or set the verifier off.
            </p>
          ) : null}

          <div className="row">
            <label style={{ flex: "0 1 140px" }}>
              Cron (optional)
              <input value={cron} onChange={(e) => setCron(e.target.value)} placeholder="0 9 * * *" spellCheck={false} />
            </label>
            <label style={{ flex: "2 1 260px" }}>
              Cron prompt
              <input value={cronPrompt} onChange={(e) => setCronPrompt(e.target.value)} placeholder="what to do on each tick" />
            </label>
          </div>

          <label>
            SOUL.md — the agent&apos;s standing instructions
            <textarea rows={6} value={soul} onChange={(e) => setSoul(e.target.value)} />
          </label>
        </div>

        <h2>agents/{slug || "<name>"}/agent.yaml</h2>
        <pre>{manifest}</pre>
        <div className="row">
          <CopyButton text={manifest} label="Copy agent.yaml" />
          <CopyButton text={soul} label="Copy SOUL.md" />
        </div>

        <h2>Write it</h2>
        {slug ? (
          <>
            <p className="small dim">
              Run this from the project root. The folder watcher picks the agent up with no restart, and it is then
              runnable from the CLI and this dashboard alike.
            </p>
            <pre>{script}</pre>
            <div className="row">
              <CopyButton text={script} label="Copy command" />
            </div>
          </>
        ) : (
          <p className="dim small">Name the agent to get the command.</p>
        )}
      </div>
    </>
  );
}

function slugify(s: string): string {
  return s
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, "-")
    .replace(/^-+|-+$/g, "");
}

/**
 * buildManifest emits agent.yaml.
 *
 * The parser uses `KnownFields(true)`, so an unknown or misspelled key is a hard
 * error rather than a silently ignored line. Every key here is one the Go struct
 * declares, and empty sections are omitted entirely rather than written as blanks.
 */
function buildManifest(v: {
  does: string;
  provider: string;
  model: string;
  maxTurns: string;
  docs: boolean;
  verify: string;
  cron: string;
  cronPrompt: string;
}): string {
  const lines: string[] = [];
  lines.push(`does: ${yamlString(v.does || "describe what this agent does")}`);
  if (v.provider || v.model) {
    lines.push("model:");
    if (v.provider) lines.push(`  provider: ${v.provider}`);
    if (v.model) lines.push(`  name: ${yamlString(v.model)}`);
  }
  if (v.maxTurns) {
    lines.push("budget:");
    lines.push(`  maxTurns: ${v.maxTurns}`);
  }
  if (v.docs || v.verify !== "off") {
    lines.push("grounding:");
    if (v.docs) lines.push("  docs: true");
    lines.push(`  verify: ${v.verify}`);
  }
  if (v.cron && v.cronPrompt) {
    lines.push("schedule:");
    lines.push(`  - cron: ${yamlString(v.cron)}`);
    lines.push(`    prompt: ${yamlString(v.cronPrompt)}`);
  }
  return lines.join("\n") + "\n";
}

/** yamlString quotes a scalar when YAML would otherwise misread it. */
function yamlString(s: string): string {
  if (s === "") return '""';
  if (/^[\w .,'/()-]+$/.test(s) && !/^\s|\s$/.test(s)) return s;
  return JSON.stringify(s);
}
