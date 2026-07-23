package kernel

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Run statuses.
const (
	RunRunning   = "running"
	RunSuspended = "suspended"
	RunDone      = "done"
	RunFailed    = "failed"
)

// Step statuses.
const (
	StepRunning = "running"
	StepWaiting = "waiting"
	StepDone    = "done"
	StepFailed  = "failed"
)

const schema = `
CREATE TABLE IF NOT EXISTS runs (
	id         TEXT PRIMARY KEY,
	workflow   TEXT NOT NULL,
	status     TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS steps (
	run_id     TEXT NOT NULL,
	step_id    TEXT NOT NULL,
	status     TEXT NOT NULL,
	output     TEXT,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (run_id, step_id)
);
CREATE TABLE IF NOT EXISTS events (
	run_id  TEXT NOT NULL,
	event   TEXT NOT NULL,
	payload TEXT,
	PRIMARY KEY (run_id, event)
);
`

// StepState is a snapshot row from the steps table.
type StepState struct {
	Status string
	Output map[string]any
}

// Store is the SQLite write-ahead snapshot store. A mutex serializes writers
// (parallel step goroutines share one connection).
type Store struct {
	mu sync.Mutex
	db *sql.DB
}

// OpenStore opens (creating if needed) the snapshot database at path.
func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// CreateRun inserts a new run in status running.
func (s *Store) CreateRun(runID, workflow string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		`INSERT INTO runs (id, workflow, status, created_at, updated_at) VALUES (?,?,?,?,?)`,
		runID, workflow, RunRunning, now(), now())
	return err
}

// SetRunStatus updates a run's status.
func (s *Store) SetRunStatus(runID, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE runs SET status=?, updated_at=? WHERE id=?`, status, now(), runID)
	return err
}

// GetRun returns a run's workflow name and status.
func (s *Store) GetRun(runID string) (workflow, status string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.db.QueryRow(`SELECT workflow, status FROM runs WHERE id=?`, runID).
		Scan(&workflow, &status)
	return
}

// SetStep upserts a step transition. Every transition hits disk BEFORE the
// engine proceeds — this is the write-ahead property resume depends on.
func (s *Store) SetStep(runID, stepID, status string, output map[string]any) error {
	var outJSON any
	if output != nil {
		b, err := json.Marshal(output)
		if err != nil {
			return err
		}
		outJSON = string(b)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
		INSERT INTO steps (run_id, step_id, status, output, updated_at) VALUES (?,?,?,?,?)
		ON CONFLICT (run_id, step_id) DO UPDATE SET
			status=excluded.status, output=excluded.output, updated_at=excluded.updated_at`,
		runID, stepID, status, outJSON, now())
	return err
}

// LoadSteps returns all recorded step states for a run.
func (s *Store) LoadSteps(runID string) (map[string]StepState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT step_id, status, output FROM steps WHERE run_id=?`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := map[string]StepState{}
	for rows.Next() {
		var id, status string
		var out sql.NullString
		if err := rows.Scan(&id, &status, &out); err != nil {
			return nil, err
		}
		st := StepState{Status: status}
		if out.Valid && out.String != "" {
			if err := json.Unmarshal([]byte(out.String), &st.Output); err != nil {
				return nil, fmt.Errorf("step %s output: %w", id, err)
			}
		}
		states[id] = st
	}
	return states, rows.Err()
}

// PutEvent records a resume-event payload for a run.
func (s *Store) PutEvent(runID, event string, payload map[string]any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.db.Exec(`
		INSERT INTO events (run_id, event, payload) VALUES (?,?,?)
		ON CONFLICT (run_id, event) DO UPDATE SET payload=excluded.payload`,
		runID, event, string(b))
	return err
}

// GetEvent returns a recorded event payload, if any.
func (s *Store) GetEvent(runID, event string) (map[string]any, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var payload string
	err := s.db.QueryRow(`SELECT payload FROM events WHERE run_id=? AND event=?`, runID, event).
		Scan(&payload)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		return nil, false, err
	}
	return m, true, nil
}
