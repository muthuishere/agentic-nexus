// Package store is the platform's single database with domain partitions
// (ADR 0001 decision 5): the M0 partitions — conversations (the toolnexus
// ConversationStore seam), stored_agents, runs, scores, schedules — plus the M1
// partitions in workflow.go, gateway.go, fleet.go and cost.go.
//
// Two drivers, one schema (M1 design D10): SQLite (modernc.org/sqlite, pure Go,
// the zero-config default that keeps the single-static-binary promise) and
// Postgres (pgx/v5) for a shared hub. Dialect differences live ONLY in
// dialect.go; migrations are ordered, embedded and idempotent (migrate.go).
//
// On SQLite one connection (MaxOpenConns(1)) + busy_timeout serializes writers —
// the S8 spike lesson. All timestamps are RFC3339Nano UTC text in both dialects.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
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

// Store is the composite platform store.
type Store struct {
	db  *sql.DB
	d   Dialect
	now func() time.Time
}

// Open opens (creating if needed) the platform database and applies the
// migrations. dsn is either a SQLite path (the default — ":memory:" for
// hermetic tests) or a Postgres URL ("postgres://..." / "postgresql://...").
func Open(dsn string) (*Store, error) {
	d := dialectOf(dsn)
	connStr := dsn
	if d == DialectSQLite {
		connStr = dsn + "?_pragma=busy_timeout(5000)"
	}
	db, err := sql.Open(d.driverName(), connStr)
	if err != nil {
		return nil, fmt.Errorf("open %s store: %w", d, err)
	}
	if d == DialectSQLite {
		// One writer: SQLite serializes writes anyway, and this removes
		// SQLITE_BUSY entirely (S8 lesson).
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(30 * time.Minute)
	}
	s := &Store{db: db, d: d, now: time.Now}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s store: %w", d, err)
	}
	return s, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

// Dialect reports which driver backs this store.
func (s *Store) Dialect() Dialect { return s.d }

// SetClock injects the clock used by every time-dependent READ in this store —
// node liveness and LLM-cache expiry — so those are testable without sleeping
// and without a background sweeper goroutine. Not safe to call concurrently with
// store use; call it right after Open.
func (s *Store) SetClock(f func() time.Time) {
	if f != nil {
		s.now = f
	}
}

// exec/query/queryRow are the ONLY paths to the database in this package: they
// rebind the canonical `?` placeholders for the active dialect.
func (s *Store) exec(q string, args ...any) (sql.Result, error) {
	return s.db.Exec(s.d.rebind(q), args...)
}

func (s *Store) query(q string, args ...any) (*sql.Rows, error) {
	return s.db.Query(s.d.rebind(q), args...)
}

func (s *Store) queryRow(q string, args ...any) *sql.Row {
	return s.db.QueryRow(s.d.rebind(q), args...)
}

// txw is a transaction with the same dialect-rebinding helpers as the Store, so
// read-modify-write paths (budget counters, roster replacement) stay atomic
// without duplicating placeholder handling.
type txw struct {
	tx *sql.Tx
	d  Dialect
}

func (w *txw) exec(q string, args ...any) (sql.Result, error) {
	return w.tx.Exec(w.d.rebind(q), args...)
}

func (w *txw) queryRow(q string, args ...any) *sql.Row {
	return w.tx.QueryRow(w.d.rebind(q), args...)
}

// inTx runs fn in a transaction, committing on success and rolling back on error.
func (s *Store) inTx(fn func(*txw) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(&txw{tx: tx, d: s.d}); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// insertReturningID inserts a row into a table with a generated integer id and
// returns it. SQLite uses LastInsertId, Postgres a RETURNING clause (pgx does
// not implement LastInsertId).
func (s *Store) insertReturningID(q string, args ...any) (int64, error) {
	if s.d == DialectPostgres {
		var id int64
		if err := s.queryRow(q+" RETURNING id", args...).Scan(&id); err != nil {
			return 0, err
		}
		return id, nil
	}
	res, err := s.exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// insertReturningID is the in-transaction twin of Store.insertReturningID, for
// read-modify-write paths (node enrolment, receipt ingest) that must allocate an
// id without leaving the transaction.
func (w *txw) insertReturningID(q string, args ...any) (int64, error) {
	if w.d == DialectPostgres {
		var id int64
		if err := w.queryRow(q+" RETURNING id", args...).Scan(&id); err != nil {
			return 0, err
		}
		return id, nil
	}
	res, err := w.exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTS(v string) (time.Time, error) { return time.Parse(time.RFC3339Nano, v) }

// nullTS renders an optional timestamp for a nullable TEXT column.
func nullTS(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ts(*t)
}

// nullString renders an optional identifier for a nullable TEXT column, so that
// "absent" is SQL NULL — several NULLs coexist under a UNIQUE index, an empty
// string does not.
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// parseNullTS reads a nullable timestamp column back.
func parseNullTS(v sql.NullString) (*time.Time, error) {
	if !v.Valid || v.String == "" {
		return nil, nil
	}
	t, err := parseTS(v.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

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
	_, err := s.exec(`INSERT INTO runs (id, agent, prompt, status, started_at) VALUES (?, ?, ?, ?, ?)`,
		r.ID, r.Agent, r.Prompt, r.Status, ts(r.StartedAt))
	return err
}

// FinishRun records a run's terminal state.
func (s *Store) FinishRun(id, status, answer string, tokens, turns int, verdict string, finished time.Time) error {
	res, err := s.exec(`UPDATE runs SET status=?, answer=?, tokens=?, turns=?, verdict=?, finished_at=? WHERE id=?`,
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
	row := s.queryRow(`SELECT id, agent, prompt, status, answer, tokens, turns, verdict, started_at, finished_at FROM runs WHERE id=?`, id)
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
	rows, err := s.query(q, args...)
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
	_, err := s.exec(`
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
	rows, err := s.query(`SELECT run_id, agent, scorer, value, verdict, reason, created_at FROM scores WHERE run_id=? ORDER BY scorer`, runID)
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
	row := s.queryRow(`SELECT COALESCE(AVG(value), 0), COUNT(*) FROM scores WHERE agent=? AND scorer=?`, agent, scorer)
	err = row.Scan(&avg, &n)
	return avg, n, err
}

// ---- conversations (toolnexus ConversationStore seam) ----

// Conversations returns the conversations partition as a toolnexus-compatible
// ConversationStore (Get returns nil for an absent id).
func (s *Store) Conversations() *ConversationStore {
	return &ConversationStore{st: s}
}

// ConversationStore implements toolnexus's two-method ConversationStore over
// the conversations partition. Transcripts are stored as one JSON array per id.
type ConversationStore struct {
	st *Store
}

// Get returns the stored transcript for id, or nil when none exists.
func (c *ConversationStore) Get(id string) ([]any, error) {
	var raw string
	err := c.st.queryRow(`SELECT messages FROM conversations WHERE id=?`, id).Scan(&raw)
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
	_, err = c.st.exec(`
INSERT INTO conversations (id, messages, updated_at) VALUES (?, ?, ?)
ON CONFLICT(id) DO UPDATE SET messages = excluded.messages, updated_at = excluded.updated_at`,
		id, string(raw), ts(c.st.now()))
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
	_, err := s.exec(`
INSERT INTO stored_agents (name, dir, manifest_hash, compiled_at) VALUES (?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET dir = excluded.dir,
	manifest_hash = excluded.manifest_hash, compiled_at = excluded.compiled_at`,
		a.Name, a.Dir, a.ManifestHash, ts(a.CompiledAt))
	return err
}

// DeleteStoredAgent removes a registry row.
func (s *Store) DeleteStoredAgent(name string) error {
	_, err := s.exec(`DELETE FROM stored_agents WHERE name=?`, name)
	return err
}

// ListStoredAgents returns the registry ordered by name.
func (s *Store) ListStoredAgents() ([]StoredAgent, error) {
	rows, err := s.query(`SELECT name, dir, manifest_hash, compiled_at FROM stored_agents ORDER BY name`)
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
	return s.insertReturningID(`INSERT INTO schedules (agent, cron, prompt, source, next_run, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		sc.Agent, sc.Cron, sc.Prompt, string(sc.Source), ts(sc.NextRun), ts(sc.CreatedAt))
}

// DeleteSchedule removes one schedule.
func (s *Store) DeleteSchedule(id int64) error {
	_, err := s.exec(`DELETE FROM schedules WHERE id=?`, id)
	return err
}

// DeleteManifestSchedules removes an agent's manifest-sourced schedules
// (tool-created ones survive recompiles).
func (s *Store) DeleteManifestSchedules(agent string) error {
	_, err := s.exec(`DELETE FROM schedules WHERE agent=? AND source=?`, agent, string(ScheduleSourceManifest))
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
	rows, err := s.query(q, args...)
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
	_, err := s.exec(`UPDATE schedules SET next_run=? WHERE id=?`, ts(next), id)
	return err
}

// RecordTick records one fired tick for (schedule, due). It returns false —
// with no error — when that tick was already recorded, which is exactly the
// no-double-fire guarantee across restarts.
func (s *Store) RecordTick(scheduleID int64, due time.Time) (bool, error) {
	res, err := s.exec(`INSERT INTO schedule_ticks (schedule_id, due, fired_at) VALUES (?, ?, ?)
ON CONFLICT (schedule_id, due) DO NOTHING`,
		scheduleID, ts(due), ts(s.now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
