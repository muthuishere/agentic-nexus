package store

// Run sources partition (M2): the evidence passages a run's answer was measured
// against, persisted with the run.
//
// Why this exists: the verifier gate produces a verdict from retrieved passages,
// but until now those passages lived only on the live SSE `done` event. Once the
// stream closed, an `unsupported` verdict was uninspectable — the one thing a
// grounded platform most needs to be able to show. The run row keeps the verdict;
// this partition keeps what the verdict was measured against.
//
// SECURITY / SIZE CONTRACT — passages are DOCUMENT TEXT, never credentials, and
// they are bounded: each passage is clipped to MaxRunSourceTextBytes and a run
// keeps at most MaxRunSources of them. Overflow is REPORTED (Dropped), not
// silently swallowed. The column holds one opaque JSON envelope, so the shape can
// grow without a schema change.

import (
	"database/sql"
	"encoding/json"
	"errors"
)

const (
	// MaxRunSourceTextBytes caps ONE stored passage. Retrieval passages are
	// paragraph-sized; anything larger is a document dump, not evidence.
	MaxRunSourceTextBytes = 8 << 10
	// MaxRunSources caps how many passages one run persists. A run that cites
	// more than this has a retrieval problem, not an evidence problem.
	MaxRunSources = 64
	// truncationMark is appended to a clipped passage so a reader can tell the
	// difference between "the document ends here" and "we stopped storing".
	truncationMark = "…[truncated]"
)

// RunSource is one persisted evidence passage. It mirrors grounding.Passage,
// which this package deliberately does not import: the store holds data, and the
// grounding package holds retrieval.
type RunSource struct {
	Source string `json:"source"`
	Text   string `json:"text"`
	// Truncated reports that Text was clipped to the storage cap.
	Truncated bool `json:"truncated,omitempty"`
}

// RunSources is a run's persisted evidence.
type RunSources struct {
	Sources []RunSource `json:"sources"`
	// Dropped counts passages the per-run cap omitted (0 in the normal case).
	Dropped int `json:"dropped"`
}

// capRunSources applies the storage caps. It is the ONLY way passages enter the
// partition, so no writer can bypass the bound.
func capRunSources(in []RunSource) RunSources {
	out := RunSources{}
	if len(in) > MaxRunSources {
		out.Dropped = len(in) - MaxRunSources
		in = in[:MaxRunSources]
	}
	out.Sources = make([]RunSource, 0, len(in))
	for _, p := range in {
		if len(p.Text) > MaxRunSourceTextBytes {
			keep := MaxRunSourceTextBytes - len(truncationMark)
			// Clip on a rune boundary so the stored text stays valid UTF-8.
			for keep > 0 && !isUTF8Start(p.Text[keep]) {
				keep--
			}
			p.Text = p.Text[:keep] + truncationMark
			p.Truncated = true
		}
		out.Sources = append(out.Sources, p)
	}
	return out
}

// isUTF8Start reports whether b can begin a UTF-8 encoded rune.
func isUTF8Start(b byte) bool { return b&0xC0 != 0x80 }

// SaveRunSources persists (replacing) the evidence for one run. Saving no
// passages is a clean no-op: a run that retrieved nothing has nothing to show.
func (s *Store) SaveRunSources(runID string, sources []RunSource) error {
	if len(sources) == 0 {
		return nil
	}
	capped := capRunSources(sources)
	raw, err := json.Marshal(capped)
	if err != nil {
		return err
	}
	_, err = s.exec(`
INSERT INTO run_sources (run_id, sources, created_at) VALUES (?, ?, ?)
ON CONFLICT(run_id) DO UPDATE SET
	sources = excluded.sources, created_at = excluded.created_at`,
		runID, string(raw), ts(s.now()))
	return err
}

// RunSources returns one run's persisted evidence. A run with none (or an
// unknown run id) is empty, not an error.
func (s *Store) RunSources(runID string) (RunSources, error) {
	var raw string
	err := s.queryRow(`SELECT sources FROM run_sources WHERE run_id=?`, runID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return RunSources{Sources: []RunSource{}}, nil
	}
	if err != nil {
		return RunSources{}, err
	}
	var out RunSources
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return RunSources{}, err
	}
	if out.Sources == nil {
		out.Sources = []RunSource{}
	}
	return out, nil
}
