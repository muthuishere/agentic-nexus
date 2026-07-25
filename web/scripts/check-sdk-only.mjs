#!/usr/bin/env node
/**
 * "The dashboard consumes the SDK" — ENFORCED, not intended (task 3.4).
 *
 * The ESLint config forbids the same identifiers, but lint is a step somebody can
 * skip. This check runs as the first thing `npm run build` does, so a bespoke
 * `fetch` cannot reach `internal/web/dist` at all: the build fails.
 *
 * Why it matters beyond tidiness: the moment a page talks to the platform
 * directly, the SDK stops being the thing the UI proves works, and the two drift.
 * Every drift of that kind ends as a bug a user hits and a maintainer cannot
 * reproduce from the client.
 *
 * Zero dependencies on purpose — it must run before anything is installed.
 */

import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));
const srcDir = join(root, "src");

/** Identifiers that would let a page bypass @agentic-nexus/client. */
const FORBIDDEN = [
  { re: /(?<![\w$.])fetch\s*\(/g, what: "fetch()" },
  { re: /\bnew\s+XMLHttpRequest\b/g, what: "XMLHttpRequest" },
  { re: /\bnew\s+EventSource\b/g, what: "EventSource" },
  { re: /\bnew\s+WebSocket\b/g, what: "WebSocket" },
  { re: /\bnavigator\s*\.\s*sendBeacon\b/g, what: "navigator.sendBeacon" },
  { re: /\bimport\s*\(\s*["']https?:/g, what: "a remote dynamic import" },
];

/**
 * Storing a platform token in localStorage would survive the tab, every other
 * script on the origin, and the user's memory of having pasted it. The dashboard
 * keeps it in memory only, so this is checked here too.
 */
const FORBIDDEN_STORAGE = [{ re: /\blocalStorage\b/g, what: "localStorage (tokens must not outlive the session)" }];

function walk(dir) {
  const out = [];
  for (const entry of readdirSync(dir)) {
    const p = join(dir, entry);
    if (statSync(p).isDirectory()) out.push(...walk(p));
    else if (/\.(ts|tsx|js|jsx)$/.test(entry)) out.push(p);
  }
  return out;
}

/** stripped removes comments and string literals, so prose cannot trip the check. */
function stripped(src) {
  return src
    .replace(/\/\*[\s\S]*?\*\//g, " ")
    .replace(/(^|[^:])\/\/[^\n]*/g, "$1 ")
    .replace(/`(?:\\[\s\S]|[^`\\])*`/g, "``")
    .replace(/"(?:\\.|[^"\\])*"/g, '""')
    .replace(/'(?:\\.|[^'\\])*'/g, "''");
}

const violations = [];
for (const file of walk(srcDir)) {
  const code = stripped(readFileSync(file, "utf8"));
  for (const { re, what } of [...FORBIDDEN, ...FORBIDDEN_STORAGE]) {
    re.lastIndex = 0;
    let m;
    while ((m = re.exec(code)) !== null) {
      const line = code.slice(0, m.index).split("\n").length;
      violations.push(`${relative(root, file)}:${line}: ${what}`);
    }
  }
}

// The SDK must actually be imported somewhere, or "uses the SDK" is vacuous.
const importsSdk = walk(srcDir).some((f) => /from\s+["']@agentic-nexus\/client["']/.test(readFileSync(f, "utf8")));
if (!importsSdk) violations.push("no file imports @agentic-nexus/client: the dashboard is not using the SDK at all");

if (violations.length > 0) {
  console.error("check-sdk-only: the dashboard must reach the platform ONLY through @agentic-nexus/client.\n");
  for (const v of violations) console.error("  " + v);
  console.error(
    "\nAdd the capability to clients/typescript and call it from there. If the platform has no route for it,\n" +
      "that is an API gap to raise — not a reason for a bespoke fetch in the UI.",
  );
  process.exit(1);
}
console.log("check-sdk-only: ok — every platform call goes through @agentic-nexus/client.");
