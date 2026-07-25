/**
 * Reading a grounding verdict HONESTLY.
 *
 * The gate (`internal/grounding`) is a deterministic, zero-LLM tripwire for
 * EXTRACTIVE answers. It splits the answer into sentences and asks, per
 * sentence, "is this present in one single retrieved passage?". So:
 *
 *   `unsupported` means NOT VERBATIM, not WRONG.
 *
 * A paraphrase of a correct passage is flagged. `docs/run-anywhere.md` says the
 * same thing, and any UI that renders "unsupported" as "hallucination" is lying
 * to its user. These helpers exist so every surface says it the same way.
 */

import type { Score, Verdict } from "./types.js";

/** The scores-partition scorer id the deterministic gate writes. */
export const GROUNDED_GATE_SCORER = "grounded-gate";

export interface VerdictExplanation {
  verdict: Verdict;
  /** Short label for a badge. */
  label: string;
  /** One-sentence honest meaning. */
  meaning: string;
  /** Whether this verdict is a reason to look closer (not a reason to distrust). */
  attention: boolean;
}

export function explainVerdict(verdict: Verdict): VerdictExplanation {
  switch (verdict) {
    case "supported":
      return {
        verdict,
        label: "supported",
        meaning: "Every sentence was found, close to verbatim, in one retrieved passage.",
        attention: false,
      };
    case "unsupported":
      return {
        verdict,
        label: "unsupported",
        meaning:
          "At least one sentence was not found verbatim in any single retrieved passage. " +
          "That means NOT VERBATIM — paraphrase is flagged too. It does not mean the answer is wrong.",
        attention: true,
      };
    case "no-evidence":
      return {
        verdict,
        label: "no evidence",
        meaning:
          "No relevant passage was retrieved during the run, so there was nothing to check the answer against. " +
          "The answer was not judged either way.",
        attention: true,
      };
    case "refused":
      return {
        verdict,
        label: "refused",
        meaning:
          "The agent runs in `refuse` mode and no relevant evidence was retrieved, " +
          "so the answer was replaced by the pinned refusal.",
        attention: true,
      };
    case "off":
      return {
        verdict,
        label: "gate off",
        meaning: "This agent declares `verify: off`, so no grounding check ran. The answer is unchecked, not approved.",
        attention: false,
      };
    default:
      return {
        verdict,
        label: verdict === "" ? "not recorded" : String(verdict),
        meaning: "No grounding verdict was recorded for this run.",
        attention: false,
      };
  }
}

const CLAIMS_PREFIX = "unsupported claims: ";

/**
 * flaggedClaims recovers the flagged sentences from a gate score row.
 *
 * The gate writes them into the score `reason` as
 * `"unsupported claims: <a> | <b>"` (`grounding.Gate`), and also appends the
 * same list to the answer text. There is no structured field for them on any
 * route today — that is an API gap, and this parser is the workaround, not the
 * design. It returns [] rather than guessing when the shape does not match.
 */
export function flaggedClaims(scores: Score[] | undefined): string[] {
  for (const s of scores ?? []) {
    if (s.scorer !== GROUNDED_GATE_SCORER) continue;
    const reason = s.reason ?? "";
    if (!reason.startsWith(CLAIMS_PREFIX)) continue;
    return reason
      .slice(CLAIMS_PREFIX.length)
      .split(" | ")
      .map((c) => c.trim())
      .filter((c) => c.length > 0);
  }
  return [];
}

/** The gate's score row for a run, if it has one. */
export function gateScore(scores: Score[] | undefined): Score | undefined {
  return (scores ?? []).find((s) => s.scorer === GROUNDED_GATE_SCORER);
}

const ANNOTATION_RE = /\n\n\[(unsupported claims:[^\]]*|grounding:[^\]]*)\]\s*$/;

/**
 * stripGateAnnotation separates the gate's appended annotation from the answer
 * the model produced, so a UI can show the answer cleanly and the annotation as
 * what it is: the platform's own note, not the agent's words.
 */
export function stripGateAnnotation(answer: string): { answer: string; annotation?: string } {
  const m = ANNOTATION_RE.exec(answer ?? "");
  if (!m) return { answer: answer ?? "" };
  return { answer: answer.slice(0, m.index), annotation: m[1] };
}
