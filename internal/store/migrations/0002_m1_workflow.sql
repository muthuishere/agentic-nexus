-- M1 workflow partitions (design D2: durability is a write-ahead step log).
-- workflow_steps is keyed (run_id, step_id) so a step is upserted `running`
-- before it executes and `done`/`failed` with its output snapshot after; resume
-- reads this log and skips what is already done.
CREATE TABLE IF NOT EXISTS workflow_runs (
	id            TEXT PRIMARY KEY,
	workflow      TEXT NOT NULL,
	tenant        TEXT NOT NULL DEFAULT '',
	status        TEXT NOT NULL,
	input         TEXT NOT NULL DEFAULT '',
	output        TEXT NOT NULL DEFAULT '',
	error         TEXT NOT NULL DEFAULT '',
	waiting_step  TEXT NOT NULL DEFAULT '',
	started_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL,
	finished_at   TEXT
);
CREATE INDEX IF NOT EXISTS idx_workflow_runs_workflow ON workflow_runs(workflow, started_at);
CREATE INDEX IF NOT EXISTS idx_workflow_runs_status ON workflow_runs(status, started_at);
CREATE TABLE IF NOT EXISTS workflow_steps (
	run_id      TEXT NOT NULL,
	step_id     TEXT NOT NULL,
	kind        TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL,
	attempt     INTEGER NOT NULL DEFAULT 0,
	input       TEXT NOT NULL DEFAULT '',
	output      TEXT NOT NULL DEFAULT '',
	error       TEXT NOT NULL DEFAULT '',
	verdict     TEXT NOT NULL DEFAULT '',
	started_at  TEXT NOT NULL,
	finished_at TEXT,
	PRIMARY KEY (run_id, step_id)
);
CREATE TABLE IF NOT EXISTS workflow_events (
	id      {{serial}},
	run_id  TEXT NOT NULL,
	step_id TEXT NOT NULL DEFAULT '',
	type    TEXT NOT NULL,
	payload TEXT NOT NULL DEFAULT '',
	at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_workflow_events_run ON workflow_events(run_id, id);
