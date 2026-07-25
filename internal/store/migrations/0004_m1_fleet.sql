-- M1 fleet partitions (design D6: replace-set roster, per-node tokens, and
-- liveness derived at READ time from last_seen — no sweeper).
--
-- SECURITY: token_hash holds a DIGEST of the per-node token, never the token
-- itself; the hub returns the token value to the node once, at enrolment, and
-- nothing persists it. The shared enrolment secret is never stored here at all.
CREATE TABLE IF NOT EXISTS nodes (
	id          TEXT PRIMARY KEY,
	tenant      TEXT NOT NULL DEFAULT '',
	name        TEXT NOT NULL DEFAULT '',
	version     TEXT NOT NULL DEFAULT '',
	addr        TEXT NOT NULL DEFAULT '',
	token_hash  TEXT NOT NULL DEFAULT '',
	labels      TEXT NOT NULL DEFAULT '',
	enrolled_at TEXT NOT NULL,
	last_seen   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_nodes_tenant ON nodes(tenant, name);

-- The roster: replaced wholesale on every enrolment, so removing a folder on the
-- node removes the agent from the fleet view.
CREATE TABLE IF NOT EXISTS node_agents (
	node_id       TEXT NOT NULL,
	name          TEXT NOT NULL,
	description   TEXT NOT NULL DEFAULT '',
	manifest_hash TEXT NOT NULL DEFAULT '',
	updated_at    TEXT NOT NULL,
	PRIMARY KEY (node_id, name)
);

-- Run receipts ingested from nodes. Keyed by (id) and carrying the agent NAME,
-- deliberately WITHOUT a foreign key to node_agents, so history outlives roster
-- replacement.
CREATE TABLE IF NOT EXISTS node_runs (
	id          TEXT PRIMARY KEY,
	node_id     TEXT NOT NULL DEFAULT '',
	tenant      TEXT NOT NULL DEFAULT '',
	agent       TEXT NOT NULL,
	status      TEXT NOT NULL,
	prompt      TEXT NOT NULL DEFAULT '',
	answer      TEXT NOT NULL DEFAULT '',
	verdict     TEXT NOT NULL DEFAULT '',
	tokens      INTEGER NOT NULL DEFAULT 0,
	started_at  TEXT NOT NULL,
	finished_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_node_runs_agent ON node_runs(tenant, agent, started_at);
CREATE INDEX IF NOT EXISTS idx_node_runs_node ON node_runs(node_id, started_at);
