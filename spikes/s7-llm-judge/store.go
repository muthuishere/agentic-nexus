package s7llmjudge

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// Store persists scores in SQLite and answers the dashboard-shaped queries.
type Store struct {
	db *sql.DB
}

// OpenStore opens (or creates) the scores database at path and ensures the
// schema. Use ":memory:" for tests.
func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	const schema = `
CREATE TABLE IF NOT EXISTS scores (
	run_id     TEXT NOT NULL,
	agent      TEXT NOT NULL,
	scorer     TEXT NOT NULL,
	value      REAL NOT NULL,
	verdict    TEXT NOT NULL,
	reason     TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (run_id, scorer)
);
CREATE INDEX IF NOT EXISTS idx_scores_agent ON scores(agent, scorer);`
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("ensure schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

// SaveScore upserts one score for a run; agent comes from the run record so
// per-agent aggregates need no join.
func (s *Store) SaveScore(ctx context.Context, run RunRecord, sc Score) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO scores (run_id, agent, scorer, value, verdict, reason, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(run_id, scorer) DO UPDATE SET
	value = excluded.value, verdict = excluded.verdict,
	reason = excluded.reason, created_at = excluded.created_at`,
		sc.RunID, run.Agent, sc.Scorer, sc.Value, sc.Verdict, sc.Reason,
		sc.CreatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// ScoresByRun returns all scores for one run, ordered by scorer name.
func (s *Store) ScoresByRun(ctx context.Context, runID string) ([]Score, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT scorer, run_id, value, verdict, reason, created_at
FROM scores WHERE run_id = ? ORDER BY scorer`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Score
	for rows.Next() {
		var sc Score
		var created string
		if err := rows.Scan(&sc.Scorer, &sc.RunID, &sc.Value, &sc.Verdict, &sc.Reason, &created); err != nil {
			return nil, err
		}
		if sc.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
			return nil, fmt.Errorf("parse created_at %q: %w", created, err)
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// AvgByScorer returns the per-scorer average value across all runs of one
// agent — the dashboard aggregate shape.
func (s *Store) AvgByScorer(ctx context.Context, agent string) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT scorer, AVG(value) FROM scores WHERE agent = ? GROUP BY scorer`, agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var scorer string
		var avg float64
		if err := rows.Scan(&scorer, &avg); err != nil {
			return nil, err
		}
		out[scorer] = avg
	}
	return out, rows.Err()
}
