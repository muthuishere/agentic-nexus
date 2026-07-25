package store

// Fleet partitions: nodes, their rosters, and the run receipts they report
// (M1 design D6 / ADR 0002).
//
// Four shapes matter to callers:
//   - a node's identity is (tenant, name) — unique per tenant only, never
//     globally; `id` is a surrogate integer key the platform mints, which is what
//     internal/hub's Registry contract passes around;
//   - a node call is authenticated by NodeByTokenHash: only the sha256 DIGEST of
//     the per-node token is ever stored (migration 0006);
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
	ID         int64     `json:"id"`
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
	NodeID       int64     `json:"node_id"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind,omitempty"` // node | a2a | skill
	URL          string    `json:"url,omitempty"`
	Description  string    `json:"description,omitempty"`
	ManifestHash string    `json:"manifest_hash,omitempty"`
	Labels       string    `json:"labels,omitempty"` // opaque JSON
	UpdatedAt    time.Time `json:"updated_at"`
}

// NodeStatus is a node plus its derived liveness.
type NodeStatus struct {
	Node   Node          `json:"node"`
	Online bool          `json:"online"`
	Age    time.Duration `json:"age"` // how long since last_seen, at read time
}

// NodeRun is one run receipt ingested from a node. ID is the store's own key;
// ReceiptID is the reporter's OPTIONAL idempotency key (empty ⇒ append-only).
type NodeRun struct {
	ID         int64      `json:"id"`
	ReceiptID  string     `json:"receipt_id,omitempty"`
	NodeID     int64      `json:"node_id,omitempty"`
	Tenant     string     `json:"tenant,omitempty"`
	Agent      string     `json:"agent"`
	Workflow   string     `json:"workflow,omitempty"`
	Status     string     `json:"status"`
	Prompt     string     `json:"prompt,omitempty"`
	Answer     string     `json:"answer,omitempty"`
	Verdict    string     `json:"verdict,omitempty"`
	Receipt    string     `json:"receipt,omitempty"` // opaque JSON the node reported
	Tokens     int        `json:"tokens"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	ReportedAt time.Time  `json:"reported_at"`
}

// NodeRunFilter narrows ListNodeRuns; zero values mean "no filter".
type NodeRunFilter struct {
	Tenant string
	NodeID int64
	Agent  string
	Status string
	Limit  int
}

const nodeCols = `id, tenant, name, version, addr, token_hash, labels, enrolled_at, last_seen`

// UpsertNode enrols (or re-enrols) a node, keyed by its real identity
// (tenant, name). Re-enrolment is idempotent and refreshes last_seen —
// enrolment doubles as a heartbeat — while enrolled_at and the surrogate id keep
// their first values. An EMPTY incoming Version/Addr/Labels/TokenHash leaves the
// stored value alone, so a heartbeat-shaped re-enrol cannot erase what the node
// reported earlier (and cannot wipe a minted token digest).
//
// It returns the stored row and whether this call created it.
func (s *Store) UpsertNode(n Node) (Node, bool, error) {
	if n.Name == "" {
		return Node{}, false, errors.New("node name is required (identity is (tenant, name))")
	}
	if n.LastSeen.IsZero() {
		n.LastSeen = s.now()
	}
	if n.EnrolledAt.IsZero() {
		n.EnrolledAt = n.LastSeen
	}
	var (
		stored  Node
		created bool
	)
	err := s.inTx(func(w *txw) error {
		cur, err := scanNode(w.queryRow(`SELECT `+nodeCols+` FROM nodes WHERE tenant=? AND name=?`,
			n.Tenant, n.Name))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			id, err := w.insertReturningID(`
INSERT INTO nodes (tenant, name, version, addr, token_hash, labels, enrolled_at, last_seen)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				n.Tenant, n.Name, n.Version, n.Addr, n.TokenHash, n.Labels,
				ts(n.EnrolledAt), ts(n.LastSeen))
			if err != nil {
				return err
			}
			stored, created = n, true
			stored.ID = id
			return nil
		case err != nil:
			return err
		}
		merged := cur
		merged.LastSeen = n.LastSeen
		for _, f := range []struct {
			dst *string
			src string
		}{
			{&merged.Version, n.Version}, {&merged.Addr, n.Addr},
			{&merged.TokenHash, n.TokenHash}, {&merged.Labels, n.Labels},
		} {
			if f.src != "" {
				*f.dst = f.src
			}
		}
		if _, err := w.exec(`
UPDATE nodes SET version=?, addr=?, token_hash=?, labels=?, last_seen=? WHERE id=?`,
			merged.Version, merged.Addr, merged.TokenHash, merged.Labels,
			ts(merged.LastSeen), merged.ID); err != nil {
			return err
		}
		stored = merged
		return nil
	})
	if err != nil {
		return Node{}, false, err
	}
	return stored, created, nil
}

// TouchNode records a heartbeat. An unknown node is an error: a heartbeat is not
// an enrolment.
func (s *Store) TouchNode(id int64, seen time.Time) error {
	if seen.IsZero() {
		seen = s.now()
	}
	res, err := s.exec(`UPDATE nodes SET last_seen=? WHERE id=?`, ts(seen), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("node %d not enrolled", id)
	}
	return nil
}

// GetNode returns one node scoped to a tenant. A node belonging to another
// tenant is reported as absent (ok=false), never as an error, so callers answer
// 404 and leak no existence information. An empty tenant reads unscoped.
func (s *Store) GetNode(tenant string, id int64) (Node, bool, error) {
	q := `SELECT ` + nodeCols + ` FROM nodes WHERE id=?`
	args := []any{id}
	if tenant != "" {
		q += ` AND tenant=?`
		args = append(args, tenant)
	}
	return s.oneNode(q, args...)
}

// NodeByName resolves a node by its real identity. A cross-tenant name is absent,
// not an error.
func (s *Store) NodeByName(tenant, name string) (Node, bool, error) {
	return s.oneNode(`SELECT `+nodeCols+` FROM nodes WHERE tenant=? AND name=?`, tenant, name)
}

// NodeByTokenHash authenticates a node call by the sha256 DIGEST of its per-node
// token. An empty digest never matches — a node that never minted a token must
// not be able to authenticate as the (equally empty) default.
func (s *Store) NodeByTokenHash(tokenHash string) (Node, bool, error) {
	if tokenHash == "" {
		return Node{}, false, nil
	}
	return s.oneNode(`SELECT `+nodeCols+` FROM nodes WHERE token_hash=?`, tokenHash)
}

func (s *Store) oneNode(q string, args ...any) (Node, bool, error) {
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
func (s *Store) ReplaceNodeAgents(nodeID int64, agents []NodeAgent) error {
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
INSERT INTO node_agents (node_id, name, kind, url, description, manifest_hash, labels, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, name) DO UPDATE SET
	kind = excluded.kind, url = excluded.url, description = excluded.description,
	manifest_hash = excluded.manifest_hash, labels = excluded.labels,
	updated_at = excluded.updated_at`,
				nodeID, a.Name, a.Kind, a.URL, a.Description, a.ManifestHash, a.Labels,
				ts(updated)); err != nil {
				return err
			}
		}
		return nil
	})
}

// NodeAgents returns a node's roster ordered by agent name.
func (s *Store) NodeAgents(nodeID int64) ([]NodeAgent, error) {
	rows, err := s.query(`SELECT node_id, name, kind, url, description, manifest_hash, labels, updated_at
FROM node_agents WHERE node_id=? ORDER BY name`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NodeAgent
	for rows.Next() {
		var a NodeAgent
		var updated string
		if err := rows.Scan(&a.NodeID, &a.Name, &a.Kind, &a.URL, &a.Description,
			&a.ManifestHash, &a.Labels, &updated); err != nil {
			return nil, err
		}
		if a.UpdatedAt, err = parseTS(updated); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PutNodeRun stores one run receipt and returns its store id. A receipt carrying
// a ReceiptID is idempotent on it (a node retrying a report must not duplicate
// history); a receipt without one is appended.
func (s *Store) PutNodeRun(r NodeRun) (int64, error) {
	if r.StartedAt.IsZero() {
		r.StartedAt = s.now()
	}
	if r.ReportedAt.IsZero() {
		r.ReportedAt = s.now()
	}
	var id int64
	err := s.inTx(func(w *txw) error {
		if r.ReceiptID != "" {
			var existing int64
			err := w.queryRow(`SELECT id FROM node_runs WHERE receipt_id=?`, r.ReceiptID).Scan(&existing)
			switch {
			case err == nil:
				if _, err := w.exec(`
UPDATE node_runs SET node_id=?, tenant=?, agent=?, workflow=?, status=?, prompt=?, answer=?,
	verdict=?, receipt=?, tokens=?, started_at=?, finished_at=?, reported_at=? WHERE id=?`,
					r.NodeID, r.Tenant, r.Agent, r.Workflow, r.Status, r.Prompt, r.Answer,
					r.Verdict, r.Receipt, r.Tokens, ts(r.StartedAt), nullTS(r.FinishedAt),
					ts(r.ReportedAt), existing); err != nil {
					return err
				}
				id = existing
				return nil
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		newID, err := w.insertReturningID(`
INSERT INTO node_runs (receipt_id, node_id, tenant, agent, workflow, status, prompt, answer,
	verdict, receipt, tokens, started_at, finished_at, reported_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			nullString(r.ReceiptID), r.NodeID, r.Tenant, r.Agent, r.Workflow, r.Status,
			r.Prompt, r.Answer, r.Verdict, r.Receipt, r.Tokens, ts(r.StartedAt),
			nullTS(r.FinishedAt), ts(r.ReportedAt))
		if err != nil {
			return err
		}
		id = newID
		return nil
	})
	return id, err
}

// IngestNodeRun stores one receipt-keyed run report, idempotently on its
// ReceiptID.
func (s *Store) IngestNodeRun(r NodeRun) error {
	_, err := s.PutNodeRun(r)
	return err
}

const nodeRunCols = `id, receipt_id, node_id, tenant, agent, workflow, status, prompt, answer,
	verdict, receipt, tokens, started_at, finished_at, reported_at`

// NodeRunsByAgent returns a tenant's receipts for one agent NAME, newest first.
// This is the query that must keep working across roster replacement.
func (s *Store) NodeRunsByAgent(tenant, agent string, limit int) ([]NodeRun, error) {
	return s.ListNodeRuns(NodeRunFilter{Tenant: tenant, Agent: agent, Limit: limit})
}

// NodeRuns returns one node's receipts newest REPORTED first (ties broken by
// descending id) — the order a fleet view reads, and what internal/hub's
// RecentRuns contract specifies.
func (s *Store) NodeRuns(nodeID int64, limit int) ([]NodeRun, error) {
	q := `SELECT ` + nodeRunCols + ` FROM node_runs WHERE node_id=?
ORDER BY reported_at DESC, id DESC`
	args := []any{nodeID}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	return s.nodeRuns(q, args...)
}

// ListNodeRuns returns receipts newest-started first, honoring the filter.
func (s *Store) ListNodeRuns(f NodeRunFilter) ([]NodeRun, error) {
	q := `SELECT ` + nodeRunCols + ` FROM node_runs`
	var conds []string
	var args []any
	for _, c := range []struct {
		col string
		val string
	}{
		{"tenant", f.Tenant}, {"agent", f.Agent}, {"status", f.Status},
	} {
		if c.val != "" {
			conds = append(conds, c.col+"=?")
			args = append(args, c.val)
		}
	}
	if f.NodeID != 0 {
		conds = append(conds, "node_id=?")
		args = append(args, f.NodeID)
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY started_at DESC, id DESC"
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	return s.nodeRuns(q, args...)
}

func (s *Store) nodeRuns(q string, args ...any) ([]NodeRun, error) {
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NodeRun
	for rows.Next() {
		var r NodeRun
		var receiptID, finished sql.NullString
		var started, reported string
		if err := rows.Scan(&r.ID, &receiptID, &r.NodeID, &r.Tenant, &r.Agent, &r.Workflow,
			&r.Status, &r.Prompt, &r.Answer, &r.Verdict, &r.Receipt, &r.Tokens,
			&started, &finished, &reported); err != nil {
			return nil, err
		}
		r.ReceiptID = receiptID.String
		if r.StartedAt, err = parseTS(started); err != nil {
			return nil, err
		}
		if r.ReportedAt, err = parseTS(reported); err != nil {
			return nil, err
		}
		if r.FinishedAt, err = parseNullTS(finished); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
