package store

// Gateway partitions: the audit trail, budget counters and response cache the
// LLM gateway runs on (M1 design D4).
//
// SECURITY CONTRACT — read before adding a field here. Provider credentials are
// read from the process environment by the gateway at call time and are never
// stored, logged, cached or returned. Nothing in this file persists a request
// header, a request body, or a key; TokenID is a PLATFORM token IDENTIFIER, not
// a secret value. The conformance suite pins the gateway_audit column set
// exactly so a future change cannot quietly add a place to park a credential.

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Gateway call outcomes. Every call writes exactly one audit row with one of
// these, including denials and cache hits.
const (
	GatewayOutcomeOK       = "ok"
	GatewayOutcomeDenied   = "denied"
	GatewayOutcomeError    = "error"
	GatewayOutcomeCacheHit = "cache_hit"
)

// Machine-readable denial reasons (design D4: a denial is terminal, and the
// caller must be able to branch on the reason without parsing prose).
const (
	ReasonModelNotAllowed = "model_not_allowed"
	ReasonOverBudget      = "over_budget"
	ReasonNoSuchToken     = "no_such_token"
	ReasonScopeMissing    = "scope_missing"
)

// Budget scopes.
const (
	BudgetScopeToken = "token"
	BudgetScopeAgent = "agent"
)

// GatewayAudit is one row of the gateway_audit partition: one row per call.
type GatewayAudit struct {
	ID      int64  `json:"id"`
	Tenant  string `json:"tenant,omitempty"`
	TokenID string `json:"token_id,omitempty"` // platform token IDENTIFIER, never a secret
	Agent   string `json:"agent,omitempty"`
	Node    string `json:"node,omitempty"`
	Dialect string `json:"dialect,omitempty"` // "openai" | "anthropic"
	Path    string `json:"path,omitempty"`    // the route, never a query string

	RequestedModel string `json:"requested_model,omitempty"`
	Model          string `json:"model,omitempty"` // the model actually served (empty on denial)
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason,omitempty"`
	StatusCode     int    `json:"status_code,omitempty"`
	Attempts       string `json:"attempts,omitempty"` // JSON array: the fallback-chain sequence
	// BudgetSubject names which budget denied the call ("token" / "agent").
	BudgetSubject string `json:"budget_subject,omitempty"`

	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	CacheHit         bool    `json:"cache_hit"`
	Streamed         bool    `json:"streamed"`
	LatencyMS        int64   `json:"latency_ms"`
	At               time.Time
}

// GatewayAuditFilter narrows ListGatewayAudit; zero values mean "no filter".
type GatewayAuditFilter struct {
	Tenant  string
	TokenID string
	Agent   string
	Model   string
	Node    string
	Outcome string
	Since   time.Time
	Limit   int
}

// Budget is one counter row: usage for (Scope, Subject) inside the current
// window. Window == 0 means "never resets".
type Budget struct {
	Scope            string        `json:"scope"`
	Subject          string        `json:"subject"`
	Tenant           string        `json:"tenant,omitempty"`
	LimitUSD         float64       `json:"limit_usd"`
	Window           time.Duration `json:"window"`
	WindowStart      time.Time     `json:"window_start"`
	SpentUSD         float64       `json:"spent_usd"`
	PromptTokens     int           `json:"prompt_tokens"`
	CompletionTokens int           `json:"completion_tokens"`
	Calls            int           `json:"calls"`
	UpdatedAt        time.Time     `json:"updated_at"`
}

// Exceeded reports whether this counter is at or over its limit. A zero limit
// means unlimited.
func (b Budget) Exceeded() bool { return b.LimitUSD > 0 && b.SpentUSD >= b.LimitUSD }

// CacheEntry is one row of the llm_cache partition. Key is a hash of the
// normalized request computed by the gateway.
type CacheEntry struct {
	Key   string `json:"key"`
	Model string `json:"model,omitempty"`
	// Response is the provider response BODY as text. Only the body, the served
	// model, its status and content type are cached — never a request header, so
	// a credential cannot reach the cache by construction.
	Response         string    `json:"response"`
	Status           int       `json:"status,omitempty"`
	ContentType      string    `json:"content_type,omitempty"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	CreatedAt        time.Time `json:"created_at"`
	ExpiresAt        time.Time `json:"expires_at"`
}

// ---- audit ----

// AppendGatewayAudit records one gateway call and returns the row id.
func (s *Store) AppendGatewayAudit(a GatewayAudit) (int64, error) {
	at := a.At
	if at.IsZero() {
		at = s.now()
	}
	return s.insertReturningID(`
INSERT INTO gateway_audit (tenant, token_id, agent, node, dialect, path, requested_model, model,
	outcome, reason, status_code, attempts, budget_subject, prompt_tokens, completion_tokens,
	total_tokens, cost_usd, cache_hit, streamed, latency_ms, at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.Tenant, a.TokenID, a.Agent, a.Node, a.Dialect, a.Path, a.RequestedModel, a.Model,
		a.Outcome, a.Reason, a.StatusCode, a.Attempts, a.BudgetSubject, a.PromptTokens,
		a.CompletionTokens, a.TotalTokens, a.CostUSD, boolInt(a.CacheHit), boolInt(a.Streamed),
		a.LatencyMS, ts(at))
}

const gatewayAuditCols = `id, tenant, token_id, agent, node, dialect, path, requested_model, model,
	outcome, reason, status_code, attempts, budget_subject, prompt_tokens, completion_tokens,
	total_tokens, cost_usd, cache_hit, streamed, latency_ms, at`

// ListGatewayAudit returns audit rows newest-first, honoring the filter.
func (s *Store) ListGatewayAudit(f GatewayAuditFilter) ([]GatewayAudit, error) {
	q := `SELECT ` + gatewayAuditCols + ` FROM gateway_audit`
	var conds []string
	var args []any
	for _, c := range []struct {
		col string
		val string
	}{
		{"tenant", f.Tenant}, {"token_id", f.TokenID}, {"agent", f.Agent},
		{"model", f.Model}, {"node", f.Node}, {"outcome", f.Outcome},
	} {
		if c.val != "" {
			conds = append(conds, c.col+"=?")
			args = append(args, c.val)
		}
	}
	if !f.Since.IsZero() {
		conds = append(conds, "at>=?")
		args = append(args, ts(f.Since))
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY at DESC, id DESC"
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GatewayAudit
	for rows.Next() {
		var a GatewayAudit
		var cacheHit, streamed int
		var at string
		if err := rows.Scan(&a.ID, &a.Tenant, &a.TokenID, &a.Agent, &a.Node, &a.Dialect, &a.Path,
			&a.RequestedModel, &a.Model, &a.Outcome, &a.Reason, &a.StatusCode, &a.Attempts,
			&a.BudgetSubject, &a.PromptTokens, &a.CompletionTokens, &a.TotalTokens, &a.CostUSD,
			&cacheHit, &streamed, &a.LatencyMS, &at); err != nil {
			return nil, err
		}
		a.CacheHit, a.Streamed = cacheHit != 0, streamed != 0
		if a.At, err = parseTS(at); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---- budgets ----

func validBudgetScope(scope string) error {
	switch scope {
	case BudgetScopeToken, BudgetScopeAgent:
		return nil
	default:
		return fmt.Errorf("unknown budget scope %q (want %q or %q)", scope, BudgetScopeToken, BudgetScopeAgent)
	}
}

// SetBudget creates or updates the LIMIT and WINDOW for (scope, subject).
// Accumulated usage is never reset by this call — changing a limit must not
// forgive spend already recorded.
func (s *Store) SetBudget(b Budget) error {
	if err := validBudgetScope(b.Scope); err != nil {
		return err
	}
	start := b.WindowStart
	if start.IsZero() {
		start = s.now()
	}
	_, err := s.exec(`
INSERT INTO budgets (scope, subject, tenant, limit_usd, window_seconds, window_start,
	spent_usd, prompt_tokens, completion_tokens, calls, updated_at)
VALUES (?, ?, ?, ?, ?, ?, 0, 0, 0, 0, ?)
ON CONFLICT (scope, subject) DO UPDATE SET
	tenant = excluded.tenant, limit_usd = excluded.limit_usd,
	window_seconds = excluded.window_seconds, updated_at = excluded.updated_at`,
		b.Scope, b.Subject, b.Tenant, b.LimitUSD, int64(b.Window/time.Second), ts(start), ts(start))
	return err
}

const budgetCols = `scope, subject, tenant, limit_usd, window_seconds, window_start,
	spent_usd, prompt_tokens, completion_tokens, calls, updated_at`

// GetBudget returns one counter; ok is false when the subject has no row yet.
func (s *Store) GetBudget(scope, subject string) (Budget, bool, error) {
	b, err := scanBudget(s.queryRow(`SELECT `+budgetCols+` FROM budgets WHERE scope=? AND subject=?`, scope, subject))
	if errors.Is(err, sql.ErrNoRows) {
		return Budget{}, false, nil
	}
	if err != nil {
		return Budget{}, false, err
	}
	return b, true, nil
}

// ListBudgets returns every counter, ordered by (scope, subject).
func (s *Store) ListBudgets() ([]Budget, error) {
	rows, err := s.query(`SELECT ` + budgetCols + ` FROM budgets ORDER BY scope, subject`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Budget
	for rows.Next() {
		b, err := scanBudget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// AddBudgetUsage charges one call to (scope, subject) at time `at`, rolling the
// reset window forward first when `at` has passed the current window — the reset
// is a write-side consequence of the clock, so there is no sweeper goroutine.
// It returns the counter AFTER the charge; the caller (the gateway) decides what
// to do about Exceeded(). A subject with no configured budget is tracked with an
// unlimited counter rather than rejected.
func (s *Store) AddBudgetUsage(scope, subject string, cost float64, promptTokens, completionTokens int, at time.Time) (Budget, error) {
	if err := validBudgetScope(scope); err != nil {
		return Budget{}, err
	}
	if at.IsZero() {
		at = s.now()
	}
	var out Budget
	err := s.inTx(func(w *txw) error {
		b, err := scanBudget(w.queryRow(`SELECT `+budgetCols+` FROM budgets WHERE scope=? AND subject=?`, scope, subject))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			b = Budget{Scope: scope, Subject: subject, WindowStart: at}
			if _, err := w.exec(`
INSERT INTO budgets (scope, subject, tenant, limit_usd, window_seconds, window_start,
	spent_usd, prompt_tokens, completion_tokens, calls, updated_at)
VALUES (?, ?, '', 0, 0, ?, 0, 0, 0, 0, ?)`, scope, subject, ts(at), ts(at)); err != nil {
				return err
			}
		case err != nil:
			return err
		}
		if start, reset := rollWindow(b, at); reset {
			b.WindowStart = start
			b.SpentUSD, b.PromptTokens, b.CompletionTokens, b.Calls = 0, 0, 0, 0
		}
		b.SpentUSD += cost
		b.PromptTokens += promptTokens
		b.CompletionTokens += completionTokens
		b.Calls++
		b.UpdatedAt = at
		if _, err := w.exec(`
UPDATE budgets SET window_start=?, spent_usd=?, prompt_tokens=?, completion_tokens=?,
	calls=?, updated_at=? WHERE scope=? AND subject=?`,
			ts(b.WindowStart), b.SpentUSD, b.PromptTokens, b.CompletionTokens, b.Calls,
			ts(b.UpdatedAt), scope, subject); err != nil {
			return err
		}
		out = b
		return nil
	})
	return out, err
}

// rollWindow returns the window start that contains `at`, and whether the window
// advanced (i.e. the counters must be zeroed). A zero window never rolls.
func rollWindow(b Budget, at time.Time) (time.Time, bool) {
	if b.Window <= 0 || b.WindowStart.IsZero() || at.Before(b.WindowStart.Add(b.Window)) {
		return b.WindowStart, false
	}
	elapsed := at.Sub(b.WindowStart)
	n := elapsed / b.Window
	return b.WindowStart.Add(n * b.Window), true
}

func scanBudget(row rowScanner) (Budget, error) {
	var b Budget
	var windowSeconds int64
	var start, updated string
	if err := row.Scan(&b.Scope, &b.Subject, &b.Tenant, &b.LimitUSD, &windowSeconds, &start,
		&b.SpentUSD, &b.PromptTokens, &b.CompletionTokens, &b.Calls, &updated); err != nil {
		return Budget{}, err
	}
	b.Window = time.Duration(windowSeconds) * time.Second
	var err error
	if b.WindowStart, err = parseTS(start); err != nil {
		return Budget{}, err
	}
	if b.UpdatedAt, err = parseTS(updated); err != nil {
		return Budget{}, err
	}
	return b, nil
}

// ---- llm cache ----

// PutLLMCache stores (or replaces) one cached response.
func (s *Store) PutLLMCache(e CacheEntry) error {
	created := e.CreatedAt
	if created.IsZero() {
		created = s.now()
	}
	_, err := s.exec(`
INSERT INTO llm_cache (key, model, response, status, content_type, prompt_tokens,
	completion_tokens, total_tokens, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (key) DO UPDATE SET
	model = excluded.model, response = excluded.response, status = excluded.status,
	content_type = excluded.content_type, prompt_tokens = excluded.prompt_tokens,
	completion_tokens = excluded.completion_tokens, total_tokens = excluded.total_tokens,
	created_at = excluded.created_at, expires_at = excluded.expires_at`,
		e.Key, e.Model, e.Response, e.Status, e.ContentType, e.PromptTokens,
		e.CompletionTokens, e.TotalTokens, ts(created), ts(e.ExpiresAt))
	return err
}

// GetLLMCache returns a live entry for key. Expiry is evaluated at READ time
// against the injected clock, so an expired entry misses even if it is still on
// disk and no sweeper is required.
func (s *Store) GetLLMCache(key string) (CacheEntry, bool, error) {
	return s.GetLLMCacheAt(key, s.now())
}

// GetLLMCacheAt is GetLLMCache against a caller-supplied `now`, for a consumer
// that carries its own clock (the gateway passes the request's timestamp). Expiry
// is still enforced on the READ: an entry that is not live at `now` misses.
func (s *Store) GetLLMCacheAt(key string, now time.Time) (CacheEntry, bool, error) {
	var e CacheEntry
	var created, expires string
	err := s.queryRow(`SELECT key, model, response, status, content_type, prompt_tokens,
	completion_tokens, total_tokens, created_at, expires_at
FROM llm_cache WHERE key=?`, key).Scan(&e.Key, &e.Model, &e.Response, &e.Status, &e.ContentType,
		&e.PromptTokens, &e.CompletionTokens, &e.TotalTokens, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return CacheEntry{}, false, nil
	}
	if err != nil {
		return CacheEntry{}, false, err
	}
	if e.CreatedAt, err = parseTS(created); err != nil {
		return CacheEntry{}, false, err
	}
	if e.ExpiresAt, err = parseTS(expires); err != nil {
		return CacheEntry{}, false, err
	}
	if now.IsZero() {
		now = s.now()
	}
	if !now.Before(e.ExpiresAt) {
		return CacheEntry{}, false, nil
	}
	return e, true, nil
}

// PurgeExpiredLLMCache deletes entries that expired before the injected clock's
// now, and returns how many were removed. Housekeeping, never correctness:
// GetLLMCache already refuses expired entries.
func (s *Store) PurgeExpiredLLMCache() (int64, error) {
	res, err := s.exec(`DELETE FROM llm_cache WHERE expires_at<=?`, ts(s.now()))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- gateway budget counters ----
//
// The `budgets` table above is the ADMIN model: a configured limit whose reset
// window the STORE rolls. The gateway owns its own window arithmetic (design D4 —
// a reset is a new row, never a sweeper) and its limits live in its policy, so its
// counters get their own partition, keyed by the window they belong to and only
// ever incremented.
//
// `subject` is an IDENTIFIER: the agent name for scope "agent", and for scope
// "token" the sha256 DIGEST of the platform token that the caller presented —
// never the token value.

// GatewayUsage is what has been charged to one gateway budget subject inside one
// window.
type GatewayUsage struct {
	Requests int     `json:"requests"`
	Tokens   int     `json:"tokens"`
	CostUSD  float64 `json:"cost_usd"`
}

// GatewayBudgetUsage returns the counters charged to (scope, tenant, subject) in
// the window beginning at windowStart. An uncharged window is the zero value with
// ok=false — never an error, because "nothing spent yet" is the normal first call.
func (s *Store) GatewayBudgetUsage(scope, tenant, subject string, windowStart time.Time) (GatewayUsage, bool, error) {
	if err := validBudgetScope(scope); err != nil {
		return GatewayUsage{}, false, err
	}
	var u GatewayUsage
	err := s.queryRow(`SELECT requests, tokens, cost_usd FROM gateway_budget_usage
WHERE kind=? AND tenant=? AND subject=? AND window_start=?`,
		scope, tenant, subject, ts(windowStart)).Scan(&u.Requests, &u.Tokens, &u.CostUSD)
	if errors.Is(err, sql.ErrNoRows) {
		return GatewayUsage{}, false, nil
	}
	if err != nil {
		return GatewayUsage{}, false, err
	}
	return u, true, nil
}

// ChargeGatewayBudget adds delta to (scope, tenant, subject)'s counters for that
// window, atomically in ONE statement — the gateway charges concurrently, so a
// read-modify-write would lose calls.
func (s *Store) ChargeGatewayBudget(scope, tenant, subject string, windowStart time.Time, delta GatewayUsage) error {
	if err := validBudgetScope(scope); err != nil {
		return err
	}
	_, err := s.exec(`
INSERT INTO gateway_budget_usage (kind, tenant, subject, window_start, requests, tokens, cost_usd, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (kind, tenant, subject, window_start) DO UPDATE SET
	requests = gateway_budget_usage.requests + excluded.requests,
	tokens = gateway_budget_usage.tokens + excluded.tokens,
	cost_usd = gateway_budget_usage.cost_usd + excluded.cost_usd,
	updated_at = excluded.updated_at`,
		scope, tenant, subject, ts(windowStart), delta.Requests, delta.Tokens, delta.CostUSD,
		ts(s.now()))
	return err
}
