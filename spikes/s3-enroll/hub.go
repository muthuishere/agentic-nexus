// Package enroll is spike S3 for ADR 0002: a tiny enrollment hub that proves
// the enrollment protocol v0 and the single-pane fleet data model.
//
// See README.md in this directory for the wire shapes; they are the spike's
// real output.
package enroll

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// AgentKind is the shape of an enrolling agent (ADR 0002 decision 3).
type AgentKind string

const (
	KindNode  AgentKind = "node"  // full platform node
	KindA2A   AgentKind = "a2a"   // bare A2A agent (any language)
	KindSkill AgentKind = "skill" // SKILL.md wrapped as an agent
)

func (k AgentKind) valid() bool {
	switch k {
	case KindNode, KindA2A, KindSkill:
		return true
	}
	return false
}

// ---- wire shapes (enrollment protocol v0) ----

// Agent is one agent declared by a node at enrollment.
type Agent struct {
	Name   string            `json:"name"`
	Kind   AgentKind         `json:"kind"`
	URL    string            `json:"url,omitempty"`    // A2A endpoint; optional for kind=skill
	Labels map[string]string `json:"labels,omitempty"` // free-form routing/ownership labels
}

// EnrollRequest declares a node and its full current agent set (replace-set
// semantics: agents omitted from a re-enroll are dropped from the registry).
type EnrollRequest struct {
	Node   string  `json:"node"`
	Token  string  `json:"token,omitempty"` // enrollment token; Authorization: Bearer also accepted
	Agents []Agent `json:"agents"`
}

// EnrollResponse acknowledges registration.
type EnrollResponse struct {
	NodeID  int64  `json:"node_id"`
	Node    string `json:"node"`
	Agents  int    `json:"agents"`
	Renewed bool   `json:"renewed"` // true when the node name was already enrolled
}

// HeartbeatRequest keeps a node live.
type HeartbeatRequest struct {
	Node string `json:"node"`
}

// HeartbeatResponse echoes the recorded liveness timestamp.
type HeartbeatResponse struct {
	OK       bool   `json:"ok"`
	LastSeen string `json:"last_seen"` // RFC 3339 UTC
}

// RunReport appends one run record for an enrolled node's agent.
type RunReport struct {
	Node     string          `json:"node"`
	Agent    string          `json:"agent"`
	Workflow string          `json:"workflow,omitempty"`
	Status   string          `json:"status"`  // suggested: running | succeeded | failed
	Started  time.Time       `json:"started"` // RFC 3339
	Ended    *time.Time      `json:"ended,omitempty"`
	Receipt  json.RawMessage `json:"receipt,omitempty"` // opaque; stored verbatim
}

// RunResponse acknowledges a stored run.
type RunResponse struct {
	RunID int64 `json:"run_id"`
}

// FleetNode is one node in the single-pane view.
type FleetNode struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	EnrolledAt string     `json:"enrolled_at"`
	LastSeen   string     `json:"last_seen"`
	Live       bool       `json:"live"` // last_seen within liveness_window of now
	Agents     []Agent    `json:"agents"`
	RecentRuns []FleetRun `json:"recent_runs"`
}

// FleetRun is one run row in the fleet view.
type FleetRun struct {
	Agent      string          `json:"agent"`
	Workflow   string          `json:"workflow,omitempty"`
	Status     string          `json:"status"`
	Started    string          `json:"started"`
	Ended      string          `json:"ended,omitempty"`
	Receipt    json.RawMessage `json:"receipt,omitempty"`
	ReportedAt string          `json:"reported_at"`
}

// FleetResponse is THE single-pane data model.
type FleetResponse struct {
	GeneratedAt     string      `json:"generated_at"`
	LivenessWindowS int         `json:"liveness_window_seconds"`
	Nodes           []FleetNode `json:"nodes"`
}

type errorResponse struct {
	Error string `json:"error"`
}

// ---- hub ----

const defaultLivenessWindow = 90 * time.Second
const recentRunsPerNode = 20

// Hub is the enrollment hub: HTTP handlers over SQLite with an injectable
// clock so liveness is testable.
type Hub struct {
	db             *sql.DB
	token          string
	now            func() time.Time
	livenessWindow time.Duration
}

// Option configures a Hub.
type Option func(*Hub)

// WithClock injects the time source used for enrolled_at / last_seen /
// liveness. Logic paths never call time.Now directly.
func WithClock(now func() time.Time) Option {
	return func(h *Hub) { h.now = now }
}

// WithLivenessWindow overrides how stale last_seen may be for live=true.
func WithLivenessWindow(d time.Duration) Option {
	return func(h *Hub) { h.livenessWindow = d }
}

const schema = `
CREATE TABLE IF NOT EXISTS nodes (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT NOT NULL UNIQUE,
	enrolled_at TEXT NOT NULL,
	last_seen   TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS agents (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
	name    TEXT NOT NULL,
	kind    TEXT NOT NULL CHECK (kind IN ('node','a2a','skill')),
	url     TEXT NOT NULL DEFAULT '',
	labels  TEXT NOT NULL DEFAULT '{}',
	UNIQUE (node_id, name)
);
CREATE TABLE IF NOT EXISTS runs (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	node_id     INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
	agent       TEXT NOT NULL,
	workflow    TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL,
	started     TEXT NOT NULL,
	ended       TEXT NOT NULL DEFAULT '',
	receipt     TEXT NOT NULL DEFAULT '',
	reported_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS runs_node_reported ON runs (node_id, reported_at DESC);
`

// NewHub opens (or creates) the SQLite database at path and returns a ready
// hub. token is the shared bearer token required on every POST.
func NewHub(path, token string, opts ...Option) (*Hub, error) {
	if token == "" {
		return nil, errors.New("hub: shared token must not be empty")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("hub: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1) // modernc sqlite: single writer keeps it simple
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("hub: init schema: %w", err)
	}
	h := &Hub{db: db, token: token, now: time.Now, livenessWindow: defaultLivenessWindow}
	for _, o := range opts {
		o(h)
	}
	return h, nil
}

// Close releases the database.
func (h *Hub) Close() error { return h.db.Close() }

// Handler returns the hub's HTTP surface.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /enroll", h.handleEnroll)
	mux.HandleFunc("POST /heartbeat", h.auth(h.handleHeartbeat))
	mux.HandleFunc("POST /runs", h.auth(h.handleRuns))
	mux.HandleFunc("GET /fleet", h.handleFleet)
	return mux
}

func (h *Hub) bearer(r *http.Request) string {
	const prefix = "Bearer "
	v := r.Header.Get("Authorization")
	if strings.HasPrefix(v, prefix) {
		return strings.TrimSpace(v[len(prefix):])
	}
	return ""
}

func (h *Hub) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.bearer(r) != h.token {
			writeJSON(w, http.StatusUnauthorized, errorResponse{"invalid or missing bearer token"})
			return
		}
		next(w, r)
	}
}

func (h *Hub) stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (h *Hub) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req EnrollRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{"invalid JSON: " + err.Error()})
		return
	}
	// Enrollment accepts the token in the body (the value a user pastes from
	// the dashboard) or as a bearer header; either must match.
	if req.Token != h.token && h.bearer(r) != h.token {
		writeJSON(w, http.StatusUnauthorized, errorResponse{"invalid or missing enrollment token"})
		return
	}
	if req.Node == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{"node is required"})
		return
	}
	for _, a := range req.Agents {
		if a.Name == "" {
			writeJSON(w, http.StatusBadRequest, errorResponse{"agent name is required"})
			return
		}
		if !a.Kind.valid() {
			writeJSON(w, http.StatusBadRequest, errorResponse{fmt.Sprintf("agent %q: kind must be node|a2a|skill, got %q", a.Name, a.Kind)})
			return
		}
	}

	now := h.stamp(h.now())
	tx, err := h.db.Begin()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	defer tx.Rollback()

	var nodeID int64
	renewed := true
	err = tx.QueryRow(`SELECT id FROM nodes WHERE name = ?`, req.Node).Scan(&nodeID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		renewed = false
		res, ierr := tx.Exec(`INSERT INTO nodes (name, enrolled_at, last_seen) VALUES (?,?,?)`, req.Node, now, now)
		if ierr != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{ierr.Error()})
			return
		}
		nodeID, _ = res.LastInsertId()
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	default:
		if _, err := tx.Exec(`UPDATE nodes SET last_seen = ? WHERE id = ?`, now, nodeID); err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
			return
		}
	}

	// Replace-set: the enroll call declares the node's full agent roster.
	if _, err := tx.Exec(`DELETE FROM agents WHERE node_id = ?`, nodeID); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	for _, a := range req.Agents {
		labels := "{}"
		if a.Labels != nil {
			b, merr := json.Marshal(a.Labels)
			if merr != nil {
				writeJSON(w, http.StatusBadRequest, errorResponse{merr.Error()})
				return
			}
			labels = string(b)
		}
		if _, err := tx.Exec(`INSERT INTO agents (node_id, name, kind, url, labels) VALUES (?,?,?,?,?)`,
			nodeID, a.Name, string(a.Kind), a.URL, labels); err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
			return
		}
	}
	if err := tx.Commit(); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, EnrollResponse{NodeID: nodeID, Node: req.Node, Agents: len(req.Agents), Renewed: renewed})
}

func (h *Hub) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	var req HeartbeatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{"invalid JSON: " + err.Error()})
		return
	}
	if req.Node == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{"node is required"})
		return
	}
	now := h.stamp(h.now())
	res, err := h.db.Exec(`UPDATE nodes SET last_seen = ? WHERE name = ?`, now, req.Node)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeJSON(w, http.StatusNotFound, errorResponse{fmt.Sprintf("node %q is not enrolled", req.Node)})
		return
	}
	writeJSON(w, http.StatusOK, HeartbeatResponse{OK: true, LastSeen: now})
}

func (h *Hub) handleRuns(w http.ResponseWriter, r *http.Request) {
	var req RunReport
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{"invalid JSON: " + err.Error()})
		return
	}
	if req.Node == "" || req.Agent == "" || req.Status == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{"node, agent and status are required"})
		return
	}
	if req.Started.IsZero() {
		writeJSON(w, http.StatusBadRequest, errorResponse{"started is required (RFC 3339)"})
		return
	}
	var nodeID int64
	err := h.db.QueryRow(`SELECT id FROM nodes WHERE name = ?`, req.Node).Scan(&nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorResponse{fmt.Sprintf("node %q is not enrolled", req.Node)})
		return
	} else if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	ended := ""
	if req.Ended != nil {
		ended = h.stamp(*req.Ended)
	}
	res, err := h.db.Exec(`INSERT INTO runs (node_id, agent, workflow, status, started, ended, receipt, reported_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		nodeID, req.Agent, req.Workflow, req.Status, h.stamp(req.Started), ended, string(req.Receipt), h.stamp(h.now()))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, http.StatusOK, RunResponse{RunID: id})
}

func (h *Hub) handleFleet(w http.ResponseWriter, r *http.Request) {
	now := h.now()
	resp := FleetResponse{
		GeneratedAt:     h.stamp(now),
		LivenessWindowS: int(h.livenessWindow.Seconds()),
		Nodes:           []FleetNode{},
	}

	rows, err := h.db.Query(`SELECT id, name, enrolled_at, last_seen FROM nodes ORDER BY name`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	defer rows.Close()
	for rows.Next() {
		var n FleetNode
		if err := rows.Scan(&n.ID, &n.Name, &n.EnrolledAt, &n.LastSeen); err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
			return
		}
		if seen, perr := time.Parse(time.RFC3339, n.LastSeen); perr == nil {
			n.Live = now.Sub(seen) <= h.livenessWindow
		}
		resp.Nodes = append(resp.Nodes, n)
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}

	for i := range resp.Nodes {
		n := &resp.Nodes[i]
		agents, err := h.agentsFor(n.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
			return
		}
		n.Agents = agents
		runs, err := h.recentRunsFor(n.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
			return
		}
		n.RecentRuns = runs
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Hub) agentsFor(nodeID int64) ([]Agent, error) {
	rows, err := h.db.Query(`SELECT name, kind, url, labels FROM agents WHERE node_id = ? ORDER BY name`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		var a Agent
		var kind, labels string
		if err := rows.Scan(&a.Name, &kind, &a.URL, &labels); err != nil {
			return nil, err
		}
		a.Kind = AgentKind(kind)
		if labels != "" && labels != "{}" {
			if err := json.Unmarshal([]byte(labels), &a.Labels); err != nil {
				return nil, err
			}
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (h *Hub) recentRunsFor(nodeID int64) ([]FleetRun, error) {
	rows, err := h.db.Query(`SELECT agent, workflow, status, started, ended, receipt, reported_at
		FROM runs WHERE node_id = ? ORDER BY reported_at DESC, id DESC LIMIT ?`, nodeID, recentRunsPerNode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FleetRun{}
	for rows.Next() {
		var fr FleetRun
		var receipt string
		if err := rows.Scan(&fr.Agent, &fr.Workflow, &fr.Status, &fr.Started, &fr.Ended, &receipt, &fr.ReportedAt); err != nil {
			return nil, err
		}
		if receipt != "" {
			fr.Receipt = json.RawMessage(receipt)
		}
		out = append(out, fr)
	}
	return out, rows.Err()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
