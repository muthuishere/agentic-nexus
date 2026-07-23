package s7llmjudge

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/muthuishere/citenexus/golang/gate"
)

// GroundednessScorer is the deterministic scorer: it reuses the citenexus
// faithfulness gate (S4 approach) and scores a run as the fraction of answer
// sentences supported by any single evidence passage. Zero LLM calls.
type GroundednessScorer struct {
	// Now defaults to time.Now; injectable for tests.
	Now func() time.Time
}

// Name implements Scorer.
func (g *GroundednessScorer) Name() string { return "groundedness" }

// sentenceRE splits on sentence-final punctuation runs (same spike-grade
// splitter as S4; a real claim splitter is future work).
var sentenceRE = regexp.MustCompile(`[^.!?]+[.!?]*`)

func splitClaims(answer string) []string {
	var out []string
	for _, m := range sentenceRE.FindAllString(answer, -1) {
		if s := strings.TrimSpace(m); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Score implements Scorer. Per-claim single-passage discipline: a claim is
// supported when ONE evidence passage passes gate.IsSupported for it — never
// stitched across several passages.
func (g *GroundednessScorer) Score(_ context.Context, run RunRecord) (Score, error) {
	claims := splitClaims(run.Output)
	supported := 0
	for _, c := range claims {
		for _, passage := range run.Evidence {
			if gate.IsSupported(c, passage) {
				supported++
				break
			}
		}
	}
	value := 0.0
	if len(claims) > 0 {
		value = float64(supported) / float64(len(claims))
	}
	verdict := "fail"
	switch {
	case len(claims) > 0 && supported == len(claims):
		verdict = "pass"
	case supported > 0:
		verdict = "partial"
	}
	now := time.Now
	if g.Now != nil {
		now = g.Now
	}
	return Score{
		Scorer:    g.Name(),
		RunID:     run.RunID,
		Value:     value,
		Verdict:   verdict,
		Reason:    fmt.Sprintf("%d/%d answer sentences supported by evidence", supported, len(claims)),
		CreatedAt: now().UTC(),
	}, nil
}
