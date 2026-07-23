package s7llmjudge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// JudgeScorer is the LLM-as-judge scorer: it renders a rubric prompt for the
// run, asks an OpenAI-chat-completions-shaped endpoint for a strict-JSON
// verdict, and armors the parse (fence stripping, prose tolerance, one retry
// with an error hint).
type JudgeScorer struct {
	// BaseURL of the judge endpoint (no trailing slash); the scorer POSTs to
	// BaseURL + "/v1/chat/completions".
	BaseURL string
	// Model name sent upstream.
	Model string
	// Criteria injected into the rubric, e.g. helpfulness, correctness,
	// groundedness. Defaults to those three when empty.
	Criteria []string
	// Client defaults to http.DefaultClient.
	Client *http.Client
	// Now defaults to time.Now; injectable for tests.
	Now func() time.Time
}

// Name implements Scorer.
func (j *JudgeScorer) Name() string { return "llm-judge" }

// judgeVerdict is the strict JSON shape the judge model must emit.
type judgeVerdict struct {
	Score   *float64 `json:"score"`
	Verdict string   `json:"verdict"`
	Reason  string   `json:"reason"`
}

func (j *JudgeScorer) criteria() []string {
	if len(j.Criteria) > 0 {
		return j.Criteria
	}
	return []string{"helpfulness", "correctness", "groundedness"}
}

// rubricPrompt renders the judge instruction for one run.
func (j *JudgeScorer) rubricPrompt(run RunRecord) string {
	var b strings.Builder
	b.WriteString("You are an evaluation judge. Assess the agent's answer on these criteria: ")
	b.WriteString(strings.Join(j.criteria(), ", "))
	b.WriteString(".\n\n")
	fmt.Fprintf(&b, "INPUT:\n%s\n\nANSWER:\n%s\n", run.Input, run.Output)
	if len(run.Evidence) > 0 {
		b.WriteString("\nEVIDENCE:\n")
		for i, e := range run.Evidence {
			fmt.Fprintf(&b, "[%d] %s\n", i+1, e)
		}
	}
	b.WriteString("\nRespond with STRICT JSON only, no prose, no code fences:\n")
	b.WriteString(`{"score": <0..1>, "verdict": "<pass|fail|partial>", "reason": "<one sentence>"}`)
	return b.String()
}

// Score implements Scorer. It calls the judge once; if the response cannot be
// parsed into the strict JSON shape it retries exactly once, re-asking with an
// error hint appended.
func (j *JudgeScorer) Score(ctx context.Context, run RunRecord) (Score, error) {
	prompt := j.rubricPrompt(run)
	raw, err := j.complete(ctx, prompt)
	if err != nil {
		return Score{}, fmt.Errorf("judge call: %w", err)
	}
	v, perr := parseVerdict(raw)
	if perr != nil {
		hint := prompt + fmt.Sprintf(
			"\n\nYour previous reply could not be parsed (%v). Reply again with ONLY the JSON object, nothing else.", perr)
		raw, err = j.complete(ctx, hint)
		if err != nil {
			return Score{}, fmt.Errorf("judge retry call: %w", err)
		}
		v, perr = parseVerdict(raw)
		if perr != nil {
			return Score{}, fmt.Errorf("judge output unparseable after retry: %w", perr)
		}
	}
	now := time.Now
	if j.Now != nil {
		now = j.Now
	}
	return Score{
		Scorer:    j.Name(),
		RunID:     run.RunID,
		Value:     clamp01(*v.Score),
		Verdict:   v.Verdict,
		Reason:    v.Reason,
		CreatedAt: now().UTC(),
	}, nil
}

// complete does one chat-completions round trip and returns the first
// choice's message content.
func (j *JudgeScorer) complete(ctx context.Context, prompt string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model": j.Model,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		j.BaseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	client := j.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upstream status %d: %s", resp.StatusCode, truncate(string(data), 200))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("decode chat response: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("no choices in chat response")
	}
	return out.Choices[0].Message.Content, nil
}

// fenceRE strips a leading ``` or ```json fence line and a trailing ``` line.
var fenceRE = regexp.MustCompile("(?s)```(?:json)?\\s*(.*?)\\s*```")

// parseVerdict extracts the strict JSON verdict from a judge reply. Armor
// layers, in order: (1) direct unmarshal; (2) unwrap a markdown code fence;
// (3) scan for the first balanced {...} object anywhere in the text and try
// that. A missing/out-of-shape "score" field is a parse failure.
func parseVerdict(raw string) (judgeVerdict, error) {
	candidates := []string{strings.TrimSpace(raw)}
	if m := fenceRE.FindStringSubmatch(raw); m != nil {
		candidates = append(candidates, m[1])
	}
	if obj := firstJSONObject(raw); obj != "" {
		candidates = append(candidates, obj)
	}
	var lastErr error
	for _, c := range candidates {
		var v judgeVerdict
		if err := json.Unmarshal([]byte(c), &v); err != nil {
			lastErr = err
			continue
		}
		if v.Score == nil {
			lastErr = fmt.Errorf("json object has no numeric \"score\" field")
			continue
		}
		return v, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no JSON object found")
	}
	return judgeVerdict{}, fmt.Errorf("parse verdict from %q: %w", truncate(raw, 120), lastErr)
}

// firstJSONObject returns the first balanced-brace {...} span in s, or "".
// Brace counting ignores braces inside JSON strings.
func firstJSONObject(s string) string {
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return ""
	}
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return ""
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
