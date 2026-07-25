// Package hub implements enrollment, liveness, run ingest and the single-pane
// fleet view (ADR 0002 decisions 2/3/6, M1 design D6). Spike S3's enrollment
// protocol v0 is the wire contract; the hardening from ADR 0002 friction item 6
// is applied here:
//
//   - per-node tokens are minted at enroll, so the shared enrollment secret is
//     an enrollment-only credential and never a runtime one;
//   - liveness is computed at READ time from last_seen (no sweeper goroutine),
//     with an injectable clock;
//   - run history is keyed by agent NAME so it survives roster replacement.
//
// Read paths reuse the M0 `internal/authz` token/tenant/scope model; a resource
// belonging to another tenant answers 404, never 403, so the API is not an
// existence oracle.
//
// Credential rules obeyed throughout: a token or enrollment secret is never
// logged, never echoed in a response body other than the one-time mint, and
// only its sha256 digest reaches the registry.
package hub

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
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

const (
	defaultLivenessWindow = 90 * time.Second
	recentRunsPerNode     = 20
)

// ---- wire shapes (enrollment protocol v0 + per-node tokens) ----

// Agent is one agent declared by a node at enrollment.
type Agent struct {
	Name   string            `json:"name"`
	Kind   AgentKind         `json:"kind"`
	URL    string            `json:"url,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
}

// EnrollRequest declares a node and its full current agent set (replace-set
// semantics: agents omitted from a re-enroll are dropped from the registry).
//
// Token carries either the shared enrollment secret (first join, or a recovery
// re-join that rotates the node token) or the node's own per-node token
// (routine re-enroll after a roster change). Either may instead be sent as
// `Authorization: Bearer`.
type EnrollRequest struct {
	Node   string  `json:"node"`
	Token  string  `json:"token,omitempty"`
	Agents []Agent `json:"agents,omitempty"`
}

// EnrollResponse acknowledges registration. NodeToken is populated ONLY when a
// token was minted or rotated by this call — it is the single time the hub emits
// it, so the node must persist it.
type EnrollResponse struct {
	NodeID       int64  `json:"node_id"`
	Node         string `json:"node"`
	Tenant       string `json:"tenant"`
	Agents       int    `json:"agents"`
	Renewed      bool   `json:"renewed"`
	NodeToken    string `json:"node_token,omitempty"`
	TokenRotated bool   `json:"token_rotated,omitempty"`
}

// HeartbeatRequest keeps a node live. Node is optional (the per-node token
// identifies the node); when set it must match the token's node.
type HeartbeatRequest struct {
	Node string `json:"node,omitempty"`
}

// HeartbeatResponse echoes the recorded liveness timestamp.
type HeartbeatResponse struct {
	OK       bool   `json:"ok"`
	LastSeen string `json:"last_seen"` // RFC 3339 UTC
}

// RunReport appends one run record for the calling node's agent.
type RunReport struct {
	Node     string          `json:"node,omitempty"`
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

// FleetNode is one node in the single-pane view.
type FleetNode struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	EnrolledAt string     `json:"enrolled_at"`
	LastSeen   string     `json:"last_seen"`
	Live       bool       `json:"live"`
	Agents     []Agent    `json:"agents"`
	RecentRuns []FleetRun `json:"recent_runs"`
}

// FleetResponse is THE single-pane data model, scoped to the caller's tenant.
type FleetResponse struct {
	GeneratedAt     string      `json:"generated_at"`
	LivenessWindowS int         `json:"liveness_window_seconds"`
	Nodes           []FleetNode `json:"nodes"`
}

type errorResponse struct {
	Error string `json:"error"`
}

// notFound is the single 404 body every miss returns — an absent node and
// another tenant's node are indistinguishable by construction.
var notFound = errorResponse{"not found"}

// ---- enrollment secrets ----

// Secrets resolves a presented enrollment secret to the tenant it enrolls into.
// Implementations MUST compare in constant time and MUST NOT retain plaintext.
type Secrets interface {
	Tenant(secret string) (tenant string, ok bool)
}

// StaticSecrets is a configured set of per-tenant enrollment secrets, held as
// digests only.
type StaticSecrets struct {
	mu       sync.RWMutex
	byDigest map[string]string // sha256 hex -> tenant
}

// NewSecrets returns an empty secret set.
func NewSecrets() *StaticSecrets { return &StaticSecrets{byDigest: map[string]string{}} }

// Add registers an enrollment secret for a tenant. Only its digest is kept.
func (s *StaticSecrets) Add(tenant, secret string) {
	if tenant == "" || secret == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byDigest[digest(secret)] = tenant
}

// Len reports how many enrollment secrets are configured.
func (s *StaticSecrets) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byDigest)
}

// Tenant implements Secrets with a constant-time digest comparison.
func (s *StaticSecrets) Tenant(secret string) (string, bool) {
	if secret == "" {
		return "", false
	}
	want := digest(secret)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for d, tenant := range s.byDigest {
		if subtle.ConstantTimeCompare([]byte(d), []byte(want)) == 1 {
			return tenant, true
		}
	}
	return "", false
}

func digest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// mintToken returns a fresh 256-bit per-node token.
func mintToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("hub: mint node token: %w", err)
	}
	return "nxn_" + base64.RawURLEncoding.EncodeToString(b), nil
}

// ---- hub ----

// Hub serves the enrollment protocol over a Registry.
type Hub struct {
	reg     Registry
	secrets Secrets
	tokens  *authz.Store

	now            func() time.Time
	livenessWindow time.Duration
	mint           func() (string, error)
	issue          func(authz.Token)
}

// Option configures a Hub.
type Option func(*Hub)

// WithClock injects the time source used for enrolled_at / last_seen /
// liveness. No liveness path calls time.Now directly, so staleness is unit
// testable without sleeping.
func WithClock(now func() time.Time) Option {
	return func(h *Hub) {
		if now != nil {
			h.now = now
		}
	}
}

// WithLivenessWindow overrides how stale last_seen may be for live=true.
func WithLivenessWindow(d time.Duration) Option {
	return func(h *Hub) {
		if d > 0 {
			h.livenessWindow = d
		}
	}
}

// WithTokenMinter replaces the per-node token generator (tests only).
func WithTokenMinter(f func() (string, error)) Option {
	return func(h *Hub) {
		if f != nil {
			h.mint = f
		}
	}
}

// WithTokenIssuer registers a callback invoked with each minted per-node token,
// so the platform can admit it to its API token store (an enrolled node uses it
// as its API/LLM-gateway credential — ADR 0002 decision 1). The callback gets
// the plaintext token because that is the only moment it exists; it must not log
// it.
func WithTokenIssuer(f func(authz.Token)) Option {
	return func(h *Hub) { h.issue = f }
}

// New builds a hub over reg. secrets resolves enrollment secrets to tenants;
// tokens is the platform token store used to authorize fleet READS.
func New(reg Registry, secrets Secrets, tokens *authz.Store, opts ...Option) (*Hub, error) {
	if reg == nil {
		return nil, errors.New("hub: registry is required")
	}
	if secrets == nil {
		return nil, errors.New("hub: enrollment secrets are required")
	}
	if tokens == nil {
		return nil, errors.New("hub: token store is required for tenant-scoped reads")
	}
	h := &Hub{
		reg:            reg,
		secrets:        secrets,
		tokens:         tokens,
		now:            time.Now,
		livenessWindow: defaultLivenessWindow,
		mint:           mintToken,
	}
	for _, o := range opts {
		o(h)
	}
	return h, nil
}

// Handler returns the hub's HTTP surface. Node-side POSTs authenticate with the
// per-node token; fleet reads go through the platform authz middleware (read
// scope) and are tenant-scoped.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /enroll", http.HandlerFunc(h.handleEnroll))
	mux.Handle("POST /heartbeat", h.nodeAuth(h.handleHeartbeat))
	mux.Handle("POST /runs", h.nodeAuth(h.handleRuns))
	read := authz.Authorize(h.tokens, authz.ScopeRead, false)
	mux.Handle("GET /fleet", read(http.HandlerFunc(h.handleFleet)))
	mux.Handle("GET /fleet/nodes/{node}", read(http.HandlerFunc(h.handleFleetNode)))
	return mux
}

// Routes exposes the hub's handlers for mounting under a prefix by the platform
// server (task 7.2). The keys are net/http mux patterns relative to the mount
// point.
func (h *Hub) Routes() map[string]http.Handler {
	read := authz.Authorize(h.tokens, authz.ScopeRead, false)
	return map[string]http.Handler{
		"POST /enroll":            http.HandlerFunc(h.handleEnroll),
		"POST /heartbeat":         h.nodeAuth(h.handleHeartbeat),
		"POST /runs":              h.nodeAuth(h.handleRuns),
		"GET /fleet":              read(http.HandlerFunc(h.handleFleet)),
		"GET /fleet/nodes/{node}": read(http.HandlerFunc(h.handleFleetNode)),
	}
}

func bearer(r *http.Request) string {
	const prefix = "Bearer "
	v := r.Header.Get("Authorization")
	if len(v) > len(prefix) && strings.EqualFold(v[:len(prefix)], prefix) {
		return strings.TrimSpace(v[len(prefix):])
	}
	return ""
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// nodeCtxKey carries the authenticated node into the handler.
type nodeCtxKey struct{}

// nodeAuth authenticates a node-side call with its per-node token. The shared
// enrollment secret is deliberately NOT accepted here: it is enrollment-only.
func (h *Hub) nodeAuth(next func(http.ResponseWriter, *http.Request, Node)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearer(r)
		node, ok, err := h.reg.NodeByTokenHash(digest(tok))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
			return
		}
		if tok == "" || !ok {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeJSON(w, http.StatusUnauthorized, errorResponse{"missing or invalid node token"})
			return
		}
		next(w, r, node)
	})
}

func (h *Hub) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req EnrollRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{"invalid JSON: " + err.Error()})
		return
	}
	presented := req.Token
	if presented == "" {
		presented = bearer(r)
	}
	if presented == "" {
		writeJSON(w, http.StatusUnauthorized, errorResponse{"missing enrollment credential"})
		return
	}
	if req.Node == "" {
		// Node identity is required even for a node-token re-enroll, so the
		// declaration is explicit about which roster is being replaced.
		if _, ok, _ := h.reg.NodeByTokenHash(digest(presented)); !ok {
			if _, secretOK := h.secrets.Tenant(presented); !secretOK {
				writeJSON(w, http.StatusUnauthorized, errorResponse{"invalid enrollment credential"})
				return
			}
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{"node is required"})
		return
	}
	for _, a := range req.Agents {
		if a.Name == "" {
			writeJSON(w, http.StatusBadRequest, errorResponse{"agent name is required"})
			return
		}
		if !a.Kind.valid() {
			writeJSON(w, http.StatusBadRequest, errorResponse{fmt.Sprintf("agent %q: kind must be node|a2a|skill", a.Name)})
			return
		}
	}

	// Credential resolution: a per-node token re-enrolls its own node without
	// minting anything; the shared enrollment secret enrolls a new node (mint)
	// or re-enrolls a known one (rotate — the recovery path for a node that lost
	// its token).
	var (
		tenant  string
		mintNew bool
	)
	if node, ok, err := h.reg.NodeByTokenHash(digest(presented)); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	} else if ok {
		if node.Name != req.Node {
			// Do not confirm that another node exists.
			writeJSON(w, http.StatusNotFound, notFound)
			return
		}
		tenant = node.Tenant
	} else if t, ok := h.secrets.Tenant(presented); ok {
		tenant, mintNew = t, true
	} else {
		writeJSON(w, http.StatusUnauthorized, errorResponse{"invalid enrollment credential"})
		return
	}

	now := h.now()
	stored := Node{Tenant: tenant, Name: req.Node, EnrolledAt: now, LastSeen: now}
	token := ""
	if mintNew {
		t, err := h.mint()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{"could not mint node token"})
			return
		}
		token = t
		stored.TokenHash = digest(t)
	}
	node, created, err := h.reg.UpsertNode(stored)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	roster := make([]RosterAgent, 0, len(req.Agents))
	for _, a := range req.Agents {
		roster = append(roster, RosterAgent{Name: a.Name, Kind: string(a.Kind), URL: a.URL, Labels: a.Labels})
	}
	if err := h.reg.ReplaceRoster(node.ID, roster); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	if token != "" && h.issue != nil {
		h.issue(authz.Token{
			Token:  token,
			Tenant: node.Tenant,
			Scopes: []authz.Scope{authz.ScopeRead, authz.ScopeRun},
			Agents: []string{"*"},
		})
	}
	writeJSON(w, http.StatusOK, EnrollResponse{
		NodeID:       node.ID,
		Node:         node.Name,
		Tenant:       node.Tenant,
		Agents:       len(roster),
		Renewed:      !created,
		NodeToken:    token,
		TokenRotated: token != "" && !created,
	})
}

func (h *Hub) handleHeartbeat(w http.ResponseWriter, r *http.Request, node Node) {
	var req HeartbeatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{"invalid JSON: " + err.Error()})
		return
	}
	if req.Node != "" && req.Node != node.Name {
		writeJSON(w, http.StatusNotFound, notFound)
		return
	}
	now := h.now()
	if err := h.reg.Touch(node.ID, now); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, HeartbeatResponse{OK: true, LastSeen: stamp(now)})
}

func (h *Hub) handleRuns(w http.ResponseWriter, r *http.Request, node Node) {
	var req RunReport
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{"invalid JSON: " + err.Error()})
		return
	}
	if req.Node != "" && req.Node != node.Name {
		writeJSON(w, http.StatusNotFound, notFound)
		return
	}
	if req.Agent == "" || req.Status == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{"agent and status are required"})
		return
	}
	if req.Started.IsZero() {
		writeJSON(w, http.StatusBadRequest, errorResponse{"started is required (RFC 3339)"})
		return
	}
	rec := RunRecord{
		Tenant:     node.Tenant,
		NodeID:     node.ID,
		Agent:      req.Agent,
		Workflow:   req.Workflow,
		Status:     req.Status,
		Started:    req.Started,
		Receipt:    req.Receipt,
		ReportedAt: h.now(),
	}
	if req.Ended != nil {
		rec.Ended = *req.Ended
	}
	id, err := h.reg.RecordRun(rec)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	// A run report is also a sign of life.
	if err := h.reg.Touch(node.ID, rec.ReportedAt); err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, RunResponse{RunID: id})
}

func (h *Hub) handleFleet(w http.ResponseWriter, r *http.Request) {
	tenant := authz.TenantFrom(r.Context())
	nodes, err := h.reg.Nodes(tenant)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	now := h.now()
	out := FleetResponse{GeneratedAt: stamp(now), LivenessWindowS: int(h.livenessWindow.Seconds()), Nodes: []FleetNode{}}
	for _, n := range nodes {
		fn, err := h.fleetNode(n, now)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
			return
		}
		out.Nodes = append(out.Nodes, fn)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hub) handleFleetNode(w http.ResponseWriter, r *http.Request) {
	tenant := authz.TenantFrom(r.Context())
	node, ok, err := h.reg.NodeByName(tenant, r.PathValue("node"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	if !ok {
		// Absent and cross-tenant are the same answer: no existence oracle.
		writeJSON(w, http.StatusNotFound, notFound)
		return
	}
	fn, err := h.fleetNode(node, h.now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, fn)
}

// fleetNode projects a stored node plus its roster and recent runs, deriving
// liveness at read time. TokenHash never leaves this boundary.
func (h *Hub) fleetNode(n Node, now time.Time) (FleetNode, error) {
	fn := FleetNode{
		ID:         n.ID,
		Name:       n.Name,
		EnrolledAt: stamp(n.EnrolledAt),
		LastSeen:   stamp(n.LastSeen),
		Live:       !n.LastSeen.IsZero() && now.Sub(n.LastSeen) <= h.livenessWindow,
		Agents:     []Agent{},
		RecentRuns: []FleetRun{},
	}
	roster, err := h.reg.Roster(n.ID)
	if err != nil {
		return FleetNode{}, err
	}
	for _, a := range roster {
		fn.Agents = append(fn.Agents, Agent{Name: a.Name, Kind: AgentKind(a.Kind), URL: a.URL, Labels: a.Labels})
	}
	runs, err := h.reg.RecentRuns(n.ID, recentRunsPerNode)
	if err != nil {
		return FleetNode{}, err
	}
	for _, r := range runs {
		fr := FleetRun{
			Agent:      r.Agent,
			Workflow:   r.Workflow,
			Status:     r.Status,
			Started:    stamp(r.Started),
			Receipt:    r.Receipt,
			ReportedAt: stamp(r.ReportedAt),
		}
		if !r.Ended.IsZero() {
			fr.Ended = stamp(r.Ended)
		}
		fn.RecentRuns = append(fn.RecentRuns, fr)
	}
	return fn, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
