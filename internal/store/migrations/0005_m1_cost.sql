-- M1 cost ledger (design D9): one row per LLM call, attributable to tenant,
-- token, agent, model and node, so every number the ops view will show is
-- queryable by any of those dimensions today.
CREATE TABLE IF NOT EXISTS cost_ledger (
	id                {{serial}},
	tenant            TEXT NOT NULL DEFAULT '',
	token_id          TEXT NOT NULL DEFAULT '',
	agent             TEXT NOT NULL DEFAULT '',
	model             TEXT NOT NULL DEFAULT '',
	node              TEXT NOT NULL DEFAULT '',
	run_id            TEXT NOT NULL DEFAULT '',
	prompt_tokens     INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	cost_usd          {{real}} NOT NULL DEFAULT 0,
	cache_hit         INTEGER NOT NULL DEFAULT 0,
	at                TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_cost_at ON cost_ledger(at);
CREATE INDEX IF NOT EXISTS idx_cost_tenant ON cost_ledger(tenant, at);
CREATE INDEX IF NOT EXISTS idx_cost_agent ON cost_ledger(agent, at);
CREATE INDEX IF NOT EXISTS idx_cost_model ON cost_ledger(model, at);
CREATE INDEX IF NOT EXISTS idx_cost_token ON cost_ledger(token_id, at);
CREATE INDEX IF NOT EXISTS idx_cost_node ON cost_ledger(node, at);
CREATE INDEX IF NOT EXISTS idx_cost_run ON cost_ledger(run_id);
