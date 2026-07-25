/**
 * Small helpers for the agent-write and budget surfaces.
 *
 * They exist so every consumer answers two questions the same way, because both
 * have a wrong answer that looks reasonable.
 */

import type { AgentSummary, Budget } from "./types.js";

/**
 * isEditable answers "may I offer an edit control for this agent?".
 *
 * It reads the server's `editable` flag and does NOT re-derive it from `managed`.
 * Re-deriving is the trap: an absent `managed:` key means editable *today*, so a
 * client that reimplements the rule will disagree with the server the day the
 * default changes — and it will disagree by offering a control that 409s.
 */
export function isEditable(agent: Pick<AgentSummary, "editable"> | undefined): boolean {
  return agent?.editable === true;
}

/**
 * formatBurn renders a budget's burn as a percentage.
 *
 * An unlimited counter (`limit_usd: 0`) has no burn to speak of — the server sends
 * 0 rather than +Inf — so it renders as "no limit" instead of a misleading "0%",
 * which would read as "nothing spent".
 */
export function formatBurn(b: Pick<Budget, "limit_usd" | "burn">): string {
  if (!(b.limit_usd > 0)) return "no limit";
  return `${Math.round(b.burn * 100)}%`;
}
