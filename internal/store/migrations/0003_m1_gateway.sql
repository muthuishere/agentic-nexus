-- M1 gateway partitions (design D4: the gateway is a proxy with a ledger).
--
-- SECURITY: provider credentials live in the process environment ONLY. There is
-- deliberately no column here that can hold a credential value: token_id names a
-- PLATFORM token identifier, never a secret, and the store has no column for a
-- provider key, an Authorization header, or a request body. The conformance
-- suite asserts this column set exactly, so adding such a column fails the tests.
CREATE TABLE IF NOT EXISTS gateway_audit (
	id                {{serial}},
	tenant            TEXT NOT NULL DEFAULT '',
	token_id          TEXT NOT NULL DEFAULT '',
	agent             TEXT NOT NULL DEFAULT '',
	node              TEXT NOT NULL DEFAULT '',
	dialect           TEXT NOT NULL DEFAULT '',
	requested_model   TEXT NOT NULL DEFAULT '',
	model             TEXT NOT NULL DEFAULT '',
	outcome           TEXT NOT NULL,
	reason            TEXT NOT NULL DEFAULT '',
	status_code       INTEGER NOT NULL DEFAULT 0,
	attempts          TEXT NOT NULL DEFAULT '',
	prompt_tokens     INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	cost_usd          {{real}} NOT NULL DEFAULT 0,
	cache_hit         INTEGER NOT NULL DEFAULT 0,
	latency_ms        INTEGER NOT NULL DEFAULT 0,
	at                TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_gateway_audit_at ON gateway_audit(at);
CREATE INDEX IF NOT EXISTS idx_gateway_audit_token ON gateway_audit(token_id, at);
CREATE INDEX IF NOT EXISTS idx_gateway_audit_tenant ON gateway_audit(tenant, at);

-- Budget counters, one row per (scope, subject) where scope is 'token' or
-- 'agent'. The window rolls forward at write time, so there is no sweeper.
CREATE TABLE IF NOT EXISTS budgets (
	scope             TEXT NOT NULL,
	subject           TEXT NOT NULL,
	tenant            TEXT NOT NULL DEFAULT '',
	limit_usd         {{real}} NOT NULL DEFAULT 0,
	window_seconds    INTEGER NOT NULL DEFAULT 0,
	window_start      TEXT NOT NULL,
	spent_usd         {{real}} NOT NULL DEFAULT 0,
	prompt_tokens     INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	calls             INTEGER NOT NULL DEFAULT 0,
	updated_at        TEXT NOT NULL,
	PRIMARY KEY (scope, subject)
);

-- Response cache. The key is a hash of the normalized request computed by the
-- gateway; the store never sees request headers.
CREATE TABLE IF NOT EXISTS llm_cache (
	key               TEXT PRIMARY KEY,
	model             TEXT NOT NULL DEFAULT '',
	response          TEXT NOT NULL,
	prompt_tokens     INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	created_at        TEXT NOT NULL,
	expires_at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_llm_cache_expires ON llm_cache(expires_at);
