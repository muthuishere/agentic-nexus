package s7llmjudge

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- fake judge upstream (OpenAI chat-completions shape) -------------------

// fakeJudge serves a queue of canned assistant replies, one per request, and
// records every prompt it received.
type fakeJudge struct {
	mu      sync.Mutex
	replies []string
	prompts []string
	srv     *httptest.Server
}

func newFakeJudge(t *testing.T, replies ...string) *fakeJudge {
	t.Helper()
	f := &fakeJudge{replies: replies}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		if len(req.Messages) > 0 {
			f.prompts = append(f.prompts, req.Messages[len(req.Messages)-1].Content)
		}
		var reply string
		if len(f.replies) > 0 {
			reply, f.replies = f.replies[0], f.replies[1:]
		}
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": reply}},
			},
		})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeJudge) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts)
}

func (f *fakeJudge) lastPrompt() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.prompts) == 0 {
		return ""
	}
	return f.prompts[len(f.prompts)-1]
}

// --- shared fixtures --------------------------------------------------------

var invoiceEvidence = []string{
	"The invoice total was 4200 rupees and it was paid on 12 March.",
	"Alice said Bob did not sign the contract.",
}

func invoiceRun(id, agent, output string) RunRecord {
	return RunRecord{
		RunID:    id,
		Agent:    agent,
		Input:    "When was the invoice paid and how much was it?",
		Output:   output,
		Evidence: invoiceEvidence,
		Transcript: []Turn{
			{Role: "user", Content: "When was the invoice paid?"},
			{Role: "assistant", Content: output},
		},
	}
}

// --- judge scorer: parse armor ---------------------------------------------

func TestJudgeScorerParsesResponseStyles(t *testing.T) {
	cases := []struct {
		name      string
		replies   []string
		wantCalls int
		wantValue float64
		wantVerd  string
		wantErr   bool
	}{
		{
			name:      "clean strict JSON",
			replies:   []string{`{"score": 0.9, "verdict": "pass", "reason": "grounded and helpful"}`},
			wantCalls: 1,
			wantValue: 0.9,
			wantVerd:  "pass",
		},
		{
			name: "fenced dirty JSON with surrounding prose",
			replies: []string{"Sure! Here is my evaluation:\n```json\n" +
				`{"score": 0.6, "verdict": "partial", "reason": "one claim unsupported"}` +
				"\n```\nHope that helps."},
			wantCalls: 1,
			wantValue: 0.6,
			wantVerd:  "partial",
		},
		{
			name: "garbage first then clean on retry",
			replies: []string{
				"I think the answer is pretty good, maybe an 8 out of 10?",
				`{"score": 0.8, "verdict": "pass", "reason": "solid after re-ask"}`,
			},
			wantCalls: 2,
			wantValue: 0.8,
			wantVerd:  "pass",
		},
		{
			name: "garbage twice fails",
			replies: []string{
				"no json here",
				"still no json here",
			},
			wantCalls: 2,
			wantErr:   true,
		},
		{
			name:      "prose-embedded bare JSON object",
			replies:   []string{`After careful review {"score": 1, "verdict": "pass", "reason": "verbatim"} is my verdict.`},
			wantCalls: 1,
			wantValue: 1.0,
			wantVerd:  "pass",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeJudge(t, tc.replies...)
			j := &JudgeScorer{BaseURL: fake.srv.URL, Model: "judge-1"}
			sc, err := j.Score(context.Background(), invoiceRun("r1", "invoice-agent", "The invoice was paid on 12 March."))
			if fake.calls() != tc.wantCalls {
				t.Fatalf("calls = %d, want %d", fake.calls(), tc.wantCalls)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got score %+v", sc)
				}
				return
			}
			if err != nil {
				t.Fatalf("Score: %v", err)
			}
			if sc.Value != tc.wantValue || sc.Verdict != tc.wantVerd {
				t.Fatalf("got value=%v verdict=%q, want value=%v verdict=%q", sc.Value, sc.Verdict, tc.wantValue, tc.wantVerd)
			}
			if sc.Scorer != "llm-judge" || sc.RunID != "r1" || sc.Reason == "" || sc.CreatedAt.IsZero() {
				t.Fatalf("score metadata incomplete: %+v", sc)
			}
			if tc.wantCalls == 2 && fake.lastPrompt() == fake.prompts[0] {
				t.Fatal("retry prompt should carry an error hint, got identical prompt")
			}
		})
	}
}

func TestJudgeRubricPromptContainsCriteriaAndRun(t *testing.T) {
	fake := newFakeJudge(t, `{"score": 0.5, "verdict": "partial", "reason": "ok"}`)
	j := &JudgeScorer{BaseURL: fake.srv.URL, Model: "judge-1", Criteria: []string{"correctness", "tone"}}
	run := invoiceRun("r-p", "invoice-agent", "The invoice was paid on 12 March.")
	if _, err := j.Score(context.Background(), run); err != nil {
		t.Fatalf("Score: %v", err)
	}
	p := fake.lastPrompt()
	for _, want := range []string{"correctness", "tone", run.Input, run.Output, invoiceEvidence[0], "STRICT JSON"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

// --- groundedness scorer ----------------------------------------------------

func TestGroundednessScorer(t *testing.T) {
	g := &GroundednessScorer{}
	cases := []struct {
		name      string
		output    string
		wantValue float64
		wantVerd  string
	}{
		{
			name:      "fully supported",
			output:    "The invoice was paid on 12 March. The invoice total was 4200 rupees.",
			wantValue: 1.0,
			wantVerd:  "pass",
		},
		{
			name:      "half fabricated",
			output:    "The invoice was paid on 12 March. The invoice was cancelled in April.",
			wantValue: 0.5,
			wantVerd:  "partial",
		},
		{
			name:      "fully fabricated",
			output:    "The shipment left the warehouse yesterday.",
			wantValue: 0.0,
			wantVerd:  "fail",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc, err := g.Score(context.Background(), invoiceRun("rg", "invoice-agent", tc.output))
			if err != nil {
				t.Fatalf("Score: %v", err)
			}
			if math.Abs(sc.Value-tc.wantValue) > 1e-9 {
				t.Fatalf("value = %v, want %v (reason: %s)", sc.Value, tc.wantValue, sc.Reason)
			}
			if sc.Verdict != tc.wantVerd {
				t.Fatalf("verdict = %q, want %q", sc.Verdict, tc.wantVerd)
			}
			if sc.Scorer != "groundedness" || sc.CreatedAt.IsZero() {
				t.Fatalf("score metadata incomplete: %+v", sc)
			}
		})
	}
}

// --- both scorers over the same run + persistence + aggregates --------------

func TestScorersPersistAndAggregate(t *testing.T) {
	store, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()
	ctx := context.Background()

	fake := newFakeJudge(t,
		`{"score": 0.9, "verdict": "pass", "reason": "good"}`,   // agent-a run-1
		`{"score": 0.7, "verdict": "partial", "reason": "meh"}`, // agent-a run-2
		`{"score": 0.4, "verdict": "fail", "reason": "bad"}`,    // agent-b run-3
	)
	judge := &JudgeScorer{BaseURL: fake.srv.URL, Model: "judge-1"}
	grounded := &GroundednessScorer{}
	scorers := []Scorer{judge, grounded}

	runs := []RunRecord{
		invoiceRun("run-1", "agent-a", "The invoice was paid on 12 March. The invoice total was 4200 rupees."),  // groundedness 1.0
		invoiceRun("run-2", "agent-a", "The invoice was paid on 12 March. The invoice was cancelled in April."), // groundedness 0.5
		invoiceRun("run-3", "agent-b", "The shipment left the warehouse yesterday."),                            // groundedness 0.0
	}
	for _, run := range runs {
		for _, s := range scorers {
			sc, err := s.Score(ctx, run)
			if err != nil {
				t.Fatalf("%s.Score(%s): %v", s.Name(), run.RunID, err)
			}
			if err := store.SaveScore(ctx, run, sc); err != nil {
				t.Fatalf("SaveScore(%s,%s): %v", run.RunID, s.Name(), err)
			}
		}
	}

	// Both scorers landed on the same run.
	got, err := store.ScoresByRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("ScoresByRun: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ScoresByRun(run-1) = %d scores, want 2", len(got))
	}
	byScorer := map[string]Score{}
	for _, sc := range got {
		byScorer[sc.Scorer] = sc
	}
	if v := byScorer["groundedness"].Value; v != 1.0 {
		t.Errorf("run-1 groundedness = %v, want 1.0", v)
	}
	if v := byScorer["llm-judge"].Value; v != 0.9 {
		t.Errorf("run-1 llm-judge = %v, want 0.9", v)
	}
	if byScorer["llm-judge"].CreatedAt.After(time.Now().Add(time.Minute)) {
		t.Error("created_at not persisted sanely")
	}

	// Per-agent aggregates.
	avgA, err := store.AvgByScorer(ctx, "agent-a")
	if err != nil {
		t.Fatalf("AvgByScorer(agent-a): %v", err)
	}
	if got, want := avgA["llm-judge"], 0.8; math.Abs(got-want) > 1e-9 {
		t.Errorf("agent-a llm-judge avg = %v, want %v", got, want)
	}
	if got, want := avgA["groundedness"], 0.75; math.Abs(got-want) > 1e-9 {
		t.Errorf("agent-a groundedness avg = %v, want %v", got, want)
	}
	avgB, err := store.AvgByScorer(ctx, "agent-b")
	if err != nil {
		t.Fatalf("AvgByScorer(agent-b): %v", err)
	}
	if got := avgB["llm-judge"]; got != 0.4 {
		t.Errorf("agent-b llm-judge avg = %v, want 0.4", got)
	}
	if got := avgB["groundedness"]; got != 0.0 {
		t.Errorf("agent-b groundedness avg = %v, want 0.0", got)
	}
}

// --- parser armor unit coverage ---------------------------------------------

func TestParseVerdictArmor(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantOK  bool
		wantVal float64
	}{
		{"clean", `{"score":0.5,"verdict":"partial","reason":"x"}`, true, 0.5},
		{"fenced", "```json\n{\"score\":0.5,\"verdict\":\"partial\",\"reason\":\"x\"}\n```", true, 0.5},
		{"fence no lang", "```\n{\"score\":1,\"verdict\":\"pass\",\"reason\":\"x\"}\n```", true, 1},
		{"prose wrapped", `Verdict below. {"score":0.25,"verdict":"fail","reason":"x"} Thanks!`, true, 0.25},
		{"braces in reason string", `{"score":0.5,"verdict":"partial","reason":"has {curly} braces"}`, true, 0.5},
		{"no score field", `{"verdict":"pass","reason":"x"}`, false, 0},
		{"pure prose", "an eight out of ten I would say", false, 0},
		{"empty", "", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := parseVerdict(tc.raw)
			if tc.wantOK != (err == nil) {
				t.Fatalf("err = %v, wantOK = %v", err, tc.wantOK)
			}
			if tc.wantOK && *v.Score != tc.wantVal {
				t.Fatalf("score = %v, want %v", *v.Score, tc.wantVal)
			}
		})
	}
}
