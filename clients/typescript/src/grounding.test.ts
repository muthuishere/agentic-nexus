import { describe, expect, it } from "vitest";

import { explainVerdict, flaggedClaims, gateScore, stripGateAnnotation } from "./grounding.js";
import type { Score } from "./types.js";

const score = (over: Partial<Score>): Score => ({
  run_id: "run-1",
  agent: "helper",
  scorer: "grounded-gate",
  value: 0,
  verdict: "unsupported",
  reason: "",
  created_at: "2026-07-25T00:00:00Z",
  ...over,
});

describe("explainVerdict", () => {
  it("says unsupported means NOT VERBATIM, not wrong", () => {
    const e = explainVerdict("unsupported");
    expect(e.meaning).toMatch(/NOT VERBATIM/);
    expect(e.meaning).toMatch(/does not mean the answer is wrong/);
    expect(e.attention).toBe(true);
  });

  it("does not present a disabled gate as approval", () => {
    expect(explainVerdict("off").meaning).toMatch(/unchecked, not approved/);
  });

  it("covers every verdict the gate can produce", () => {
    for (const v of ["supported", "unsupported", "no-evidence", "refused", "off"] as const) {
      expect(explainVerdict(v).verdict).toBe(v);
      expect(explainVerdict(v).meaning.length).toBeGreaterThan(20);
    }
    expect(explainVerdict("").label).toBe("not recorded");
  });
});

describe("flaggedClaims", () => {
  it("recovers the flagged sentences the gate wrote into the score reason", () => {
    const claims = flaggedClaims([score({ reason: "unsupported claims: The sky is green. | Cats fly." })]);
    expect(claims).toEqual(["The sky is green.", "Cats fly."]);
  });

  it("returns nothing rather than guessing on a supported run", () => {
    expect(flaggedClaims([score({ verdict: "supported", reason: "all claims supported by evidence" })])).toEqual([]);
    expect(flaggedClaims([score({ reason: "no relevant evidence captured during the run" })])).toEqual([]);
    expect(flaggedClaims(undefined)).toEqual([]);
  });

  it("ignores other scorers' rows", () => {
    expect(flaggedClaims([score({ scorer: "some-eval", reason: "unsupported claims: x" })])).toEqual([]);
  });
});

describe("gateScore", () => {
  it("finds the deterministic gate's row", () => {
    const rows = [score({ scorer: "other" }), score({ scorer: "grounded-gate" })];
    expect(gateScore(rows)?.scorer).toBe("grounded-gate");
    expect(gateScore([score({ scorer: "other" })])).toBeUndefined();
  });
});

describe("stripGateAnnotation", () => {
  it("separates the platform's appended note from the agent's answer", () => {
    const raw = "Reset it from Settings.\n\n[unsupported claims: Reset it from Settings.]";
    expect(stripGateAnnotation(raw)).toEqual({
      answer: "Reset it from Settings.",
      annotation: "unsupported claims: Reset it from Settings.",
    });
  });

  it("separates the no-evidence note too", () => {
    const raw = "Some answer.\n\n[grounding: no relevant evidence was captured for this answer]";
    expect(stripGateAnnotation(raw).annotation).toMatch(/^grounding:/);
  });

  it("leaves a clean answer untouched", () => {
    expect(stripGateAnnotation("Just an answer.")).toEqual({ answer: "Just an answer." });
  });
});
