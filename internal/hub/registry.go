package hub

import (
	"encoding/json"
	"sort"
	"sync"
	"time"
)

// Registry is the narrow persistence seam the hub needs. `internal/store`
// implements it over the fleet partitions (nodes, node_agents, node_runs);
// NewMemoryRegistry is the in-process implementation used by tests and by a
// zero-config dev hub.
//
// Contract notes the store implementation MUST honour:
//
//   - A node is identified by (tenant, name). Names are unique per tenant only,
//     never globally: two tenants may both own "laptop-muthu".
//   - Only the sha256 hex digest of a per-node token is ever stored
//     (Node.TokenHash). The token itself exists once, in the enroll response.
//   - ReplaceRoster is replace-set: after it returns, the node's roster is
//     exactly `agents` (removed folders disappear from the fleet).
//   - RecordRun stores the agent NAME, never a foreign key to the roster, so
//     run history outlives roster replacement.
//   - Nothing in the registry computes liveness; the hub derives it from
//     LastSeen at read time.
//
// Methods deliberately take no context, matching the existing `internal/store`
// method style.
type Registry interface {
	// UpsertNode creates the node when (Tenant, Name) is unknown and otherwise
	// updates LastSeen — and TokenHash when n.TokenHash is non-empty (a mint or
	// a rotation). It returns the stored row (ID and EnrolledAt preserved across
	// re-enrolls) and whether it was created by this call.
	UpsertNode(n Node) (stored Node, created bool, err error)

	// NodeByName resolves a node within one tenant. A miss is (_, false, nil) —
	// the caller answers 404 for both "absent" and "another tenant's".
	NodeByName(tenant, name string) (Node, bool, error)

	// NodeByTokenHash authenticates a node call by the digest of its per-node
	// token. A miss is (_, false, nil).
	NodeByTokenHash(tokenHash string) (Node, bool, error)

	// Touch records liveness for a node (the heartbeat write).
	Touch(nodeID int64, at time.Time) error

	// ReplaceRoster replaces the node's entire agent roster.
	ReplaceRoster(nodeID int64, agents []RosterAgent) error

	// Roster returns the node's current roster ordered by agent name.
	Roster(nodeID int64) ([]RosterAgent, error)

	// RecordRun appends one run receipt and returns its id (append-only).
	RecordRun(r RunRecord) (int64, error)

	// RecentRuns returns at most limit runs for the node, newest ReportedAt
	// first, ties broken by descending id.
	RecentRuns(nodeID int64, limit int) ([]RunRecord, error)

	// Nodes lists one tenant's nodes ordered by name.
	Nodes(tenant string) ([]Node, error)
}

// Node is a registered node as the registry stores it.
type Node struct {
	ID     int64
	Tenant string
	Name   string
	// TokenHash is the sha256 hex digest of the per-node token. The plaintext
	// token is never stored, logged, or returned by a read path.
	TokenHash  string
	EnrolledAt time.Time
	LastSeen   time.Time
}

// RosterAgent is one agent a node declares at enrollment.
type RosterAgent struct {
	Name   string
	Kind   string // node | a2a | skill
	URL    string
	Labels map[string]string
}

// RunRecord is one ingested run receipt. Agent is a NAME on purpose.
type RunRecord struct {
	ID         int64
	Tenant     string
	NodeID     int64
	Agent      string
	Workflow   string
	Status     string
	Started    time.Time
	Ended      time.Time // zero ⇒ still running / not reported
	Receipt    json.RawMessage
	ReportedAt time.Time
}

// ---- in-memory implementation ----

// MemoryRegistry is a mutex-guarded in-process Registry. It is the test double
// and a legitimate zero-config dev hub backend (nothing survives a restart).
type MemoryRegistry struct {
	mu     sync.RWMutex
	nextID int64
	nextRn int64
	nodes  []Node
	roster map[int64][]RosterAgent
	runs   map[int64][]RunRecord
}

// NewMemoryRegistry returns an empty in-memory registry.
func NewMemoryRegistry() *MemoryRegistry {
	return &MemoryRegistry{roster: map[int64][]RosterAgent{}, runs: map[int64][]RunRecord{}}
}

func (m *MemoryRegistry) UpsertNode(n Node) (Node, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.nodes {
		cur := &m.nodes[i]
		if cur.Tenant != n.Tenant || cur.Name != n.Name {
			continue
		}
		cur.LastSeen = n.LastSeen
		if n.TokenHash != "" {
			cur.TokenHash = n.TokenHash
		}
		return *cur, false, nil
	}
	m.nextID++
	n.ID = m.nextID
	m.nodes = append(m.nodes, n)
	return n, true, nil
}

func (m *MemoryRegistry) NodeByName(tenant, name string) (Node, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.nodes {
		if n.Tenant == tenant && n.Name == name {
			return n, true, nil
		}
	}
	return Node{}, false, nil
}

func (m *MemoryRegistry) NodeByTokenHash(hash string) (Node, bool, error) {
	if hash == "" {
		return Node{}, false, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.nodes {
		if n.TokenHash == hash {
			return n, true, nil
		}
	}
	return Node{}, false, nil
}

func (m *MemoryRegistry) Touch(nodeID int64, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.nodes {
		if m.nodes[i].ID == nodeID {
			m.nodes[i].LastSeen = at
			return nil
		}
	}
	return nil
}

func (m *MemoryRegistry) ReplaceRoster(nodeID int64, agents []RosterAgent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]RosterAgent, len(agents))
	copy(cp, agents)
	sort.Slice(cp, func(i, j int) bool { return cp[i].Name < cp[j].Name })
	m.roster[nodeID] = cp
	return nil
}

func (m *MemoryRegistry) Roster(nodeID int64) ([]RosterAgent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]RosterAgent, len(m.roster[nodeID]))
	copy(out, m.roster[nodeID])
	return out, nil
}

func (m *MemoryRegistry) RecordRun(r RunRecord) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextRn++
	r.ID = m.nextRn
	m.runs[r.NodeID] = append(m.runs[r.NodeID], r)
	return r.ID, nil
}

func (m *MemoryRegistry) RecentRuns(nodeID int64, limit int) ([]RunRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	all := m.runs[nodeID]
	out := make([]RunRecord, len(all))
	copy(out, all)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ReportedAt.Equal(out[j].ReportedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].ReportedAt.After(out[j].ReportedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryRegistry) Nodes(tenant string) ([]Node, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Node{}
	for _, n := range m.nodes {
		if n.Tenant == tenant {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
