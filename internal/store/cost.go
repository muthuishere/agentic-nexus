package store

// Cost ledger (M1 design D9): one row per LLM call, attributable to tenant,
// token, agent, model and node — so every number the ops view will render is
// queryable today, and every aggregate reconciles with the rows beneath it.
//
// SECURITY CONTRACT — as with gateway_audit, nothing here holds a credential.
// TokenID is a platform token IDENTIFIER, never a secret value.

import (
	"fmt"
	"strings"
	"time"
)

// CostEntry is one metered LLM call. A denial or a cache hit is still a row:
// "we spent nothing" is an answer the ops view has to be able to give.
type CostEntry struct {
	ID               int64     `json:"id"`
	Tenant           string    `json:"tenant,omitempty"`
	TokenID          string    `json:"token_id,omitempty"`
	Agent            string    `json:"agent,omitempty"`
	Model            string    `json:"model,omitempty"`
	Node             string    `json:"node,omitempty"`
	RunID            string    `json:"run_id,omitempty"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	CacheHit         bool      `json:"cache_hit,omitempty"`
	At               time.Time `json:"at"`
}

// CostFilter narrows the ledger; zero values mean "no filter". Since and Until
// are both INCLUSIVE bounds on `at`.
type CostFilter struct {
	Tenant  string
	TokenID string
	Agent   string
	Model   string
	Node    string
	RunID   string
	Since   time.Time
	Until   time.Time
	Limit   int
}

// CostDimension is a grouping key for aggregates. The set is CLOSED: an unknown
// dimension is rejected rather than interpolated into SQL.
type CostDimension string

const (
	CostByTenant CostDimension = "tenant"
	CostByToken  CostDimension = "token_id"
	CostByAgent  CostDimension = "agent"
	CostByModel  CostDimension = "model"
	CostByNode   CostDimension = "node"
)

// costColumns is the allowlist backing CostDimension. Nothing outside this map
// can ever reach a query string.
var costColumns = map[CostDimension]string{
	CostByTenant: "tenant",
	CostByToken:  "token_id",
	CostByAgent:  "agent",
	CostByModel:  "model",
	CostByNode:   "node",
}

// CostTotal is a summed slice of the ledger.
type CostTotal struct {
	Calls            int     `json:"calls"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

// CostGroup is one aggregate row: a dimension value and its totals.
type CostGroup struct {
	Key string `json:"key"`
	CostTotal
}

// AppendCost writes one ledger row and returns its id.
func (s *Store) AppendCost(e CostEntry) (int64, error) {
	at := e.At
	if at.IsZero() {
		at = s.now()
	}
	return s.insertReturningID(
		`INSERT INTO cost_ledger
		 (tenant, token_id, agent, model, node, run_id,
		  prompt_tokens, completion_tokens, cost_usd, cache_hit, at)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		e.Tenant, e.TokenID, e.Agent, e.Model, e.Node, e.RunID,
		e.PromptTokens, e.CompletionTokens, e.CostUSD, boolInt(e.CacheHit), ts(at),
	)
}

// costWhere builds the shared filter clause for every ledger read.
func (f CostFilter) costWhere() (string, []any) {
	var conds []string
	var args []any
	for _, c := range []struct{ col, val string }{
		{"tenant", f.Tenant}, {"token_id", f.TokenID}, {"agent", f.Agent},
		{"model", f.Model}, {"node", f.Node}, {"run_id", f.RunID},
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
	if !f.Until.IsZero() {
		conds = append(conds, "at<=?")
		args = append(args, ts(f.Until))
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// ListCost returns matching ledger rows, newest first.
func (s *Store) ListCost(f CostFilter) ([]CostEntry, error) {
	where, args := f.costWhere()
	q := `SELECT id, tenant, token_id, agent, model, node, run_id,
	             prompt_tokens, completion_tokens, cost_usd, cache_hit, at
	      FROM cost_ledger` + where + ` ORDER BY at DESC, id DESC`
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CostEntry
	for rows.Next() {
		var e CostEntry
		var cacheHit int
		var at string
		if err := rows.Scan(&e.ID, &e.Tenant, &e.TokenID, &e.Agent, &e.Model, &e.Node, &e.RunID,
			&e.PromptTokens, &e.CompletionTokens, &e.CostUSD, &cacheHit, &at); err != nil {
			return nil, err
		}
		e.CacheHit = cacheHit != 0
		if e.At, err = parseTS(at); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CostTotal sums the matching rows.
func (s *Store) CostTotal(f CostFilter) (CostTotal, error) {
	where, args := f.costWhere()
	row := s.queryRow(`SELECT COUNT(*), COALESCE(SUM(prompt_tokens),0),
	                          COALESCE(SUM(completion_tokens),0), COALESCE(SUM(cost_usd),0)
	                   FROM cost_ledger`+where, args...)
	var t CostTotal
	if err := row.Scan(&t.Calls, &t.PromptTokens, &t.CompletionTokens, &t.CostUSD); err != nil {
		return CostTotal{}, err
	}
	return t, nil
}

// CostByDimension groups the matching rows by one allowlisted dimension,
// biggest spend first — the order the ops view reads.
func (s *Store) CostByDimension(dim CostDimension, f CostFilter) ([]CostGroup, error) {
	col, ok := costColumns[dim]
	if !ok {
		return nil, fmt.Errorf("unknown cost dimension %q (want one of tenant, token_id, agent, model, node)", dim)
	}
	where, args := f.costWhere()
	// col comes from costColumns, never from the caller — the only safe way to
	// put an identifier into a query string.
	q := `SELECT ` + col + `, COUNT(*), COALESCE(SUM(prompt_tokens),0),
	             COALESCE(SUM(completion_tokens),0), COALESCE(SUM(cost_usd),0)
	      FROM cost_ledger` + where + ` GROUP BY ` + col + ` ORDER BY 5 DESC, 1 ASC`
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CostGroup
	for rows.Next() {
		var g CostGroup
		if err := rows.Scan(&g.Key, &g.Calls, &g.PromptTokens, &g.CompletionTokens, &g.CostUSD); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
