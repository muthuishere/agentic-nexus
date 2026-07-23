// Package s7llmjudge is spike S7: the evals kernel. A Scorer interface with
// two implementations — an LLM-as-judge scorer (rubric prompt → strict JSON
// verdict, armored parse) and a deterministic groundedness scorer reusing the
// citenexus gate from S4 — plus SQLite persistence and the dashboard-shaped
// queries. Throwaway code; the interface shapes are the deliverable.
package s7llmjudge

import (
	"context"
	"time"
)

// Turn is one exchange in a run transcript.
type Turn struct {
	Role    string // "user" | "assistant" | "tool"
	Content string
}

// RunRecord is the unit of evaluation: one agent run, with the evidence the
// agent cited and the transcript that produced the output.
type RunRecord struct {
	RunID      string
	Agent      string
	Input      string
	Output     string
	Evidence   []string
	Transcript []Turn
}

// Score is one scorer's judgment of one run. Value is normalized 0..1.
type Score struct {
	Scorer    string
	RunID     string
	Value     float64
	Verdict   string
	Reason    string
	CreatedAt time.Time
}

// Scorer evaluates a run and produces a Score. Implementations must be safe
// for concurrent use.
type Scorer interface {
	Name() string
	Score(ctx context.Context, run RunRecord) (Score, error)
}
