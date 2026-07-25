import { useCallback, useEffect, useMemo, useState } from "react";

import { NexusError, NexusReason, isEditable } from "@agentic-nexus/client";
import type { AgentManifest, AgentWriteResult } from "@agentic-nexus/client";

import { Badge, CopyButton, ErrorBox, PageHead, Spinner } from "../components/ui";
import { useAsync } from "../lib/hooks";
import { nexus } from "../lib/nexus";
import { Link, useRouter } from "../lib/router";
import { useFeature } from "../App";

/**
 * The agent editor — it writes the folder.
 *
 * `POST /api/agents` and `PUT /api/agents/{name}` write `agent.yaml` on disk, so
 * "create an agent in the dashboard" means what ADR 0001 decision 2 says it must:
 * a folder, discovered by the same watcher that discovers a hand-written one. The
 * response carries the diff and the git commit, and this page shows both — a write
 * you cannot see is a write you cannot trust.
 *
 * TWO THINGS THIS PAGE IS CAREFUL ABOUT:
 *
 *  1. **`managed: ui` is written by the client, deliberately.** The server does not
 *     inject it, because injecting a key would make the returned diff describe
 *     something the caller never sent. So the editor writes it, which is also the
 *     folder stating out loud that a UI owns it.
 *
 *  2. **An edit is a TRUE round-trip.** `PUT` replaces the whole file, so the
 *     editor loads the file itself from `GET /api/agents/{name}/manifest` — the
 *     bytes, comments and all. It does NOT rebuild the manifest from the parsed
 *     summary, which is the lossy path that used to silently delete `tools:`,
 *     `manage:`, `api:` and every comment. Editing raw YAML is therefore the
 *     primary mode here, not a workaround: what you see is the file, and what you
 *     save is the file.
 *
 *     Creating is different — there is no file yet, so the form composes one.
 */

interface FormState {
  name: string;
  does: string;
  provider: string;
  model: string;
  maxTurns: string;
  docs: boolean;
  verify: string;
  cron: string;
  cronPrompt: string;
}

const EMPTY: FormState = {
  name: "",
  does: "",
  provider: "",
  model: "",
  maxTurns: "",
  docs: true,
  verify: "annotate",
  cron: "",
  cronPrompt: "",
};

export function AgentEditorPage({ editing }: { editing?: string } = {}): JSX.Element {
  const { navigate } = useRouter();
  const writeOn = useFeature("agent_write");
  const isEdit = !!editing;

  const existing = useAsync(
    (signal) => (editing ? nexus.agents.get(editing, { signal }) : Promise.resolve(undefined)),
    [editing],
  );

  // Editing starts from the FILE, not from the parsed summary.
  const source = useAsync(
    (signal) => (editing ? nexus.agents.manifest(editing, { signal }) : Promise.resolve(undefined)),
    [editing],
  );

  const [form, setForm] = useState<FormState>(EMPTY);
  const [soul, setSoul] = useState("Be brief. Answer from the documents you are given, and say when you cannot.\n");
  /**
   * The manifest text being edited. When editing, it is seeded from the file and
   * IS the thing that gets saved; the form fields below are conveniences that
   * rewrite it. When creating, undefined means "use what the form composes".
   */
  const [raw, setRaw] = useState<string | undefined>(undefined);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<NexusError | string | undefined>(undefined);
  const [result, setResult] = useState<AgentWriteResult | undefined>(undefined);

  // Seed the editable text from the file exactly once it arrives. Re-seeding on
  // every render would fight the operator's typing.
  useEffect(() => {
    if (source.data && raw === undefined) setRaw(source.data.manifest);
    // Intentionally keyed on source.data alone: including `raw` would re-run this
    // on every keystroke, and the guard above already makes it seed exactly once.
  }, [source.data, raw]);

  // The form fields mirror the parsed summary, so an operator can nudge a common
  // key without hand-editing YAML. They are a VIEW: the file is what saves.
  useEffect(() => {
    const d = existing.data;
    if (!d) return;
    setForm({
      name: d.agent.name,
      does: d.agent.does,
      provider: d.agent.provider ?? "",
      model: d.agent.model ?? "",
      maxTurns: "",
      docs: (d.agent.grounding ?? []).includes("docs"),
      verify: d.verify || "annotate",
      cron: d.schedule?.[0]?.cron ?? "",
      cronPrompt: d.schedule?.[0]?.prompt ?? "",
    });
  }, [existing.data]);

  const slug = useMemo(() => (isEdit ? editing! : slugify(form.name)), [isEdit, editing, form.name]);
  const built = useMemo(() => buildManifest(form), [form]);
  // When editing, the file's bytes are the default; when creating, the form's.
  const manifest = raw ?? (isEdit ? "" : built);
  const editable = isEdit ? isEditable(source.data ?? existing.data?.agent) : true;
  const dirty = isEdit && source.data !== undefined && raw !== undefined && raw !== source.data.manifest;

  const save = useCallback(async () => {
    setError(undefined);
    setResult(undefined);
    setBusy(true);
    try {
      const res = isEdit
        ? await nexus.agents.update(editing!, { manifest })
        : await nexus.agents.create({ name: slug, manifest });
      setResult(res);
      if (!isEdit && res.discovered) {
        // Leave the diff on screen for a moment, then land on the new agent.
        window.setTimeout(() => navigate(`/agents/${encodeURIComponent(slug)}`), 1600);
      }
    } catch (err) {
      setError(err instanceof NexusError ? err : String(err));
    } finally {
      setBusy(false);
    }
  }, [isEdit, editing, slug, manifest, navigate]);

  return (
    <>
      <PageHead
        title={isEdit ? `Edit ${editing}` : "New agent"}
        sub="An agent is a folder. This writes it."
        actions={
          <Link to={isEdit ? `/agents/${encodeURIComponent(editing!)}` : "/agents"} className="btn">
            ← Back
          </Link>
        }
      />

      {!writeOn ? (
        <div className="notice warn">
          <h4>Agent writes are not configured on this server</h4>
          <p className="small">
            <code>/api/capabilities</code> reports <code>features.agent_write: false</code>, which means no managed agents
            tree is wired. The form still composes a valid folder and the shell command at the bottom writes it — the Save
            button is what is unavailable.
          </p>
        </div>
      ) : null}

      {(existing.loading || source.loading) && !source.data ? <Spinner label="Reading the manifest…" /> : null}
      {existing.error ? <ErrorBox error={existing.error} what={`GET /api/agents/${editing}`} /> : null}
      {source.error ? <ErrorBox error={source.error} what={`GET /api/agents/${editing}/manifest`} /> : null}

      {isEdit && (source.data || existing.data) && !editable ? (
        <div className="notice bad">
          <h4>
            This folder is repository-owned (
            <code>managed: {source.data?.managed || existing.data?.agent.managed}</code>)
          </h4>
          <p className="small">
            The server reports <code>editable: false</code>, so it will refuse a write with a 409. That is not a
            permissions problem and no token can override it — the folder is edited in git, at{" "}
            <code className="mono">{existing.data?.dir ?? source.data?.path}</code>.
          </p>
        </div>
      ) : null}

      {isEdit && editable && source.data ? <RoundTripNote source={source.data} dir={existing.data?.dir} /> : null}

      <div className="stack">
        {isEdit ? (
          <p className="small dim" style={{ margin: 0 }}>
            The fields below are a READ-ONLY view of how the server parsed this folder — they are shown so you can see
            what the platform believes, and they are not editable because writing through them would mean regenerating
            the file and dropping whatever they do not cover. Edit the YAML further down; that is the file.
          </p>
        ) : null}
        <div className="card stack">
          <div className="row">
            <label style={{ flex: "1 1 180px" }}>
              Folder / agent name
              <input
                value={isEdit ? editing! : form.name}
                onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
                placeholder="support"
                spellCheck={false}
                disabled={isEdit}
              />
            </label>
            <label style={{ flex: "2 1 300px" }}>
              Does (one line — what other agents and the UI see)
              <input
                value={form.does}
                onChange={(e) => setForm((f) => ({ ...f, does: e.target.value }))}
                placeholder="answers support questions from the docs"
                disabled={!editable || isEdit}
              />
            </label>
          </div>
          {!isEdit && form.name && slug !== form.name ? (
            <p className="small dim" style={{ margin: 0 }}>
              The folder will be <code className="mono">{slug}</code> — an agent&apos;s name comes from its directory.
            </p>
          ) : null}

          <div className="row">
            <label style={{ flex: "0 1 140px" }}>
              Provider
              <select
                value={form.provider}
                onChange={(e) => setForm((f) => ({ ...f, provider: e.target.value }))}
                disabled={!editable || isEdit}
              >
                <option value="">platform default</option>
                <option value="openai">openai</option>
                <option value="anthropic">anthropic</option>
              </select>
            </label>
            <label style={{ flex: "1 1 180px" }}>
              Model
              <input
                value={form.model}
                onChange={(e) => setForm((f) => ({ ...f, model: e.target.value }))}
                placeholder="(inherit)"
                spellCheck={false}
                disabled={!editable || isEdit}
              />
            </label>
            <label style={{ flex: "0 1 120px" }}>
              Max turns
              <input
                value={form.maxTurns}
                onChange={(e) => setForm((f) => ({ ...f, maxTurns: e.target.value.replace(/\D/g, "") }))}
                placeholder="(unset)"
                disabled={!editable || isEdit}
              />
            </label>
          </div>

          <div className="row">
            <label style={{ flex: "0 1 220px" }}>
              Verifier mode
              <select
                value={form.verify}
                onChange={(e) => setForm((f) => ({ ...f, verify: e.target.value }))}
                disabled={!editable || isEdit}
              >
                <option value="off">off — no grounding check</option>
                <option value="annotate">annotate — flag unsupported claims</option>
                <option value="refuse">refuse — replace an ungrounded answer</option>
              </select>
            </label>
            <label style={{ flex: "0 1 240px", flexDirection: "row", alignItems: "center", gap: 6 }}>
              <input
                type="checkbox"
                checked={form.docs}
                onChange={(e) => setForm((f) => ({ ...f, docs: e.target.checked }))}
                disabled={!editable || isEdit}
              />
              Ground on this folder&apos;s <code>docs/</code>
            </label>
          </div>
          {form.verify !== "off" && !form.docs ? (
            <p className="small" style={{ color: "var(--warn)", margin: 0 }}>
              With no grounding source every run retrieves nothing, so the gate can only answer <code>no-evidence</code> —
              which annotates a perfectly good answer, or refuses it outright in <code>refuse</code> mode. Either add docs
              or set the verifier off.
            </p>
          ) : null}

          <div className="row">
            <label style={{ flex: "0 1 140px" }}>
              Cron (optional)
              <input
                value={form.cron}
                onChange={(e) => setForm((f) => ({ ...f, cron: e.target.value }))}
                placeholder="0 9 * * *"
                spellCheck={false}
                disabled={!editable || isEdit}
              />
            </label>
            <label style={{ flex: "2 1 260px" }}>
              Cron prompt
              <input
                value={form.cronPrompt}
                onChange={(e) => setForm((f) => ({ ...f, cronPrompt: e.target.value }))}
                placeholder="what to do on each tick"
                disabled={!editable || isEdit}
              />
            </label>
          </div>

          {!isEdit ? (
            <label>
              SOUL.md — the agent&apos;s standing instructions
              <textarea rows={5} value={soul} onChange={(e) => setSoul(e.target.value)} />
            </label>
          ) : null}
        </div>

        {!isEdit ? (
          <p className="small dim">
            The write API takes <code>agent.yaml</code> only. <code>SOUL.md</code> is written by the command at the bottom
            of this page — an agent with no soul file still runs, it just has no standing instructions.
          </p>
        ) : null}

        <h2>
          {isEdit && source.data ? source.data.path : `agents/${slug || "<name>"}/agent.yaml`}
          {dirty ? (
            <>
              {" "}
              <Badge kind="warn">unsaved changes</Badge>
            </>
          ) : null}
        </h2>
        {isEdit ? (
          <p className="small dim" style={{ marginTop: 0 }}>
            This is the file. Saving replaces it with exactly what is in this box.
          </p>
        ) : null}
        <textarea
          rows={Math.max(8, manifest.split("\n").length + 1)}
          value={manifest}
          spellCheck={false}
          disabled={!editable || (isEdit && !source.data)}
          onChange={(e) => setRaw(e.target.value)}
        />
        <div className="row">
          <CopyButton text={manifest} label="Copy agent.yaml" />
          {isEdit ? (
            <button disabled={!dirty} onClick={() => setRaw(source.data?.manifest)}>
              Revert to the file on disk
            </button>
          ) : raw !== undefined ? (
            <button onClick={() => setRaw(undefined)}>Revert to the form&apos;s version</button>
          ) : (
            <span className="small dim">
              Editing this box directly is supported — it is how you set keys the form does not cover (<code>tools</code>,{" "}
              <code>manage</code>, <code>api</code>).
            </span>
          )}
        </div>

        {error ? (
          typeof error === "string" ? (
            <p className="small" style={{ color: "var(--bad)" }}>
              {error}
            </p>
          ) : (
            <WriteError error={error} name={slug} />
          )
        ) : null}

        {result ? <WriteResult result={result} /> : null}

        <div className="row">
          <button
            className="primary"
            disabled={busy || !writeOn || !editable || !slug || manifest.trim() === "" || (isEdit && !source.data)}
            onClick={() => void save()}
          >
            {busy ? "Writing…" : isEdit ? "Save to the folder" : "Create the folder"}
          </button>
          <span className="small dim">
            Writes <code className="mono">agent.yaml</code> on the server and rescans, so the agent is runnable
            immediately.
          </span>
        </div>

        {!isEdit ? <ShellFallback slug={slug} manifest={manifest} soul={soul} docs={form.docs} /> : null}
      </div>
    </>
  );
}

/**
 * RoundTripNote states what is being edited: the file, not a reconstruction.
 *
 * The previous version of this page had to warn that saving could DELETE keys the
 * API did not report. That warning is gone because the cause is gone — the editor
 * now loads the real bytes — and leaving a scary note in place after the risk was
 * removed would be its own kind of dishonesty.
 */
function RoundTripNote({ source, dir }: { source: AgentManifest; dir?: string }): JSX.Element {
  return (
    <div className="notice info">
      <h4>Editing the file itself</h4>
      <p className="small">
        This is <code className="mono">{dir ? `${dir}/agent.yaml` : source.path}</code> byte for byte, read from{" "}
        <code>GET /api/agents/{"{name}"}/manifest</code> — comments, <code>tools:</code>, <code>manage:</code> and{" "}
        <code>api:</code> included. A save replaces the whole file with what is in the box, so anything you leave alone
        stays exactly as it is.
      </p>
      <p className="small dim">
        The form fields below are a convenience for the common keys: changing one rewrites the YAML above the fold. For
        anything else, edit the text directly — that is the primary way to work here.
      </p>
    </div>
  );
}

/** WriteError explains a refusal by its reason — a 409-managed is not a scope problem. */
function WriteError({ error, name }: { error: NexusError; name: string }): JSX.Element {
  if (error.reason === NexusReason.AgentCodeManaged) {
    return (
      <div className="notice bad">
        <h4>Refused: the repository owns this folder</h4>
        <p className="small">
          <code className="mono">{name}</code> declares <code>managed: code</code>. No token can write it over the API —
          that is the point of the label. Edit the folder in git.
        </p>
      </div>
    );
  }
  if (error.reason === NexusReason.AgentExists) {
    return (
      <div className="notice warn">
        <h4>An agent with that name already exists</h4>
        <p className="small">
          Nothing was written. <Link to={`/agents/${encodeURIComponent(name)}`}>Open {name}</Link> and edit it instead.
        </p>
      </div>
    );
  }
  if (error.reason === NexusReason.InvalidManifest) {
    return (
      <div className="notice bad">
        <h4>The manifest was rejected, and nothing was written</h4>
        <p className="small">
          The server validated it with the real parser in a temporary overlay, so the project is byte-identical to what it
          was before this attempt. Unknown keys are errors on purpose — a typo must fail loudly.
        </p>
        <pre style={{ marginTop: 6 }}>{error.message}</pre>
      </div>
    );
  }
  return <ErrorBox error={error} what="Agent write" />;
}

/** WriteResult shows what actually landed: the diff, the commit, and any caveat. */
function WriteResult({ result }: { result: AgentWriteResult }): JSX.Element {
  if (result.unchanged) {
    return (
      <div className="notice info">
        <h4>Nothing to write — the folder already says exactly this</h4>
        <p className="small">
          The submitted manifest was byte-identical to the file on disk, so the server made no change. That is a success,
          not a failure — and when editing, it is what you get by saving without touching anything, which is the
          round-trip proving itself.
        </p>
      </div>
    );
  }

  return (
    <div className="notice info">
      <h4>Written to the folder</h4>
      <dl className="kv">
        <dt>Path</dt>
        <dd className="mono small">{result.path}</dd>
        <dt>Discovered</dt>
        <dd className="small">
          {result.discovered ? (
            <Badge kind="ok">yes — the platform serves it now</Badge>
          ) : (
            <Badge kind="warn">not yet — the rescan did not pick it up</Badge>
          )}
        </dd>
        {result.commit ? (
          <>
            <dt>Commit</dt>
            <dd className="mono small">{result.commit}</dd>
          </>
        ) : null}
      </dl>

      {result.commit_error ? (
        <p className="small" style={{ color: "var(--warn)" }}>
          The file was written but not committed: <code>{result.commit_error}</code>. The change is real and live — only
          the git history is missing, so there is nothing to retry and nothing to undo automatically.
        </p>
      ) : null}

      {/* The diff is shown because a write you cannot see is a write you cannot
          trust. It is no longer accompanied by a "these lines were removed"
          warning: the editor starts from the real file, so a removal here is
          something the operator typed, not something the page dropped for them. */}
      {result.diff ? (
        <details style={{ marginTop: 6 }} open>
          <summary className="small dim">Diff</summary>
          <pre style={{ marginTop: 6 }}>{result.diff}</pre>
        </details>
      ) : null}
    </div>
  );
}

/** ShellFallback keeps the manual path available, and writes SOUL.md and docs/. */
function ShellFallback({
  slug,
  manifest,
  soul,
  docs,
}: {
  slug: string;
  manifest: string;
  soul: string;
  docs: boolean;
}): JSX.Element {
  const script = useMemo(() => {
    if (!slug) return "";
    return [
      `mkdir -p agents/${slug}${docs ? "/docs" : ""}`,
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
      <h2>Or write it by hand</h2>
      {slug ? (
        <>
          <p className="small dim">
            Equivalent to the Save button, plus <code>SOUL.md</code> and the <code>docs/</code> directory. The watcher
            picks it up with no restart.
          </p>
          <pre>{script}</pre>
          <div className="row">
            <CopyButton text={script} label="Copy command" />
          </div>
        </>
      ) : (
        <p className="dim small">Name the agent to get the command.</p>
      )}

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
 * declares, and empty sections are omitted rather than written blank.
 *
 * `managed: ui` is written first and always: the server deliberately does not
 * inject it, and a folder written by this page should say who owns it.
 */
function buildManifest(v: FormState): string {
  const lines: string[] = ["managed: ui"];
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
