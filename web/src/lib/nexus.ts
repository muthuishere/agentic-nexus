import { NexusClient } from "@agentic-nexus/client";

/**
 * The one platform client the dashboard uses.
 *
 * TOKEN HANDLING — the deliberate choice:
 *
 * The token lives in a module-scoped variable, i.e. in memory for this tab, and
 * is gone on reload. It is NOT written to `localStorage` (which would outlive
 * the session, be readable by anything else on the origin, and be forgotten
 * about), and not to `sessionStorage` either — the in-memory option is strictly
 * safer and costs the user one paste after a reload. A lint rule and a build
 * check both forbid `localStorage` in this source tree so the choice cannot
 * quietly erode.
 *
 * The token is never logged and never rendered back to the page.
 *
 * `baseUrl` is left to the client's default (the page origin), which is what the
 * strict CSP's `connect-src 'self'` allows and what makes the embedded build
 * work with no configuration.
 */
let token: string | undefined;

export const nexus = new NexusClient({ tokenProvider: () => token });

export function setToken(value: string | undefined): void {
  token = value && value.trim().length > 0 ? value.trim() : undefined;
}

export function hasToken(): boolean {
  return token !== undefined;
}
