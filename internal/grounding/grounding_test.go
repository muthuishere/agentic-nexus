package grounding

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/citenexus/golang/result"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

// ---- evidence buffer ----

func TestEvidenceBuffer(t *testing.T) {
	ev := NewEvidence()
	ev.Add(Passage{Source: "a.md", Text: "one"}, Passage{Source: "b.md", Text: "two"})
	if got := ev.Texts(); len(got) != 2 || got[0] != "one" {
		t.Fatalf("texts: %v", got)
	}
	ps := ev.Passages()
	ps[0].Text = "mutated"
	if ev.Passages()[0].Text != "one" {
		t.Fatal("Passages must return a copy")
	}
}

// ---- docs index + tool ----

func writeDocs(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDocsIndexQueryReturnsPassageWithSource(t *testing.T) {
	dir := writeDocs(t, map[string]string{
		"reset.md":  "To reset your password, open Settings and click Reset Password.",
		"other.md":  "Billing happens monthly on the first day.",
		"skip.json": `{"ignored": true}`,
	})
	idx, err := BuildDocsIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Len() != 2 {
		t.Fatalf("indexed %d chunks, want 2", idx.Len())
	}
	ps := idx.Query("reset password", 3)
	if len(ps) == 0 || ps[0].Source != "reset.md" || !strings.Contains(ps[0].Text, "Reset Password") {
		t.Fatalf("query: %+v", ps)
	}
}

func TestDocsIndexMissingDirDegrades(t *testing.T) {
	idx, err := BuildDocsIndex(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatal(err)
	}
	if idx.Len() != 0 || idx.Query("anything", 3) != nil {
		t.Fatal("missing dir must yield empty index")
	}
}

func TestDocsToolCapturesEvidence(t *testing.T) {
	dir := writeDocs(t, map[string]string{"reset.md": "To reset your password, open Settings."})
	idx, _ := BuildDocsIndex(dir)
	ev := NewEvidence()
	tool := DocsTool(idx, ev)
	res, err := tool.Execute(map[string]any{"query": "reset password"}, nil)
	if err != nil || res.IsError {
		t.Fatalf("execute: %v %+v", err, res)
	}
	if !strings.Contains(res.Output, "reset.md") {
		t.Fatalf("output lacks source: %q", res.Output)
	}
	if len(ev.Passages()) == 0 {
		t.Fatal("evidence not captured")
	}
}

func TestDocsToolEmptyCorpus(t *testing.T) {
	idx, _ := BuildDocsIndex(filepath.Join(t.TempDir(), "absent"))
	tool := DocsTool(idx, NewEvidence())
	res, err := tool.Execute(map[string]any{"query": "anything"}, nil)
	if err != nil || res.IsError {
		t.Fatalf("empty corpus must degrade, not error: %v %+v", err, res)
	}
	if !strings.Contains(res.Output, "no evidence") {
		t.Fatalf("output: %q", res.Output)
	}
}

// ---- code tool ----

func TestCodeToolTable(t *testing.T) {
	cases := []struct {
		name      string
		args      map[string]any
		runner    CommandRunner
		wantErr   bool
		wantInOut string
	}{
		{
			name: "happy path",
			args: map[string]any{"verb": "query", "query": "invoice tax"},
			runner: func(_ context.Context, dir string, args ...string) (string, error) {
				return "fact at file.go:10", nil
			},
			wantInOut: "fact at file.go:10",
		},
		{
			name:      "unknown verb",
			args:      map[string]any{"verb": "explode", "query": "x"},
			wantErr:   true,
			wantInOut: "unknown verb",
		},
		{
			name:      "missing query",
			args:      map[string]any{"verb": "query", "query": " "},
			wantErr:   true,
			wantInOut: "query is required",
		},
		{
			name: "missing binary degrades",
			args: map[string]any{"verb": "card", "query": "Foo"},
			runner: func(_ context.Context, dir string, args ...string) (string, error) {
				return "", errors.New("ctx-optimize is not installed (not on PATH)")
			},
			wantErr:   true,
			wantInOut: "not installed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := tc.runner
			tool := CodeTool("/repo", runner)
			res, err := tool.Execute(tc.args, nil)
			if err != nil {
				t.Fatalf("execute returned hard error: %v", err)
			}
			if res.IsError != tc.wantErr {
				t.Fatalf("IsError = %v, want %v (%+v)", res.IsError, tc.wantErr, res)
			}
			if !strings.Contains(res.Output, tc.wantInOut) {
				t.Fatalf("output %q lacks %q", res.Output, tc.wantInOut)
			}
		})
	}
}

// ---- verifier gate ----

func TestVerifyClaims(t *testing.T) {
	evidence := []string{
		"The parcel ships within two business days.",
		"Refunds are processed in seven days.",
	}
	v := Verify("The parcel ships within two business days. Unicorns deliver it.", evidence)
	if v.Supported {
		t.Fatal("must be unsupported")
	}
	if len(v.Claims) != 2 || !v.Claims[0].Supported || v.Claims[0].SourceIdx != 0 || v.Claims[1].Supported {
		t.Fatalf("claims: %+v", v.Claims)
	}
}

func TestGateTable(t *testing.T) {
	evidence := []string{"The parcel ships within two business days."}
	cases := []struct {
		name        string
		mode        manifest.VerifyMode
		answer      string
		evidence    []string
		wantVerdict string
		wantValue   float64
		wantAnswer  string // substring the final answer must contain
	}{
		{
			name: "off passes through", mode: manifest.VerifyOff,
			answer: "Anything goes.", evidence: nil,
			wantVerdict: "off", wantValue: 1, wantAnswer: "Anything goes.",
		},
		{
			name: "supported untouched", mode: manifest.VerifyAnnotate,
			answer: "The parcel ships within two business days.", evidence: evidence,
			wantVerdict: "supported", wantValue: 1, wantAnswer: "two business days.",
		},
		{
			name: "unsupported annotated", mode: manifest.VerifyAnnotate,
			answer: "The parcel ships within two business days. Unicorns deliver it overnight always.", evidence: evidence,
			wantVerdict: "unsupported", wantValue: 0, wantAnswer: "[unsupported claims:",
		},
		{
			name: "no evidence annotate keeps answer", mode: manifest.VerifyAnnotate,
			answer: "Something ungrounded entirely different.", evidence: nil,
			wantVerdict: "no-evidence", wantValue: 0, wantAnswer: "no relevant evidence",
		},
		{
			name: "no relevant evidence refused", mode: manifest.VerifyRefuse,
			answer: "Totally unrelated topic here.", evidence: evidence,
			wantVerdict: "refused", wantValue: 0, wantAnswer: result.RefusalAnswer,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Gate(tc.mode, tc.answer, tc.evidence)
			if got.Verdict != tc.wantVerdict || got.Value != tc.wantValue {
				t.Fatalf("outcome: %+v", got)
			}
			if !strings.Contains(got.Answer, tc.wantAnswer) {
				t.Fatalf("answer %q lacks %q", got.Answer, tc.wantAnswer)
			}
		})
	}
}

func TestGateAnnotateDoesNotRefuse(t *testing.T) {
	// Annotate mode must never replace the answer, even with zero relevance.
	got := Gate(manifest.VerifyAnnotate, "Completely unrelated words.", []string{"different passage text"})
	if got.Answer == result.RefusalAnswer {
		t.Fatal("annotate mode must never hard-refuse")
	}
}

// TestSplitClaimsDropsPunctuationOnlyFragments pins a defect found by a real
// end-to-end run: the model closed a quote after the period, and the trailing
// `"` was reported as its own unsupported "claim".
func TestSplitClaimsDropsPunctuationOnlyFragments(t *testing.T) {
	tests := []struct {
		name, answer string
		want         []string
	}{
		{
			name:   "closing quote after period",
			answer: `Open Settings and click "Reset Password."`,
			want:   []string{`Open Settings and click "Reset Password.`},
		},
		{
			name:   "trailing ellipsis and spaces",
			answer: "First claim. ... ",
			want:   []string{"First claim."},
		},
		{
			name:   "two real sentences survive",
			answer: "One thing happened. Another thing happened!",
			want:   []string{"One thing happened.", "Another thing happened!"},
		},
		{
			name:   "punctuation only",
			answer: `?!."`,
			want:   nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := splitClaims(tc.answer)
			if len(got) != len(tc.want) {
				t.Fatalf("claims = %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("claim %d = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestGateNeverFlagsAnEmptyClaim is the same defect at the Gate boundary.
func TestGateNeverFlagsAnEmptyClaim(t *testing.T) {
	out := Gate(manifest.VerifyAnnotate, `Open Settings and click "Unicorn Button."`, []string{"Open Settings and click Reset Password."})
	if strings.Contains(out.Reason, `| "`) || strings.HasSuffix(strings.TrimSpace(out.Reason), "|") {
		t.Fatalf("punctuation-only claim leaked into the annotation: %q", out.Reason)
	}
}

// TestCitedAnswersAreNotPunishedForCiting is a defect a real provider run found:
// the agent answered verbatim from the doc AND cited it — "… click Reset
// Password. [source: faq.md]" — and the gate flagged it unsupported, because the
// citation's tokens are not in the evidence. An agent doing the right thing must
// not fail verification for doing the right thing.
func TestCitedAnswersAreNotPunishedForCiting(t *testing.T) {
	const doc = "To reset your password, open Settings and click Reset Password."
	tests := []struct {
		name, answer string
		want         string
	}{
		{
			name:   "bracketed source citation",
			answer: "To reset your password, open Settings and click Reset Password. [source: faq.md]",
			want:   "supported",
		},
		{
			name:   "bare bracketed filename",
			answer: "To reset your password, open Settings and click Reset Password. [faq.md]",
			want:   "supported",
		},
		{
			name:   "parenthetical see-reference",
			answer: "To reset your password, open Settings and click Reset Password. (see the FAQ)",
			want:   "supported",
		},
		{
			name:   "a citation does not launder an unsupported claim",
			answer: "Refunds are approved automatically for everyone. [source: faq.md]",
			want:   "no-evidence",
		},
		{
			name:   "an unsupported sentence beside a cited one is still caught",
			answer: "To reset your password, open Settings and click Reset Password. [source: faq.md] Unicorns also approve refunds.",
			want:   "unsupported",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Gate(manifest.VerifyAnnotate, tc.answer, []string{doc})
			if got.Verdict != tc.want {
				t.Fatalf("verdict = %q, want %q (reason %q)", got.Verdict, tc.want, got.Reason)
			}
		})
	}
}

func TestClaimForCheckKeepsTheReportedTextIntact(t *testing.T) {
	const doc = "Open Settings to reset."
	out := Gate(manifest.VerifyAnnotate, "Open Settings to reset. [source: faq.md] Unicorns approve refunds. [source: faq.md]", []string{doc})
	// The flagged claim must read as the agent wrote it, citation included.
	if !strings.Contains(out.Reason, "Unicorns approve refunds.") {
		t.Fatalf("reason should quote the claim as written: %q", out.Reason)
	}
	if strings.Contains(out.Reason, "Open Settings to reset.") {
		t.Fatalf("the supported claim must not be flagged: %q", out.Reason)
	}
}
