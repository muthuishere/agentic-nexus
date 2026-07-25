-- M0 core partitions: conversations, stored_agents, runs, scores, schedules.
-- Written IF NOT EXISTS so it is a no-op against a database created by the M0
-- inline schema.
CREATE TABLE IF NOT EXISTS conversations (
	id         TEXT PRIMARY KEY,
	messages   TEXT NOT NULL,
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
	value      {{real}} NOT NULL,
	verdict    TEXT NOT NULL,
	reason     TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (run_id, scorer)
);
CREATE INDEX IF NOT EXISTS idx_scores_agent ON scores(agent, scorer);
CREATE TABLE IF NOT EXISTS schedules (
	id         {{serial}},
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
