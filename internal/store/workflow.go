package store

// Workflow partitions: the durable write-ahead log the workflow engine runs on
// (M1 design D2). Every write is an upsert, so the engine can record a run or a
// step as often as it likes without ever creating a duplicate row, and a resume
// after a crash is just a read of this log.

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Workflow run statuses.
const (
	WorkflowRunning   = "running"
	WorkflowSucceeded = "succeeded"
	WorkflowFailed    = "failed"
	WorkflowSuspended = "suspended"
)

// Workflow step statuses.
const (
	StepRunning = "running"
	StepDone    = "done"
	StepFailed  = "failed"
	StepSkipped = "skipped"
	StepWaiting = "waiting"
)

// WorkflowRun is one row of the workflow_runs partition. Input and Output are
// opaque JSON snapshots — the store never interprets them.
type WorkflowRun struct {
	ID          string     `json:"id"`
	Workflow    string     `json:"workflow"`
	Tenant      string     `json:"tenant,omitempty"`
	Status      string     `json:"status"`
	Input       string     `json:"input,omitempty"`
	Output      string     `json:"output,omitempty"`
	Error       string     `json:"error,omitempty"`
	WaitingStep string     `json:"waiting_step,omitempty"` // set while suspended on a wait step
	StartedAt   time.Time  `json:"started_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
}

// WorkflowRunFilter narrows ListWorkflowRuns; zero values mean "no filter".
type WorkflowRunFilter struct {
	Workflow string
	Tenant   string
	Status   string
	Limit    int
}

// WorkflowStep is one row of the workflow_steps partition, keyed
// (run_id, step_id).
type WorkflowStep struct {
	RunID      string     `json:"run_id"`
	StepID     string     `json:"step_id"`
	Kind       string     `json:"kind,omitempty"`
	Status     string     `json:"status"`
	Attempt    int        `json:"attempt"`
	Input      string     `json:"input,omitempty"`
	Output     string     `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
	Verdict    string     `json:"verdict,omitempty"` // per-step grounding gate verdict
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// WorkflowEvent is one append-only entry of the workflow_events log.
type WorkflowEvent struct {
	ID      int64     `json:"id"`
	RunID   string    `json:"run_id"`
	StepID  string    `json:"step_id,omitempty"`
	Type    string    `json:"type"`
	Payload string    `json:"payload,omitempty"`
	At      time.Time `json:"at"`
}

// UpsertWorkflowRun inserts or updates a workflow run. started_at is preserved
// on update: only the first write establishes when the run began.
func (s *Store) UpsertWorkflowRun(r WorkflowRun) error {
	_, err := s.exec(`
INSERT INTO workflow_runs (id, workflow, tenant, status, input, output, error, waiting_step, started_at, updated_at, finished_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	workflow = excluded.workflow, tenant = excluded.tenant, status = excluded.status,
	input = excluded.input, output = excluded.output, error = excluded.error,
	waiting_step = excluded.waiting_step, updated_at = excluded.updated_at,
	finished_at = excluded.finished_at`,
		r.ID, r.Workflow, r.Tenant, r.Status, r.Input, r.Output, r.Error, r.WaitingStep,
		ts(r.StartedAt), ts(r.UpdatedAt), nullTS(r.FinishedAt))
	return err
}

const workflowRunCols = `id, workflow, tenant, status, input, output, error, waiting_step, started_at, updated_at, finished_at`

// GetWorkflowRun returns one run; ok is false when the id is unknown.
func (s *Store) GetWorkflowRun(id string) (WorkflowRun, bool, error) {
	r, err := scanWorkflowRun(s.queryRow(`SELECT `+workflowRunCols+` FROM workflow_runs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkflowRun{}, false, nil
	}
	if err != nil {
		return WorkflowRun{}, false, err
	}
	return r, true, nil
}

// ListWorkflowRuns returns runs newest-first, honoring the filter.
func (s *Store) ListWorkflowRuns(f WorkflowRunFilter) ([]WorkflowRun, error) {
	q := `SELECT ` + workflowRunCols + ` FROM workflow_runs`
	var conds []string
	var args []any
	if f.Workflow != "" {
		conds = append(conds, "workflow=?")
		args = append(args, f.Workflow)
	}
	if f.Tenant != "" {
		conds = append(conds, "tenant=?")
		args = append(args, f.Tenant)
	}
	if f.Status != "" {
		conds = append(conds, "status=?")
		args = append(args, f.Status)
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY started_at DESC, id DESC"
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkflowRun
	for rows.Next() {
		r, err := scanWorkflowRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanWorkflowRun(row rowScanner) (WorkflowRun, error) {
	var r WorkflowRun
	var started, updated string
	var finished sql.NullString
	if err := row.Scan(&r.ID, &r.Workflow, &r.Tenant, &r.Status, &r.Input, &r.Output, &r.Error,
		&r.WaitingStep, &started, &updated, &finished); err != nil {
		return WorkflowRun{}, err
	}
	var err error
	if r.StartedAt, err = parseTS(started); err != nil {
		return WorkflowRun{}, err
	}
	if r.UpdatedAt, err = parseTS(updated); err != nil {
		return WorkflowRun{}, err
	}
	if r.FinishedAt, err = parseNullTS(finished); err != nil {
		return WorkflowRun{}, err
	}
	return r, nil
}

// UpsertWorkflowStep records a step's state. The engine calls it twice per step
// — `running` before execution, then the terminal state with the output
// snapshot — and exactly one row per (run, step) results.
func (s *Store) UpsertWorkflowStep(st WorkflowStep) error {
	_, err := s.exec(`
INSERT INTO workflow_steps (run_id, step_id, kind, status, attempt, input, output, error, verdict, started_at, finished_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (run_id, step_id) DO UPDATE SET
	kind = excluded.kind, status = excluded.status, attempt = excluded.attempt,
	input = excluded.input, output = excluded.output, error = excluded.error,
	verdict = excluded.verdict, finished_at = excluded.finished_at`,
		st.RunID, st.StepID, st.Kind, st.Status, st.Attempt, st.Input, st.Output, st.Error,
		st.Verdict, ts(st.StartedAt), nullTS(st.FinishedAt))
	return err
}

const workflowStepCols = `run_id, step_id, kind, status, attempt, input, output, error, verdict, started_at, finished_at`

// WorkflowSteps returns a run's step log in execution order (start time, then
// step id) — the read a resume performs.
func (s *Store) WorkflowSteps(runID string) ([]WorkflowStep, error) {
	rows, err := s.query(`SELECT `+workflowStepCols+` FROM workflow_steps WHERE run_id=? ORDER BY started_at, step_id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkflowStep
	for rows.Next() {
		st, err := scanWorkflowStep(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// GetWorkflowStep returns one step; ok is false when it has never been recorded.
func (s *Store) GetWorkflowStep(runID, stepID string) (WorkflowStep, bool, error) {
	st, err := scanWorkflowStep(s.queryRow(`SELECT `+workflowStepCols+` FROM workflow_steps WHERE run_id=? AND step_id=?`, runID, stepID))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkflowStep{}, false, nil
	}
	if err != nil {
		return WorkflowStep{}, false, err
	}
	return st, true, nil
}

func scanWorkflowStep(row rowScanner) (WorkflowStep, error) {
	var st WorkflowStep
	var started string
	var finished sql.NullString
	if err := row.Scan(&st.RunID, &st.StepID, &st.Kind, &st.Status, &st.Attempt, &st.Input,
		&st.Output, &st.Error, &st.Verdict, &started, &finished); err != nil {
		return WorkflowStep{}, err
	}
	var err error
	if st.StartedAt, err = parseTS(started); err != nil {
		return WorkflowStep{}, err
	}
	if st.FinishedAt, err = parseNullTS(finished); err != nil {
		return WorkflowStep{}, err
	}
	return st, nil
}

// AppendWorkflowEvent appends one entry to a run's event log and returns its id.
func (s *Store) AppendWorkflowEvent(e WorkflowEvent) (int64, error) {
	at := e.At
	if at.IsZero() {
		at = s.now()
	}
	return s.insertReturningID(`INSERT INTO workflow_events (run_id, step_id, type, payload, at) VALUES (?, ?, ?, ?, ?)`,
		e.RunID, e.StepID, e.Type, e.Payload, ts(at))
}

// WorkflowEvents returns a run's event log in append order.
func (s *Store) WorkflowEvents(runID string) ([]WorkflowEvent, error) {
	rows, err := s.query(`SELECT id, run_id, step_id, type, payload, at FROM workflow_events WHERE run_id=? ORDER BY id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkflowEvent
	for rows.Next() {
		var e WorkflowEvent
		var at string
		if err := rows.Scan(&e.ID, &e.RunID, &e.StepID, &e.Type, &e.Payload, &at); err != nil {
			return nil, err
		}
		var err error
		if e.At, err = parseTS(at); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
