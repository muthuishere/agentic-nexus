import js from "@eslint/js";
import tseslint from "typescript-eslint";

/**
 * The rule that matters here is `no-restricted-globals` / `no-restricted-syntax`
 * on `fetch`, `XMLHttpRequest`, `EventSource` and `localStorage`:
 *
 *  - the dashboard MUST reach the platform only through `@agentic-nexus/client`
 *    (client-sdk spec: "the dashboard uses the SDK ... not bespoke fetches"),
 *    enforced rather than intended;
 *  - a platform token MUST NOT be persisted to `localStorage`; it is held in
 *    memory for the tab, which is the safest option available in-session.
 *
 * `scripts/check-sdk-only.mjs` enforces the same thing inside `npm run build`,
 * because lint is a step that can be skipped and a build is not.
 */
export default tseslint.config(
  { ignores: ["dist", "node_modules"] },
  {
    // The build guard is a Node script, not browser code, and it is exactly the
    // thing allowed to print.
    files: ["scripts/**/*.mjs"],
    languageOptions: { globals: { console: "readonly", process: "readonly", URL: "readonly" } },
    rules: { "no-console": "off" },
  },
  js.configs.recommended,
  ...tseslint.configs.recommended,
  {
    files: ["**/*.{ts,tsx}"],
    languageOptions: {
      ecmaVersion: 2022,
      sourceType: "module",
    },
    rules: {
      "no-restricted-globals": [
        "error",
        {
          name: "fetch",
          message: "Use @agentic-nexus/client. A bespoke fetch lets the UI and the SDK drift apart.",
        },
        {
          name: "XMLHttpRequest",
          message: "Use @agentic-nexus/client.",
        },
        {
          name: "EventSource",
          message: "Use client.runs.stream() / client.workflowRuns.stream() — they resume with Last-Event-ID.",
        },
        {
          name: "localStorage",
          message: "Never persist a platform token. The dashboard keeps it in memory for the session only.",
        },
      ],
      "no-restricted-properties": [
        "error",
        { object: "window", property: "fetch", message: "Use @agentic-nexus/client." },
        { object: "globalThis", property: "fetch", message: "Use @agentic-nexus/client." },
        { object: "window", property: "localStorage", message: "Never persist a platform token." },
      ],
      "no-console": ["error", { allow: ["error"] }],
      "@typescript-eslint/no-explicit-any": "error",
      "@typescript-eslint/consistent-type-imports": "error",
    },
  },
);
