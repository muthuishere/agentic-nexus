package grounding

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/muthuishere/citenexus/golang/gate"
	"github.com/muthuishere/citenexus/golang/result"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

// ScorerName is the scores-partition scorer id for the deterministic gate.
const ScorerName = "grounded-gate"

// ClaimVerdict is the per-claim outcome. SourceIdx indexes the evidence slice
// of the FIRST passage supporting the claim, or -1 (citenexus single-EU
// discipline: one passage supports a claim, never stitched across several).
type ClaimVerdict struct {
	Text      string `json:"text"`
	Supported bool   `json:"supported"`
	SourceIdx int    `json:"source_idx"`
}

// Verdict is the whole-answer outcome.
type Verdict struct {
	Supported bool           `json:"supported"`
	Claims    []ClaimVerdict `json:"claims"`
}

// Unsupported lists the texts of unsupported claims.
func (v Verdict) Unsupported() []string {
	var out []string
	for _, c := range v.Claims {
		if !c.Supported {
			out = append(out, c.Text)
		}
	}
	return out
}

// sentenceRE splits on sentence-final punctuation runs — the tripwire-grade
// claim splitter (the gate is extractive-strict, not a truth oracle; that is
// why annotate, not refuse, is the default).
var sentenceRE = regexp.MustCompile(`[^.!?]+[.!?]*`)

// citationRE matches the annotations a well-behaved grounded agent adds to its
// own sentences: "[source: faq.md]", "[faq.md]", "(see the FAQ)". They are
// metadata ABOUT a claim, never part of it, and they can never appear in the
// evidence — so leaving them in the text handed to the gate makes an agent that
// cites its source fail verification for citing its source. Found by a real
// provider run: a verbatim answer plus "[source: faq.md]" came back unsupported.
var citationRE = regexp.MustCompile(`\[[^\]\n]*\]|\((?i:source|see)[^)\n]*\)`)

// stripCitations removes citation annotations from an answer BEFORE it is split
// into claims. Order matters: the sentence splitter breaks on ".", so
// "[source: faq.md]" would otherwise be torn into "[source: faq." and "md]" —
// two fragments that no longer look like a citation and are checked as claims.
func stripCitations(s string) string {
	return strings.TrimSpace(citationRE.ReplaceAllString(s, " "))
}

// hasContent reports whether s carries at least one letter or digit. A model
// closing a quote after the period ("… Reset Password.\"") leaves a fragment of
// pure punctuation, which is not a claim and must never be reported as one.
func hasContent(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func splitClaims(answer string) []string {
	var out []string
	for _, m := range sentenceRE.FindAllString(answer, -1) {
		if s := strings.TrimSpace(m); hasContent(s) {
			out = append(out, s)
		}
	}
	return out
}

// Verify splits answer into sentence claims and checks each with the
// deterministic citenexus gate against every evidence passage; a claim passes
// when any single passage supports it. Zero LLM calls.
func Verify(answer string, evidence []string) Verdict {
	claims := splitClaims(stripCitations(answer))
	v := Verdict{Supported: true, Claims: make([]ClaimVerdict, 0, len(claims))}
	for _, c := range claims {
		cv := ClaimVerdict{Text: c, Supported: false, SourceIdx: -1}
		for i, passage := range evidence {
			if gate.IsSupported(c, passage) {
				cv.Supported = true
				cv.SourceIdx = i
				break
			}
		}
		if !cv.Supported {
			v.Supported = false
		}
		v.Claims = append(v.Claims, cv)
	}
	return v
}

// hasRelevantEvidence is the refusal gate: true when at least one passage
// shares a content token with the answer.
func hasRelevantEvidence(answer string, evidence []string) bool {
	for _, passage := range evidence {
		if gate.HasRelevanceOverlap(answer, passage) {
			return true
		}
	}
	return false
}

// GateOutcome is the Run-boundary gating result (design D3).
type GateOutcome struct {
	// Answer is the (possibly annotated or replaced) final answer.
	Answer string
	// Verdict is "supported" | "unsupported" | "refused" | "no-evidence" | "off".
	Verdict string
	// Reason is a short human-readable explanation (score row reason).
	Reason string
	// Value is the score value: 1 supported, 0 otherwise.
	Value float64
}

// Gate applies the verifier at the Run boundary per mode:
//
//	off      — answer passes through, verdict "off";
//	annotate — unsupported claims are flagged inline (default);
//	refuse   — additionally, an answer with NO relevant evidence at all is
//	           replaced by the citenexus pinned refusal.
//
// An empty evidence buffer with a non-off mode yields verdict "no-evidence"
// (annotate leaves the answer alone; refuse replaces it).
func Gate(mode manifest.VerifyMode, answer string, evidence []string) GateOutcome {
	if mode == manifest.VerifyOff || strings.TrimSpace(answer) == "" {
		return GateOutcome{Answer: answer, Verdict: "off", Reason: "verifier off", Value: 1}
	}
	if len(evidence) == 0 || !hasRelevantEvidence(stripCitations(answer), evidence) {
		verdict := "no-evidence"
		reason := "no relevant evidence captured during the run"
		if mode == manifest.VerifyRefuse {
			return GateOutcome{Answer: result.RefusalAnswer, Verdict: "refused", Reason: reason, Value: 0}
		}
		return GateOutcome{
			Answer:  answer + "\n\n[grounding: no relevant evidence was captured for this answer]",
			Verdict: verdict,
			Reason:  reason,
			Value:   0,
		}
	}
	v := Verify(answer, evidence)
	if v.Supported {
		return GateOutcome{Answer: answer, Verdict: "supported", Reason: "all claims supported by evidence", Value: 1}
	}
	flagged := v.Unsupported()
	return GateOutcome{
		Answer:  answer + "\n\n[unsupported claims: " + strings.Join(flagged, " | ") + "]",
		Verdict: "unsupported",
		Reason:  "unsupported claims: " + strings.Join(flagged, " | "),
		Value:   0,
	}
}
