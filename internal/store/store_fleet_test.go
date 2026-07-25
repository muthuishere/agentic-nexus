package store

import (
	"testing"
	"time"
)

func fleetCases() []storeCase {
	return []storeCase{
		{"node upsert doubles as heartbeat", caseNodeUpsertAndHeartbeat},
		{"node roster is replace-set", caseNodeRosterReplaceSet},
		{"liveness is read side from injected clock", caseNodeLiveness},
		{"node reads are tenant scoped", caseNodeTenantScoped},
		{"node runs survive roster replacement", caseNodeRunsSurviveRoster},
		{"node run filters", caseNodeRunFilters},
	}
}

func caseNodeUpsertAndHeartbeat(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	n := Node{ID: "node-1", Tenant: "acme", Name: "muthu-laptop", Version: "0.1.0",
		Addr: "http://10.0.0.9:8080", TokenHash: "sha256-of-node-token", Labels: `{"os":"darwin"}`,
		EnrolledAt: t0, LastSeen: t0}
	if err := s.UpsertNode(n); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	got, ok, err := s.GetNode("acme", "node-1")
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if got.Name != "muthu-laptop" || got.Addr != "http://10.0.0.9:8080" || got.TokenHash != "sha256-of-node-token" {
		t.Fatalf("node: %+v", got)
	}
	// Re-enrolment is idempotent and refreshes last_seen without duplicating.
	t1 := t0.Add(time.Minute)
	n.LastSeen = t1
	n.Version = "0.1.1"
	if err := s.UpsertNode(n); err != nil {
		t.Fatalf("re-enroll: %v", err)
	}
	got, _, _ = s.GetNode("acme", "node-1")
	if got.Version != "0.1.1" || !got.LastSeen.Equal(t1) || !got.EnrolledAt.Equal(t0) {
		t.Fatalf("after re-enroll: %+v", got)
	}
	// A bare heartbeat only moves last_seen.
	t2 := t1.Add(2 * time.Minute)
	if err := s.TouchNode("node-1", t2); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	got, _, _ = s.GetNode("acme", "node-1")
	if !got.LastSeen.Equal(t2) || got.Version != "0.1.1" {
		t.Fatalf("after heartbeat: %+v", got)
	}
	if err := s.TouchNode("ghost", t2); err == nil {
		t.Fatal("heartbeat for an unknown node must error")
	}
}

func caseNodeRosterReplaceSet(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	if err := s.UpsertNode(Node{ID: "n1", Tenant: "acme", Name: "laptop", EnrolledAt: t0, LastSeen: t0}); err != nil {
		t.Fatal(err)
	}
	first := []NodeAgent{
		{NodeID: "n1", Name: "reviewer", Description: "pr review", ManifestHash: "h1", UpdatedAt: t0},
		{NodeID: "n1", Name: "digest", Description: "daily digest", ManifestHash: "h2", UpdatedAt: t0},
	}
	if err := s.ReplaceNodeAgents("n1", first); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got, err := s.NodeAgents("n1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "digest" || got[1].Name != "reviewer" {
		t.Fatalf("roster (ordered by name): %+v", got)
	}
	// Re-enrolling with one fewer agent removes it: the roster IS the set.
	if err := s.ReplaceNodeAgents("n1", first[:1]); err != nil {
		t.Fatal(err)
	}
	got, _ = s.NodeAgents("n1")
	if len(got) != 1 || got[0].Name != "reviewer" {
		t.Fatalf("after shrink: %+v", got)
	}
	// An empty roster is legal (node with no agents).
	if err := s.ReplaceNodeAgents("n1", nil); err != nil {
		t.Fatal(err)
	}
	got, _ = s.NodeAgents("n1")
	if len(got) != 0 {
		t.Fatalf("after empty replace: %+v", got)
	}
}

func caseNodeLiveness(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	clock := t0
	s.SetClock(func() time.Time { return clock })

	nodes := []Node{
		{ID: "fresh", Tenant: "acme", Name: "fresh", EnrolledAt: t0, LastSeen: t0},
		{ID: "quiet", Tenant: "acme", Name: "quiet", EnrolledAt: t0, LastSeen: t0.Add(-10 * time.Minute)},
	}
	for _, n := range nodes {
		if err := s.UpsertNode(n); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		now    time.Time
		window time.Duration
		want   map[string]bool // node id -> online
	}{
		{"both inside a wide window", t0, time.Hour, map[string]bool{"fresh": true, "quiet": true}},
		{"quiet node is offline", t0, 5 * time.Minute, map[string]bool{"fresh": true, "quiet": false}},
		{"clock moves on, both go offline", t0.Add(30 * time.Minute), 5 * time.Minute, map[string]bool{"fresh": false, "quiet": false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock = tc.now
			got, err := s.ListNodes("acme", tc.window)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d nodes, want %d", len(got), len(tc.want))
			}
			for _, st := range got {
				want, known := tc.want[st.Node.ID]
				if !known {
					t.Fatalf("unexpected node %s", st.Node.ID)
				}
				if st.Online != want {
					t.Fatalf("node %s online=%v want %v (age %v)", st.Node.ID, st.Online, want, st.Age)
				}
				if st.Age < 0 {
					t.Fatalf("node %s negative age %v", st.Node.ID, st.Age)
				}
			}
			// History is intact regardless of liveness.
			if _, ok, err := s.GetNode("acme", "quiet"); err != nil || !ok {
				t.Fatalf("offline node must still exist: ok=%v err=%v", ok, err)
			}
		})
	}
}

func caseNodeTenantScoped(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return t0 })
	for _, n := range []Node{
		{ID: "a1", Tenant: "tenant-a", Name: "a1", EnrolledAt: t0, LastSeen: t0},
		{ID: "b1", Tenant: "tenant-b", Name: "b1", EnrolledAt: t0, LastSeen: t0},
	} {
		if err := s.UpsertNode(n); err != nil {
			t.Fatal(err)
		}
	}
	// A cross-tenant read must be indistinguishable from "does not exist" so the
	// hub can answer 404 and never 403.
	if _, ok, err := s.GetNode("tenant-a", "b1"); err != nil || ok {
		t.Fatalf("cross-tenant read: ok=%v err=%v", ok, err)
	}
	got, err := s.ListNodes("tenant-a", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Node.ID != "a1" {
		t.Fatalf("tenant-scoped list: %+v", got)
	}
	// No tenant filter = the whole fleet (admin path).
	all, err := s.ListNodes("", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("unscoped list: %+v", all)
	}
}

// caseNodeRunsSurviveRoster is the D6 guarantee: run receipts are keyed by agent
// NAME, so replacing the roster (or dropping the agent entirely) never orphans
// history.
func caseNodeRunsSurviveRoster(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	if err := s.UpsertNode(Node{ID: "n1", Tenant: "acme", Name: "laptop", EnrolledAt: t0, LastSeen: t0}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceNodeAgents("n1", []NodeAgent{{NodeID: "n1", Name: "reviewer", ManifestHash: "h1", UpdatedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	fin := t0.Add(4 * time.Second)
	r := NodeRun{ID: "run-1", NodeID: "n1", Tenant: "acme", Agent: "reviewer", Status: RunSucceeded,
		Prompt: "review pr 7", Answer: "lgtm", Verdict: "supported", Tokens: 900, StartedAt: t0, FinishedAt: &fin}
	if err := s.IngestNodeRun(r); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	// Ingest is idempotent on the receipt id.
	if err := s.IngestNodeRun(r); err != nil {
		t.Fatalf("re-ingest: %v", err)
	}
	// Roster replaced (agent removed, then re-registered) — history stands.
	if err := s.ReplaceNodeAgents("n1", nil); err != nil {
		t.Fatal(err)
	}
	runs, err := s.NodeRunsByAgent("acme", "reviewer", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("history after roster wipe: %+v", runs)
	}
	if runs[0].Answer != "lgtm" || runs[0].Tokens != 900 || runs[0].FinishedAt == nil {
		t.Fatalf("receipt: %+v", runs[0])
	}
	if err := s.ReplaceNodeAgents("n1", []NodeAgent{{NodeID: "n1", Name: "reviewer", ManifestHash: "h2", UpdatedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	runs, _ = s.NodeRunsByAgent("acme", "reviewer", 0)
	if len(runs) != 1 {
		t.Fatalf("history after re-register: %+v", runs)
	}
}

func caseNodeRunFilters(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	for _, n := range []Node{
		{ID: "n1", Tenant: "t1", Name: "n1", EnrolledAt: t0, LastSeen: t0},
		{ID: "n2", Tenant: "t2", Name: "n2", EnrolledAt: t0, LastSeen: t0},
	} {
		if err := s.UpsertNode(n); err != nil {
			t.Fatal(err)
		}
	}
	seed := []NodeRun{
		{ID: "r1", NodeID: "n1", Tenant: "t1", Agent: "a", Status: RunSucceeded, StartedAt: t0},
		{ID: "r2", NodeID: "n1", Tenant: "t1", Agent: "b", Status: RunFailed, StartedAt: t0.Add(time.Second)},
		{ID: "r3", NodeID: "n2", Tenant: "t2", Agent: "a", Status: RunSucceeded, StartedAt: t0.Add(2 * time.Second)},
	}
	for _, r := range seed {
		if err := s.IngestNodeRun(r); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		filter NodeRunFilter
		want   []string
	}{
		{"all newest first", NodeRunFilter{}, []string{"r3", "r2", "r1"}},
		{"by tenant", NodeRunFilter{Tenant: "t1"}, []string{"r2", "r1"}},
		{"by node", NodeRunFilter{NodeID: "n2"}, []string{"r3"}},
		{"by agent", NodeRunFilter{Agent: "a"}, []string{"r3", "r1"}},
		{"tenant scopes agent", NodeRunFilter{Tenant: "t1", Agent: "a"}, []string{"r1"}},
		{"limit", NodeRunFilter{Limit: 2}, []string{"r3", "r2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.ListNodeRuns(tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d runs, want %d: %+v", len(got), len(tc.want), got)
			}
			for i, id := range tc.want {
				if got[i].ID != id {
					t.Fatalf("pos %d: got %s want %s", i, got[i].ID, id)
				}
			}
		})
	}
}
