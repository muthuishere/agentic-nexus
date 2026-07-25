import react from "@vitejs/plugin-react";
import { fileURLToPath } from "node:url";
import { defineConfig } from "vite";

/**
 * The dashboard builds into `internal/web/dist`, which `internal/web` embeds with
 * `//go:embed all:dist`. That directory holds a COMMITTED placeholder
 * `index.html` so `go build ./...` works with no npm installed; this build
 * overwrites it and adds `assets/`. Built assets are gitignored — a release
 * build regenerates them.
 *
 * Constraints that are not negotiable here:
 *
 *  - **No CDN, no external font, no remote image.** The handler serves a strict
 *    CSP (`script-src 'self'`, `connect-src 'self'`, `img-src 'self' data:`) and
 *    the dashboard must work with no internet at all. Everything is inlined or
 *    emitted as a local asset.
 *  - **`base: "/"`.** Assets are served from the binary's root, and the SPA
 *    routes live under `/ui/…` (every other top-level path is reserved by the
 *    API — see internal/web's reserved prefixes).
 *  - The SDK is aliased to its SOURCE rather than to a built `dist`, so
 *    `task web` is one step and can never build the UI against a stale client.
 */
export default defineConfig({
  plugins: [react()],
  base: "/",
  resolve: {
    alias: {
      "@agentic-nexus/client": fileURLToPath(new URL("../clients/typescript/src/index.ts", import.meta.url)),
    },
  },
  build: {
    outDir: fileURLToPath(new URL("../internal/web/dist", import.meta.url)),
    emptyOutDir: true,
    // Inline nothing above 4KB as a data URI; keep the CSP-friendly default of
    // real files for anything larger.
    assetsInlineLimit: 4096,
    sourcemap: false,
    target: "es2020",
  },
  server: {
    port: 5173,
    proxy: {
      // `npm run dev` proxies the API to a locally running platform binary, so
      // the dev server never needs a CORS exception.
      "/api": "http://127.0.0.1:8080",
      "/metrics": "http://127.0.0.1:8080",
      "/healthz": "http://127.0.0.1:8080",
      "/fleet": "http://127.0.0.1:8080",
    },
  },
});
