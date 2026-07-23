package s4gatehook

import (
	"context"
	"strings"
	"testing"

	"github.com/muthuishere/citenexus/golang/result"
)

// Shared evidence: an extractive-friendly passage. The gate demands EVERY
// answer token (stopwords included) appear in the single cited passage, so
// "supported" claims must be near-verbatim.
var invoiceEvidence = []string{
	"The invoice total was 4200 rupees and it was paid on 12 March.",
	"Alice said Bob did not sign the contract.",
}

func TestVerify(t *testing.T) {
	cases := []struct {
		name          string
		answer        string
		evidence      []string
		wantSupported bool
		wantClaims    int
		// per-claim expectations, aligned with split order
		wantClaimSupported []bool
		wantSourceIdx      []int
	}{
		{
			name:               "fully supported multi-claim answer",
			answer:             "The invoice was paid on 12 March. The invoice total was 4200 rupees.",
			evidence:           invoiceEvidence,
			wantSupported:      true,
			wantClaims:         2,
			wantClaimSupported: []bool{true, true},
			wantSourceIdx:      []int{0, 0},
		},
		{
			name:               "one fabricated claim flagged",
			answer:             "The invoice was paid on 12 March. The invoice was cancelled in April.",
			evidence:           invoiceEvidence,
			wantSupported:      false,
			wantClaims:         2,
			wantClaimSupported: []bool{true, false},
			wantSourceIdx:      []int{0, -1},
		},
		{
			name:               "no evidence at all",
			answer:             "The invoice was paid on 12 March.",
			evidence:           nil,
			wantSupported:      false,
			wantClaims:         1,
			wantClaimSupported: []bool{false},
			wantSourceIdx:      []int{-1},
		},
		{
			// KNOWN FALSE POSITIVE of the token-subset gate: negation flip.
			// Every token of the claim occurs in passage 1, so the gate calls
			// it supported even though the passage asserts the opposite.
			name:               "false positive: negation flip passes the gate",
			answer:             "Bob did sign the contract.",
			evidence:           invoiceEvidence,
			wantSupported:      true,
			wantClaims:         1,
			wantClaimSupported: []bool{true},
			wantSourceIdx:      []int{1},
		},
		{
			// KNOWN FALSE NEGATIVE: a semantically true paraphrase fails
			// because "bill", "came", "rs" are not tokens of the passage.
			name:               "false negative: paraphrase fails the gate",
			answer:             "The bill came to Rs 4200.",
			evidence:           invoiceEvidence,
			wantSupported:      false,
			wantClaims:         1,
			wantClaimSupported: []bool{false},
			wantSourceIdx:      []int{-1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := Verify(tc.answer, tc.evidence)
			if v.Supported != tc.wantSupported {
				t.Fatalf("Supported = %v, want %v (claims: %+v)", v.Supported, tc.wantSupported, v.Claims)
			}
			if len(v.Claims) != tc.wantClaims {
				t.Fatalf("got %d claims, want %d: %+v", len(v.Claims), tc.wantClaims, v.Claims)
			}
			for i, c := range v.Claims {
				if c.Supported != tc.wantClaimSupported[i] {
					t.Errorf("claim %d %q Supported = %v, want %v", i, c.Text, c.Supported, tc.wantClaimSupported[i])
				}
				if c.SourceIdx != tc.wantSourceIdx[i] {
					t.Errorf("claim %d %q SourceIdx = %d, want %d", i, c.Text, c.SourceIdx, tc.wantSourceIdx[i])
				}
			}
		})
	}
}

func openaiResponse(content string) map[string]any {
	return map[string]any{
		"choices": []any{
			map[string]any{"message": map[string]any{"content": content}},
		},
	}
}

func TestGateHook(t *testing.T) {
	cases := []struct {
		name     string
		answer   string
		evidence []string
		// want: "pass" (unchanged), "annotate" (flags appended), "refuse"
		want         string
		wantFlagText string // substring required in annotated content
	}{
		{
			name:     "fully supported answer passes through unchanged",
			answer:   "The invoice was paid on 12 March.",
			evidence: invoiceEvidence,
			want:     "pass",
		},
		{
			name:         "fabricated claim gets flagged",
			answer:       "The invoice was paid on 12 March. The invoice was cancelled in April.",
			evidence:     invoiceEvidence,
			want:         "annotate",
			wantFlagText: "[unsupported claims: The invoice was cancelled in April.]",
		},
		{
			name:     "no relevant evidence yields the pinned citenexus refusal",
			answer:   "Quantum flux capacitors reverse polarity under load.",
			evidence: invoiceEvidence,
			want:     "refuse",
		},
		{
			name:     "empty evidence yields the pinned citenexus refusal",
			answer:   "The invoice was paid on 12 March.",
			evidence: nil,
			want:     "refuse",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hook := GateHook(tc.evidence)
			resp := openaiResponse(tc.answer)
			if err := hook(context.Background(), AfterLLMEvent{Response: resp, Model: "fake", Turn: 1}); err != nil {
				t.Fatalf("hook error: %v", err)
			}
			got, ok := extractContent(resp)
			if !ok {
				t.Fatal("content vanished from response")
			}
			switch tc.want {
			case "pass":
				if got != tc.answer {
					t.Errorf("expected pass-through, content changed to %q", got)
				}
			case "annotate":
				if !strings.HasPrefix(got, tc.answer) {
					t.Errorf("annotated content lost original answer: %q", got)
				}
				if !strings.Contains(got, tc.wantFlagText) {
					t.Errorf("content %q missing flag %q", got, tc.wantFlagText)
				}
			case "refuse":
				// Exact equality with the citenexus pinned constant — the
				// whole point: we emit THEIR string, not a retyped copy.
				if got != result.RefusalAnswer {
					t.Errorf("refusal = %q, want exactly result.RefusalAnswer %q", got, result.RefusalAnswer)
				}
			}
		})
	}
}

// TestGateHookRefusedResultParity pins that result.Refused emits the same
// answer string the hook substitutes, so a future switch to returning the full
// Result envelope stays byte-identical.
func TestGateHookRefusedResultParity(t *testing.T) {
	r := result.Refused(result.TrustModeStrict)
	if r.Answer != result.RefusalAnswer {
		t.Fatalf("result.Refused answer %q != RefusalAnswer %q", r.Answer, result.RefusalAnswer)
	}
}

// TestGateHookSkipsNonTextTurns pins that tool-call / streamed-stub responses
// (no content string) are left alone.
func TestGateHookSkipsNonTextTurns(t *testing.T) {
	hook := GateHook(invoiceEvidence)
	resp := map[string]any{"streamed": true}
	if err := hook(context.Background(), AfterLLMEvent{Response: resp}); err != nil {
		t.Fatalf("hook error: %v", err)
	}
	if len(resp) != 1 || resp["streamed"] != true {
		t.Errorf("streamed stub was mutated: %v", resp)
	}
}
