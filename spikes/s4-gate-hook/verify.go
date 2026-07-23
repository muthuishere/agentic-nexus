// Package s4gatehook is spike S4 (ADR 0002): citenexus's deterministic
// faithfulness gate wired as an AfterLLM-shaped hook. Throwaway code — proves
// the verifier wedge works with zero LLM cost, and records where the toolnexus
// hook surface falls short (see hook.go).
package s4gatehook

import (
	"regexp"
	"strings"

	"github.com/muthuishere/citenexus/golang/gate"
)

// ClaimVerdict is the per-claim outcome. SourceIdx is the index into the
// evidence slice of the first passage that supports the claim, or -1 when no
// single passage does (mirrors citenexus per-claim single-EU discipline: a
// claim is supported by ONE passage, never stitched across several).
type ClaimVerdict struct {
	Text      string
	Supported bool
	SourceIdx int
}

// Verdict is the whole-answer outcome: Supported is true only when every
// claim is supported by some single evidence passage.
type Verdict struct {
	Supported bool
	Claims    []ClaimVerdict
}

// sentenceRE splits on sentence-final punctuation runs. Good enough for the
// spike; a real claim splitter is future work (abbreviations, lists, code).
var sentenceRE = regexp.MustCompile(`[^.!?]+[.!?]*`)

// splitClaims breaks an answer into claim candidates by sentence. Empty /
// whitespace-only fragments are dropped.
func splitClaims(answer string) []string {
	var out []string
	for _, m := range sentenceRE.FindAllString(answer, -1) {
		if s := strings.TrimSpace(m); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Verify splits answer into claims and checks each with gate.IsSupported
// against every evidence passage; a claim passes if any single passage
// supports it.
func Verify(answer string, evidence []string) Verdict {
	claims := splitClaims(answer)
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

// hasRelevantEvidence is the refusal gate: true when at least one evidence
// passage shares a content token with the answer (gate.HasRelevanceOverlap).
func hasRelevantEvidence(answer string, evidence []string) bool {
	for _, passage := range evidence {
		if gate.HasRelevanceOverlap(answer, passage) {
			return true
		}
	}
	return false
}
