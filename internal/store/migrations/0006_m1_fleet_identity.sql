-- M1 fleet identity correction (design D6, and the contract internal/hub's
-- Registry actually needs).
--
-- 0004 keyed a node by a caller-supplied GLOBAL text id and resolved conflicts on
-- it. That contradicts D6: a node's identity is (tenant, name) — unique per
-- tenant only, never globally — and two tenants may both own "laptop-muthu". It
-- also gave the fleet no way to authenticate a node call by the digest of its
-- per-node token, which is the ONLY credential-shaped thing the hub ever holds.
--
-- This partition has never shipped (M1 is in flight; nothing outside
-- internal/store read it), so the tables are recreated with the right shape
-- rather than back-filled through a chain of ALTERs.
--
-- SECURITY: token_hash holds the sha256 DIGEST of the per-node token, never the
-- token itself. The hub returns the token value to the node once, at enrolment,
-- and nothing persists it. The shared enrolment secret is never stored at all.
DROP TABLE IF EXISTS node_agents;
DROP TABLE IF EXISTS node_runs;
DROP TABLE IF EXISTS nodes;

CREATE TABLE IF NOT EXISTS nodes (
	id          {{serial}},
	tenant      TEXT NOT NULL DEFAULT '',
	name        TEXT NOT NULL,
	version     TEXT NOT NULL DEFAULT '',
	addr        TEXT NOT NULL DEFAULT '',
	token_hash  TEXT NOT NULL DEFAULT '',
	labels      TEXT NOT NULL DEFAULT '',
	enrolled_at TEXT NOT NULL,
	last_seen   TEXT NOT NULL
);

-- (tenant, name) IS the identity: the upsert conflicts on it.
CREATE UNIQUE INDEX IF NOT EXISTS idx_nodes_identity ON nodes(tenant, name);
-- Node-call authentication is a lookup by digest, so it needs its own index.
CREATE INDEX IF NOT EXISTS idx_nodes_token_hash ON nodes(token_hash);

-- The roster: replaced wholesale on every enrolment, so removing a folder on the
-- node removes the agent from the fleet view.
CREATE TABLE IF NOT EXISTS node_agents (
	node_id       INTEGER NOT NULL,
	name          TEXT NOT NULL,
	kind          TEXT NOT NULL DEFAULT '',
	url           TEXT NOT NULL DEFAULT '',
	description   TEXT NOT NULL DEFAULT '',
	manifest_hash TEXT NOT NULL DEFAULT '',
	labels        TEXT NOT NULL DEFAULT '',
	updated_at    TEXT NOT NULL,
	PRIMARY KEY (node_id, name)
);

-- Run receipts ingested from nodes: a generated id, the agent NAME (deliberately
-- WITHOUT a foreign key to node_agents, so history outlives roster replacement),
-- and an OPTIONAL receipt_id — the reporter's own idempotency key, unique when
-- present and NULL when the reporter has none (append-only reporting).
CREATE TABLE IF NOT EXISTS node_runs (
	id          {{serial}},
	receipt_id  TEXT,
	node_id     INTEGER NOT NULL DEFAULT 0,
	tenant      TEXT NOT NULL DEFAULT '',
	agent       TEXT NOT NULL,
	workflow    TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL,
	prompt      TEXT NOT NULL DEFAULT '',
	answer      TEXT NOT NULL DEFAULT '',
	verdict     TEXT NOT NULL DEFAULT '',
	receipt     TEXT NOT NULL DEFAULT '',
	tokens      INTEGER NOT NULL DEFAULT 0,
	started_at  TEXT NOT NULL,
	finished_at TEXT,
	reported_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_node_runs_receipt ON node_runs(receipt_id);
CREATE INDEX IF NOT EXISTS idx_node_runs_agent ON node_runs(tenant, agent, started_at);
CREATE INDEX IF NOT EXISTS idx_node_runs_node ON node_runs(node_id, reported_at);
