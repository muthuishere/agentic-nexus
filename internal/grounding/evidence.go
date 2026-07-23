// Package grounding is the GroundingSource adapter family (ADR 0001
// decision 4): citenexus folder-mode retrieval over an agent's docs/, a
// ctx-optimize CLI wrapper for codebases, and the deterministic verifier
// gate applied at the platform's Run boundary (AfterLLM upstream is
// observe-only — S4 friction #5). Zero LLM calls anywhere in this package.
package grounding

import (
	"sync"
)

// Passage is one captured evidence passage with its source.
type Passage struct {
	Source string `json:"source"`
	Text   string `json:"text"`
}

// Evidence is a per-run buffer of passages returned by grounding tools
// during the run. Safe for concurrent use (tool calls may run concurrently).
type Evidence struct {
	mu       sync.Mutex
	passages []Passage
}

// NewEvidence returns an empty buffer.
func NewEvidence() *Evidence { return &Evidence{} }

// Add appends passages to the buffer.
func (e *Evidence) Add(ps ...Passage) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.passages = append(e.passages, ps...)
}

// Passages returns a copy of the captured passages.
func (e *Evidence) Passages() []Passage {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Passage, len(e.passages))
	copy(out, e.passages)
	return out
}

// Texts returns just the passage texts (the gate's input shape).
func (e *Evidence) Texts() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.passages))
	for i, p := range e.passages {
		out[i] = p.Text
	}
	return out
}
