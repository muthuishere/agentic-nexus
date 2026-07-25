-- M1 binding columns: what the consumer contracts (internal/gateway's
-- AuditWriter / BudgetStore / ResponseCache and internal/obs's LedgerWriter)
-- genuinely persist, which the first cut of those partitions could not hold.
--
-- SECURITY: every column added here is either an identifier, a count, a status,
-- or a digest. Nothing holds a provider credential or a platform token VALUE —
-- the credential-free conformance guard (caseNoCredentialColumns) still pins the
-- whole schema.

-- gateway_audit: the route, which budget denied a call, whether the response was
-- streamed, and the provider-reported total (which is not always prompt+completion).
ALTER TABLE gateway_audit ADD COLUMN path TEXT NOT NULL DEFAULT '';
ALTER TABLE gateway_audit ADD COLUMN budget_subject TEXT NOT NULL DEFAULT '';
ALTER TABLE gateway_audit ADD COLUMN streamed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE gateway_audit ADD COLUMN total_tokens INTEGER NOT NULL DEFAULT 0;

-- llm_cache: a cached response is a status + content type + body, not a bare body.
ALTER TABLE llm_cache ADD COLUMN status INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_cache ADD COLUMN content_type TEXT NOT NULL DEFAULT '';
ALTER TABLE llm_cache ADD COLUMN total_tokens INTEGER NOT NULL DEFAULT 0;

-- cost_ledger: the ledger row's own id (minted by internal/obs, so a retry of the
-- same call cannot double-count), the turn it belongs to, its outcome, and the
-- observed latency.
-- entry_id is NULLABLE on purpose: "no writer-minted id" must be SQL NULL, since
-- many NULLs coexist under a UNIQUE index and many empty strings do not.
ALTER TABLE cost_ledger ADD COLUMN entry_id TEXT;
ALTER TABLE cost_ledger ADD COLUMN turn INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cost_ledger ADD COLUMN status TEXT NOT NULL DEFAULT '';
ALTER TABLE cost_ledger ADD COLUMN latency_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cost_ledger ADD COLUMN total_tokens INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX IF NOT EXISTS idx_cost_entry_id ON cost_ledger(entry_id);

-- Gateway budget counters. The `budgets` table above is the ADMIN model: a
-- configured limit whose reset window the STORE rolls. The gateway owns its own
-- window arithmetic (design D4 — a reset is a new row, never a sweeper), so its
-- counters are keyed by the window they belong to and only ever incremented.
--
-- subject is an IDENTIFIER: for kind='agent' it is the agent name; for
-- kind='token' the binding stores the sha256 digest of the platform token, never
-- the token value.
CREATE TABLE IF NOT EXISTS gateway_budget_usage (
	kind         TEXT NOT NULL,
	tenant       TEXT NOT NULL DEFAULT '',
	subject      TEXT NOT NULL,
	window_start TEXT NOT NULL,
	requests     INTEGER NOT NULL DEFAULT 0,
	tokens       INTEGER NOT NULL DEFAULT 0,
	cost_usd     {{real}} NOT NULL DEFAULT 0,
	updated_at   TEXT NOT NULL,
	PRIMARY KEY (kind, tenant, subject, window_start)
);
CREATE INDEX IF NOT EXISTS idx_gateway_budget_window ON gateway_budget_usage(window_start);
