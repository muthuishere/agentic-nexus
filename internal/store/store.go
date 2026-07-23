// Package store is the platform's single SQLite database with domain
// partitions (ADR 0001 decision 5): conversations (the toolnexus
// ConversationStore seam), stored_agents, runs, scores, schedules.
//
// Pure-Go driver (modernc.org/sqlite) keeps the single-static-binary promise.
// One connection (MaxOpenConns(1)) + busy_timeout serializes writers — the S8
// spike lesson. All timestamps are RFC3339Nano UTC.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Run statuses.
const (
	RunRunning   = "running"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
)

// ScheduleSource records who created a schedule row.
type ScheduleSource string

const (
	ScheduleSourceManifest ScheduleSource = "manifest"
	ScheduleSourceTool     ScheduleSource = "tool"
)

const schema = `
CREATE TABLE IF NOT EXISTS conversations (
	id       TEXT PRIMARY KEY,
	messages TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS stored_agents (
	name          TEXT PRIMARY KEY,
	dir           TEXT NOT NULL,
	manifest_hash TEXT NOT NULL,
	compiled_at   TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS runs (
	id          TEXT PRIMARY KEY,
	agent       TEXT NOT NULL,
	prompt      TEXT NOT NULL,
	status      TEXT NOT NULL,
	answer      TEXT NOT NULL DEFAULT '',
	tokens      INTEGER NOT NULL DEFAULT 0,
	turns       INTEGER NOT NULL DEFAULT 0,
	verdict     TEXT NOT NULL DEFAULT '',
	started_at  TEXT NOT NULL,
	finished_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_runs_agent ON runs(agent, started_at);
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
CREATE INDEX IF NOT EXISTS idx_scores_agent ON scores(agent, scorer);
CREATE TABLE IF NOT EXISTS schedules (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	agent      TEXT NOT NULL,
	cron       TEXT NOT NULL,
	prompt     TEXT NOT NULL,
	source     TEXT NOT NULL,
	next_run   TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS schedule_ticks (
	schedule_id INTEGER NOT NULL,
	due         TEXT NOT NULL,
	fired_at    TEXT NOT NULL,
	PRIMARY KEY (schedule_id, due)
);
`

// Store is the composite platform store.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the platform database at path and ensures
// the schema. Use ":memory:" for hermetic tests.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("ensure schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTS(v string) (time.Time, error) { return time.Parse(time.RFC3339Nano, v) }

// ---- runs ----

// Run is one row of the runs partition.
type Run struct {
	ID         string     `json:"id"`
	Agent      string     `json:"agent"`
	Prompt     string     `json:"prompt"`
	Status     string     `json:"status"`
	Answer     string     `json:"answer"`
	Tokens     int        `json:"tokens"`
	Turns      int        `json:"turns"`
	Verdict    string     `json:"verdict"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// RunFilter narrows ListRuns; zero values mean "no filter".
type RunFilter struct {
	Agent  string
	Status string
	Limit  int
}

// CreateRun inserts the initial (running) run row.
func (s *Store) CreateRun(r Run) error {
	_, err := s.db.Exec(`INSERT INTO runs (id, agent, prompt, status, started_at) VALUES (?, ?, ?, ?, ?)`,
		r.ID, r.Agent, r.Prompt, r.Status, ts(r.StartedAt))
	return err
}

// FinishRun records a run's terminal state.
func (s *Store) FinishRun(id, status, answer string, tokens, turns int, verdict string, finished time.Time) error {
	res, err := s.db.Exec(`UPDATE runs SET status=?, answer=?, tokens=?, turns=?, verdict=?, finished_at=? WHERE id=?`,
		status, answer, tokens, turns, verdict, ts(finished), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("run %s not found", id)
	}
	return nil
}

// GetRun returns one run row.
func (s *Store) GetRun(id string) (Run, error) {
	row := s.db.QueryRow(`SELECT id, agent, prompt, status, answer, tokens, turns, verdict, started_at, finished_at FROM runs WHERE id=?`, id)
	return scanRun(row)
}

// ListRuns returns runs newest-first, honoring the filter.
func (s *Store) ListRuns(f RunFilter) ([]Run, error) {
	q := `SELECT id, agent, prompt, status, answer, tokens, turns, verdict, started_at, finished_at FROM runs`
	var conds []string
	var args []any
	if f.Agent != "" {
		conds = append(conds, "agent=?")
		args = append(args, f.Agent)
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
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type rowScanner interface{ Scan(dest ...any) error }

func scanRun(row rowScanner) (Run, error) {
	var r Run
	var started string
	var finished sql.NullString
	if err := row.Scan(&r.ID, &r.Agent, &r.Prompt, &r.Status, &r.Answer, &r.Tokens, &r.Turns, &r.Verdict, &started, &finished); err != nil {
		return Run{}, err
	}
	t, err := parseTS(started)
	if err != nil {
		return Run{}, err
	}
	r.StartedAt = t
	if finished.Valid {
		ft, err := parseTS(finished.String)
		if err != nil {
			return Run{}, err
		}
		r.FinishedAt = &ft
	}
	return r, nil
}

// ---- scores ----

// Score is one row of the scores partition (S7 shape).
type Score struct {
	RunID     string    `json:"run_id"`
	Agent     string    `json:"agent"`
	Scorer    string    `json:"scorer"`
	Value     float64   `json:"value"`
	Verdict   string    `json:"verdict"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

// SaveScore upserts one score on (run_id, scorer).
func (s *Store) SaveScore(sc Score) error {
	_, err := s.db.Exec(`
INSERT INTO scores (run_id, agent, scorer, value, verdict, reason, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(run_id, scorer) DO UPDATE SET
	value = excluded.value, verdict = excluded.verdict,
	reason = excluded.reason, created_at = excluded.created_at`,
		sc.RunID, sc.Agent, sc.Scorer, sc.Value, sc.Verdict, sc.Reason, ts(sc.CreatedAt))
	return err
}

// ScoresByRun returns all scores for one run, ordered by scorer.
func (s *Store) ScoresByRun(runID string) ([]Score, error) {
	rows, err := s.db.Query(`SELECT run_id, agent, scorer, value, verdict, reason, created_at FROM scores WHERE run_id=? ORDER BY scorer`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Score
	for rows.Next() {
		var sc Score
		var created string
		if err := rows.Scan(&sc.RunID, &sc.Agent, &sc.Scorer, &sc.Value, &sc.Verdict, &sc.Reason, &created); err != nil {
			return nil, err
		}
		if sc.CreatedAt, err = parseTS(created); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// AgentScoreAverage returns the mean value and count for (agent, scorer).
func (s *Store) AgentScoreAverage(agent, scorer string) (avg float64, n int, err error) {
	row := s.db.QueryRow(`SELECT COALESCE(AVG(value), 0), COUNT(*) FROM scores WHERE agent=? AND scorer=?`, agent, scorer)
	err = row.Scan(&avg, &n)
	return avg, n, err
}

// ---- conversations (toolnexus ConversationStore seam) ----

// Conversations returns the conversations partition as a toolnexus-compatible
// ConversationStore (Get returns nil for an absent id).
func (s *Store) Conversations() *ConversationStore {
	return &ConversationStore{db: s.db}
}

// ConversationStore implements toolnexus's two-method ConversationStore over
// the conversations partition. Transcripts are stored as one JSON array per id.
type ConversationStore struct {
	db *sql.DB
}

// Get returns the stored transcript for id, or nil when none exists.
func (c *ConversationStore) Get(id string) ([]any, error) {
	var raw string
	err := c.db.QueryRow(`SELECT messages FROM conversations WHERE id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var msgs []any
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		return nil, fmt.Errorf("conversation %s corrupt: %w", id, err)
	}
	return msgs, nil
}

// Save persists the (updated) transcript for id.
func (c *ConversationStore) Save(id string, messages []any) error {
	raw, err := json.Marshal(messages)
	if err != nil {
		return err
	}
	_, err = c.db.Exec(`
INSERT INTO conversations (id, messages, updated_at) VALUES (?, ?, ?)
ON CONFLICT(id) DO UPDATE SET messages = excluded.messages, updated_at = excluded.updated_at`,
		id, string(raw), ts(time.Now()))
	return err
}

// ---- stored agents ----

// StoredAgent is one discovered-folder registry row.
type StoredAgent struct {
	Name         string    `json:"name"`
	Dir          string    `json:"dir"`
	ManifestHash string    `json:"manifest_hash"`
	CompiledAt   time.Time `json:"compiled_at"`
}

// UpsertStoredAgent records (or refreshes) a discovered agent folder.
func (s *Store) UpsertStoredAgent(a StoredAgent) error {
	_, err := s.db.Exec(`
INSERT INTO stored_agents (name, dir, manifest_hash, compiled_at) VALUES (?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET dir = excluded.dir,
	manifest_hash = excluded.manifest_hash, compiled_at = excluded.compiled_at`,
		a.Name, a.Dir, a.ManifestHash, ts(a.CompiledAt))
	return err
}

// DeleteStoredAgent removes a registry row.
func (s *Store) DeleteStoredAgent(name string) error {
	_, err := s.db.Exec(`DELETE FROM stored_agents WHERE name=?`, name)
	return err
}

// ListStoredAgents returns the registry ordered by name.
func (s *Store) ListStoredAgents() ([]StoredAgent, error) {
	rows, err := s.db.Query(`SELECT name, dir, manifest_hash, compiled_at FROM stored_agents ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredAgent
	for rows.Next() {
		var a StoredAgent
		var compiled string
		if err := rows.Scan(&a.Name, &a.Dir, &a.ManifestHash, &compiled); err != nil {
			return nil, err
		}
		if a.CompiledAt, err = parseTS(compiled); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---- schedules ----

// Schedule is one durable cron job.
type Schedule struct {
	ID        int64          `json:"id"`
	Agent     string         `json:"agent"`
	Cron      string         `json:"cron"`
	Prompt    string         `json:"prompt"`
	Source    ScheduleSource `json:"source"`
	NextRun   time.Time      `json:"next_run"`
	CreatedAt time.Time      `json:"created_at"`
}

// CreateSchedule inserts a schedule and returns its id.
func (s *Store) CreateSchedule(sc Schedule) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO schedules (agent, cron, prompt, source, next_run, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		sc.Agent, sc.Cron, sc.Prompt, string(sc.Source), ts(sc.NextRun), ts(sc.CreatedAt))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// DeleteSchedule removes one schedule.
func (s *Store) DeleteSchedule(id int64) error {
	_, err := s.db.Exec(`DELETE FROM schedules WHERE id=?`, id)
	return err
}

// DeleteManifestSchedules removes an agent's manifest-sourced schedules
// (tool-created ones survive recompiles).
func (s *Store) DeleteManifestSchedules(agent string) error {
	_, err := s.db.Exec(`DELETE FROM schedules WHERE agent=? AND source=?`, agent, string(ScheduleSourceManifest))
	return err
}

// ListSchedules returns schedules (optionally for one agent), oldest first.
func (s *Store) ListSchedules(agent string) ([]Schedule, error) {
	q := `SELECT id, agent, cron, prompt, source, next_run, created_at FROM schedules`
	var args []any
	if agent != "" {
		q += ` WHERE agent=?`
		args = append(args, agent)
	}
	q += ` ORDER BY id`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		var sc Schedule
		var src, next, created string
		if err := rows.Scan(&sc.ID, &sc.Agent, &sc.Cron, &sc.Prompt, &src, &next, &created); err != nil {
			return nil, err
		}
		sc.Source = ScheduleSource(src)
		if sc.NextRun, err = parseTS(next); err != nil {
			return nil, err
		}
		if sc.CreatedAt, err = parseTS(created); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// SetScheduleNextRun persists a schedule's next due time.
func (s *Store) SetScheduleNextRun(id int64, next time.Time) error {
	_, err := s.db.Exec(`UPDATE schedules SET next_run=? WHERE id=?`, ts(next), id)
	return err
}

// RecordTick records one fired tick for (schedule, due). It returns false —
// with no error — when that tick was already recorded, which is exactly the
// no-double-fire guarantee across restarts.
func (s *Store) RecordTick(scheduleID int64, due time.Time) (bool, error) {
	res, err := s.db.Exec(`INSERT OR IGNORE INTO schedule_ticks (schedule_id, due, fired_at) VALUES (?, ?, ?)`,
		scheduleID, ts(due), ts(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
