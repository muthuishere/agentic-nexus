package store

// Fleet partitions: nodes, their rosters, and the run receipts they report
// (M1 design D6 / ADR 0002).
//
// Two shapes matter to callers:
//   - liveness is computed on the READ, from last_seen against the store's
//     injected clock (SetClock) — there is no sweeper goroutine to run or to
//     forget to start, and a node that goes quiet keeps all its history;
//   - node_runs carry the agent NAME and have no foreign key to the roster, so
//     replacing the roster (the enrolment contract) cannot orphan history.

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Node is one enrolled machine. TokenHash is a DIGEST of the per-node token —
// the token value itself is returned to the node once at enrolment and never
// stored.
type Node struct {
	ID         string    `json:"id"`
	Tenant     string    `json:"tenant,omitempty"`
	Name       string    `json:"name"`
	Version    string    `json:"version,omitempty"`
	Addr       string    `json:"addr,omitempty"`
	TokenHash  string    `json:"-"`
	Labels     string    `json:"labels,omitempty"` // opaque JSON
	EnrolledAt time.Time `json:"enrolled_at"`
	LastSeen   time.Time `json:"last_seen"`
}

// NodeAgent is one entry of a node's roster.
type NodeAgent struct {
	NodeID       string    `json:"node_id"`
	Name         string    `json:"name"`
	Description  string    `json:"description,omitempty"`
	ManifestHash string    `json:"manifest_hash,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// NodeStatus is a node plus its derived liveness.
type NodeStatus struct {
	Node   Node          `json:"node"`
	Online bool          `json:"online"`
	Age    time.Duration `json:"age"` // how long since last_seen, at read time
}

// NodeRun is one run receipt ingested from a node.
type NodeRun struct {
	ID         string     `json:"id"`
	NodeID     string     `json:"node_id,omitempty"`
	Tenant     string     `json:"tenant,omitempty"`
	Agent      string     `json:"agent"`
	Status     string     `json:"status"`
	Prompt     string     `json:"prompt,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	Verdict    string     `json:"verdict,omitempty"`
	Tokens     int        `json:"tokens"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// NodeRunFilter narrows ListNodeRuns; zero values mean "no filter".
type NodeRunFilter struct {
	Tenant string
	NodeID string
	Agent  string
	Status string
	Limit  int
}

const nodeCols = `id, tenant, name, version, addr, token_hash, labels, enrolled_at, last_seen`

// UpsertNode enrols (or re-enrols) a node. Re-enrolment is idempotent and
// refreshes last_seen — enrolment doubles as a heartbeat — while enrolled_at
// keeps the first value.
func (s *Store) UpsertNode(n Node) error {
	_, err := s.exec(`
INSERT INTO nodes (`+nodeCols+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	tenant = excluded.tenant, name = excluded.name, version = excluded.version,
	addr = excluded.addr, token_hash = excluded.token_hash, labels = excluded.labels,
	last_seen = excluded.last_seen`,
		n.ID, n.Tenant, n.Name, n.Version, n.Addr, n.TokenHash, n.Labels,
		ts(n.EnrolledAt), ts(n.LastSeen))
	return err
}

// TouchNode records a heartbeat. An unknown node is an error: a heartbeat is not
// an enrolment.
func (s *Store) TouchNode(id string, seen time.Time) error {
	if seen.IsZero() {
		seen = s.now()
	}
	res, err := s.exec(`UPDATE nodes SET last_seen=? WHERE id=?`, ts(seen), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("node %s not enrolled", id)
	}
	return nil
}

// GetNode returns one node scoped to a tenant. A node belonging to another
// tenant is reported as absent (ok=false), never as an error, so callers answer
// 404 and leak no existence information. An empty tenant reads unscoped.
func (s *Store) GetNode(tenant, id string) (Node, bool, error) {
	q := `SELECT ` + nodeCols + ` FROM nodes WHERE id=?`
	args := []any{id}
	if tenant != "" {
		q += ` AND tenant=?`
		args = append(args, tenant)
	}
	n, err := scanNode(s.queryRow(q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, err
	}
	return n, true, nil
}

// ListNodes returns a tenant's nodes with liveness derived at read time: a node
// is online when it was seen within `window` of the injected clock's now. An
// empty tenant lists the whole fleet; a zero window marks everything offline
// except a node seen exactly now.
func (s *Store) ListNodes(tenant string, window time.Duration) ([]NodeStatus, error) {
	q := `SELECT ` + nodeCols + ` FROM nodes`
	var args []any
	if tenant != "" {
		q += ` WHERE tenant=?`
		args = append(args, tenant)
	}
	q += ` ORDER BY name, id`
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := s.now()
	var out []NodeStatus
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		age := now.Sub(n.LastSeen)
		if age < 0 {
			age = 0 // a node reporting from slightly ahead is not "negative old"
		}
		out = append(out, NodeStatus{Node: n, Online: age <= window, Age: age})
	}
	return out, rows.Err()
}

func scanNode(row rowScanner) (Node, error) {
	var n Node
	var enrolled, seen string
	if err := row.Scan(&n.ID, &n.Tenant, &n.Name, &n.Version, &n.Addr, &n.TokenHash,
		&n.Labels, &enrolled, &seen); err != nil {
		return Node{}, err
	}
	var err error
	if n.EnrolledAt, err = parseTS(enrolled); err != nil {
		return Node{}, err
	}
	if n.LastSeen, err = parseTS(seen); err != nil {
		return Node{}, err
	}
	return n, nil
}

// ReplaceNodeAgents replaces a node's whole roster in one transaction: the
// roster IS the set of agents the node currently serves, so an agent missing
// from `agents` is removed. Run receipts are untouched.
func (s *Store) ReplaceNodeAgents(nodeID string, agents []NodeAgent) error {
	return s.inTx(func(w *txw) error {
		if _, err := w.exec(`DELETE FROM node_agents WHERE node_id=?`, nodeID); err != nil {
			return err
		}
		for _, a := range agents {
			updated := a.UpdatedAt
			if updated.IsZero() {
				updated = s.now()
			}
			if _, err := w.exec(`
INSERT INTO node_agents (node_id, name, description, manifest_hash, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (node_id, name) DO UPDATE SET
	description = excluded.description, manifest_hash = excluded.manifest_hash,
	updated_at = excluded.updated_at`,
				nodeID, a.Name, a.Description, a.ManifestHash, ts(updated)); err != nil {
				return err
			}
		}
		return nil
	})
}

// NodeAgents returns a node's roster ordered by agent name.
func (s *Store) NodeAgents(nodeID string) ([]NodeAgent, error) {
	rows, err := s.query(`SELECT node_id, name, description, manifest_hash, updated_at
FROM node_agents WHERE node_id=? ORDER BY name`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NodeAgent
	for rows.Next() {
		var a NodeAgent
		var updated string
		if err := rows.Scan(&a.NodeID, &a.Name, &a.Description, &a.ManifestHash, &updated); err != nil {
			return nil, err
		}
		if a.UpdatedAt, err = parseTS(updated); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// IngestNodeRun stores one run receipt, idempotently on the receipt id (a node
// retrying a report must not duplicate history).
func (s *Store) IngestNodeRun(r NodeRun) error {
	_, err := s.exec(`
INSERT INTO node_runs (id, node_id, tenant, agent, status, prompt, answer, verdict, tokens, started_at, finished_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	node_id = excluded.node_id, tenant = excluded.tenant, agent = excluded.agent,
	status = excluded.status, prompt = excluded.prompt, answer = excluded.answer,
	verdict = excluded.verdict, tokens = excluded.tokens,
	finished_at = excluded.finished_at`,
		r.ID, r.NodeID, r.Tenant, r.Agent, r.Status, r.Prompt, r.Answer, r.Verdict,
		r.Tokens, ts(r.StartedAt), nullTS(r.FinishedAt))
	return err
}

const nodeRunCols = `id, node_id, tenant, agent, status, prompt, answer, verdict, tokens, started_at, finished_at`

// NodeRunsByAgent returns a tenant's receipts for one agent NAME, newest first.
// This is the query that must keep working across roster replacement.
func (s *Store) NodeRunsByAgent(tenant, agent string, limit int) ([]NodeRun, error) {
	return s.ListNodeRuns(NodeRunFilter{Tenant: tenant, Agent: agent, Limit: limit})
}

// ListNodeRuns returns receipts newest-first, honoring the filter.
func (s *Store) ListNodeRuns(f NodeRunFilter) ([]NodeRun, error) {
	q := `SELECT ` + nodeRunCols + ` FROM node_runs`
	var conds []string
	var args []any
	for _, c := range []struct {
		col string
		val string
	}{
		{"tenant", f.Tenant}, {"node_id", f.NodeID}, {"agent", f.Agent}, {"status", f.Status},
	} {
		if c.val != "" {
			conds = append(conds, c.col+"=?")
			args = append(args, c.val)
		}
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
	var out []NodeRun
	for rows.Next() {
		var r NodeRun
		var started string
		var finished sql.NullString
		if err := rows.Scan(&r.ID, &r.NodeID, &r.Tenant, &r.Agent, &r.Status, &r.Prompt,
			&r.Answer, &r.Verdict, &r.Tokens, &started, &finished); err != nil {
			return nil, err
		}
		if r.StartedAt, err = parseTS(started); err != nil {
			return nil, err
		}
		if r.FinishedAt, err = parseNullTS(finished); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
