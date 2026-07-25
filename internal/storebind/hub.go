package storebind

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/hub"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// HubRegistry implements hub.Registry over the durable store's fleet partition.
//
// The contract's shape IS the store's shape after migration 0006: a node is
// identified by (tenant, name) with a surrogate integer id, only the sha256
// DIGEST of a per-node token is stored (the hub computes it; this binding never
// sees a token value), the roster is replace-set, run receipts carry the agent
// NAME, and nothing here computes liveness — the hub derives that from LastSeen.
type HubRegistry struct {
	Store *store.Store
}

var _ hub.Registry = (*HubRegistry)(nil)

func (h *HubRegistry) UpsertNode(n hub.Node) (hub.Node, bool, error) {
	stored, created, err := h.Store.UpsertNode(store.Node{
		Tenant: n.Tenant, Name: n.Name, TokenHash: n.TokenHash,
		EnrolledAt: n.EnrolledAt, LastSeen: n.LastSeen,
	})
	if err != nil {
		return hub.Node{}, false, err
	}
	return hubNode(stored), created, nil
}

func (h *HubRegistry) NodeByName(tenant, name string) (hub.Node, bool, error) {
	n, ok, err := h.Store.NodeByName(tenant, name)
	if err != nil || !ok {
		return hub.Node{}, false, err
	}
	return hubNode(n), true, nil
}

func (h *HubRegistry) NodeByTokenHash(tokenHash string) (hub.Node, bool, error) {
	n, ok, err := h.Store.NodeByTokenHash(tokenHash)
	if err != nil || !ok {
		return hub.Node{}, false, err
	}
	return hubNode(n), true, nil
}

func (h *HubRegistry) Touch(nodeID int64, at time.Time) error {
	// A heartbeat for an unknown node is not an error at this seam: the hub has
	// already authenticated the caller, and MemoryRegistry treats it as a no-op.
	// Reporting the store's "not enrolled" here would turn a raced de-enrolment
	// into a 500.
	if err := h.Store.TouchNode(nodeID, at); err != nil {
		if _, ok, getErr := h.Store.GetNode("", nodeID); getErr == nil && !ok {
			return nil
		}
		return err
	}
	return nil
}

func (h *HubRegistry) ReplaceRoster(nodeID int64, agents []hub.RosterAgent) error {
	rows := make([]store.NodeAgent, 0, len(agents))
	for _, a := range agents {
		labels, err := encodeLabels(a.Labels)
		if err != nil {
			return fmt.Errorf("encode labels of agent %q: %w", a.Name, err)
		}
		rows = append(rows, store.NodeAgent{
			NodeID: nodeID, Name: a.Name, Kind: a.Kind, URL: a.URL, Labels: labels,
		})
	}
	return h.Store.ReplaceNodeAgents(nodeID, rows)
}

func (h *HubRegistry) Roster(nodeID int64) ([]hub.RosterAgent, error) {
	rows, err := h.Store.NodeAgents(nodeID)
	if err != nil {
		return nil, err
	}
	out := make([]hub.RosterAgent, 0, len(rows))
	for _, r := range rows {
		labels, err := decodeLabels(r.Labels)
		if err != nil {
			return nil, fmt.Errorf("decode labels of agent %q: %w", r.Name, err)
		}
		out = append(out, hub.RosterAgent{Name: r.Name, Kind: r.Kind, URL: r.URL, Labels: labels})
	}
	return out, nil
}

func (h *HubRegistry) RecordRun(r hub.RunRecord) (int64, error) {
	rec := store.NodeRun{
		NodeID: r.NodeID, Tenant: r.Tenant, Agent: r.Agent, Workflow: r.Workflow,
		Status: r.Status, Receipt: string(r.Receipt), StartedAt: r.Started,
		ReportedAt: r.ReportedAt,
	}
	// A zero Ended means "still running / not reported", which is NULL, not epoch.
	if !r.Ended.IsZero() {
		ended := r.Ended
		rec.FinishedAt = &ended
	}
	return h.Store.PutNodeRun(rec)
}

func (h *HubRegistry) RecentRuns(nodeID int64, limit int) ([]hub.RunRecord, error) {
	rows, err := h.Store.NodeRuns(nodeID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]hub.RunRecord, 0, len(rows))
	for _, r := range rows {
		rec := hub.RunRecord{
			ID: r.ID, Tenant: r.Tenant, NodeID: r.NodeID, Agent: r.Agent,
			Workflow: r.Workflow, Status: r.Status, Started: r.StartedAt,
			ReportedAt: r.ReportedAt,
		}
		if r.Receipt != "" {
			rec.Receipt = json.RawMessage(r.Receipt)
		}
		if r.FinishedAt != nil {
			rec.Ended = *r.FinishedAt
		}
		out = append(out, rec)
	}
	return out, nil
}

func (h *HubRegistry) Nodes(tenant string) ([]hub.Node, error) {
	// The window is irrelevant here: liveness is the hub's read-side derivation,
	// so this binding asks for the rows and discards the store's own verdict.
	rows, err := h.Store.ListNodes(tenant, 0)
	if err != nil {
		return nil, err
	}
	out := make([]hub.Node, 0, len(rows))
	for _, st := range rows {
		out = append(out, hubNode(st.Node))
	}
	return out, nil
}

func hubNode(n store.Node) hub.Node {
	return hub.Node{
		ID: n.ID, Tenant: n.Tenant, Name: n.Name, TokenHash: n.TokenHash,
		EnrolledAt: n.EnrolledAt, LastSeen: n.LastSeen,
	}
}

// encodeLabels renders a roster label set for the opaque JSON column. An empty
// set is stored as the empty string, so a labelless agent round-trips to nil
// rather than to an empty map.
func encodeLabels(labels map[string]string) (string, error) {
	if len(labels) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(labels)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func decodeLabels(raw string) (map[string]string, error) {
	if raw == "" {
		return nil, nil
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}
