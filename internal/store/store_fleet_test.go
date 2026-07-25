package store

import (
	"testing"
	"time"
)

func fleetCases() []storeCase {
	return []storeCase{
		{"node upsert doubles as heartbeat", caseNodeUpsertAndHeartbeat},
		{"node identity is tenant and name", caseNodeIdentityIsTenantAndName},
		{"node lookup by token digest", caseNodeByTokenHash},
		{"node roster is replace-set", caseNodeRosterReplaceSet},
		{"liveness is read side from injected clock", caseNodeLiveness},
		{"node reads are tenant scoped", caseNodeTenantScoped},
		{"node runs survive roster replacement", caseNodeRunsSurviveRoster},
		{"node runs are ordered by report time", caseNodeRunsRecent},
		{"node run filters", caseNodeRunFilters},
	}
}

// mustNode enrols a node and fails the test if that does not work.
func mustNode(t *testing.T, s *Store, n Node) Node {
	t.Helper()
	stored, _, err := s.UpsertNode(n)
	if err != nil {
		t.Fatalf("enroll %s/%s: %v", n.Tenant, n.Name, err)
	}
	return stored
}

func caseNodeUpsertAndHeartbeat(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	n := Node{Tenant: "acme", Name: "muthu-laptop", Version: "0.1.0",
		Addr: "http://10.0.0.9:8080", TokenHash: "sha256-of-node-token", Labels: `{"os":"darwin"}`,
		EnrolledAt: t0, LastSeen: t0}
	stored, created, err := s.UpsertNode(n)
	if err != nil || !created {
		t.Fatalf("enroll: %v created=%v", err, created)
	}
	if stored.ID == 0 {
		t.Fatal("enrolment must mint an id")
	}
	got, ok, err := s.GetNode("acme", stored.ID)
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if got.Name != "muthu-laptop" || got.Addr != "http://10.0.0.9:8080" || got.TokenHash != "sha256-of-node-token" {
		t.Fatalf("node: %+v", got)
	}
	// Re-enrolment is idempotent and refreshes last_seen without duplicating, and
	// keeps the same id and enrolled_at.
	t1 := t0.Add(time.Minute)
	n.LastSeen = t1
	n.Version = "0.1.1"
	again, created, err := s.UpsertNode(n)
	if err != nil || created {
		t.Fatalf("re-enroll: %v created=%v", err, created)
	}
	if again.ID != stored.ID {
		t.Fatalf("re-enrolment changed the id: %d then %d", stored.ID, again.ID)
	}
	got, _, _ = s.GetNode("acme", stored.ID)
	if got.Version != "0.1.1" || !got.LastSeen.Equal(t1) || !got.EnrolledAt.Equal(t0) {
		t.Fatalf("after re-enroll: %+v", got)
	}
	// A re-enrol that reports nothing new must not erase what is stored — most
	// importantly, it must not wipe the token digest.
	t2 := t1.Add(time.Minute)
	if _, _, err := s.UpsertNode(Node{Tenant: "acme", Name: "muthu-laptop", LastSeen: t2}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.GetNode("acme", stored.ID)
	if got.TokenHash != "sha256-of-node-token" || got.Version != "0.1.1" || got.Addr == "" {
		t.Fatalf("empty fields must not overwrite: %+v", got)
	}
	// A bare heartbeat only moves last_seen.
	t3 := t2.Add(2 * time.Minute)
	if err := s.TouchNode(stored.ID, t3); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	got, _, _ = s.GetNode("acme", stored.ID)
	if !got.LastSeen.Equal(t3) || got.Version != "0.1.1" {
		t.Fatalf("after heartbeat: %+v", got)
	}
	if err := s.TouchNode(stored.ID+9999, t3); err == nil {
		t.Fatal("heartbeat for an unknown node must error")
	}
	if _, _, err := s.UpsertNode(Node{Tenant: "acme", LastSeen: t3}); err == nil {
		t.Fatal("a node with no name has no identity and must be rejected")
	}
}

// caseNodeIdentityIsTenantAndName is design D6's identity rule: a name is unique
// per tenant only, so two tenants may both own "laptop-muthu" and each gets its
// own node.
func caseNodeIdentityIsTenantAndName(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	a := mustNode(t, s, Node{Tenant: "tenant-a", Name: "laptop-muthu", EnrolledAt: t0, LastSeen: t0})
	b := mustNode(t, s, Node{Tenant: "tenant-b", Name: "laptop-muthu", EnrolledAt: t0, LastSeen: t0})
	if a.ID == b.ID {
		t.Fatalf("same name in two tenants must be two nodes: %d / %d", a.ID, b.ID)
	}
	// Re-enrolling the same (tenant, name) hits the SAME row.
	again := mustNode(t, s, Node{Tenant: "tenant-a", Name: "laptop-muthu", LastSeen: t0.Add(time.Minute)})
	if again.ID != a.ID {
		t.Fatalf("re-enrol minted a second node: %d then %d", a.ID, again.ID)
	}
	byName, ok, err := s.NodeByName("tenant-b", "laptop-muthu")
	if err != nil || !ok || byName.ID != b.ID {
		t.Fatalf("NodeByName: %+v ok=%v err=%v", byName, ok, err)
	}
	// Another tenant's name is absent, not an error — the caller answers 404.
	if _, ok, err := s.NodeByName("tenant-c", "laptop-muthu"); err != nil || ok {
		t.Fatalf("cross-tenant NodeByName: ok=%v err=%v", ok, err)
	}
}

// caseNodeByTokenHash is how a node call authenticates: by the DIGEST of its
// per-node token. Nothing stores the token value, and an empty digest — the
// default of a node that never minted one — must never match.
func caseNodeByTokenHash(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	mustNode(t, s, Node{Tenant: "acme", Name: "with-token", TokenHash: "digest-1", EnrolledAt: t0, LastSeen: t0})
	mustNode(t, s, Node{Tenant: "acme", Name: "no-token", EnrolledAt: t0, LastSeen: t0})

	cases := []struct {
		name     string
		hash     string
		wantOK   bool
		wantNode string
	}{
		{"known digest", "digest-1", true, "with-token"},
		{"unknown digest", "digest-nope", false, ""},
		{"empty digest never matches", "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := s.NodeByTokenHash(tc.hash)
			if err != nil {
				t.Fatal(err)
			}
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (%+v)", ok, tc.wantOK, got)
			}
			if ok && got.Name != tc.wantNode {
				t.Fatalf("node = %q, want %q", got.Name, tc.wantNode)
			}
		})
	}
	// Rotation: a new digest replaces the old one, and the old one stops working.
	mustNode(t, s, Node{Tenant: "acme", Name: "with-token", TokenHash: "digest-2", LastSeen: t0})
	if _, ok, _ := s.NodeByTokenHash("digest-1"); ok {
		t.Fatal("a rotated-away digest must stop authenticating")
	}
	if got, ok, _ := s.NodeByTokenHash("digest-2"); !ok || got.Name != "with-token" {
		t.Fatalf("rotated digest: ok=%v %+v", ok, got)
	}
}

func caseNodeRosterReplaceSet(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	n := mustNode(t, s, Node{Tenant: "acme", Name: "laptop", EnrolledAt: t0, LastSeen: t0})
	first := []NodeAgent{
		{NodeID: n.ID, Name: "reviewer", Kind: "node", URL: "http://10.0.0.9:8080",
			Description: "pr review", ManifestHash: "h1", Labels: `{"team":"core"}`, UpdatedAt: t0},
		{NodeID: n.ID, Name: "digest", Kind: "skill", Description: "daily digest", ManifestHash: "h2", UpdatedAt: t0},
	}
	if err := s.ReplaceNodeAgents(n.ID, first); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got, err := s.NodeAgents(n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "digest" || got[1].Name != "reviewer" {
		t.Fatalf("roster (ordered by name): %+v", got)
	}
	if got[1].Kind != "node" || got[1].URL != "http://10.0.0.9:8080" || got[1].Labels != `{"team":"core"}` {
		t.Fatalf("roster entry must round-trip kind/url/labels: %+v", got[1])
	}
	// Re-enrolling with one fewer agent removes it: the roster IS the set.
	if err := s.ReplaceNodeAgents(n.ID, first[:1]); err != nil {
		t.Fatal(err)
	}
	got, _ = s.NodeAgents(n.ID)
	if len(got) != 1 || got[0].Name != "reviewer" {
		t.Fatalf("after shrink: %+v", got)
	}
	// An empty roster is legal (node with no agents).
	if err := s.ReplaceNodeAgents(n.ID, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = s.NodeAgents(n.ID)
	if len(got) != 0 {
		t.Fatalf("after empty replace: %+v", got)
	}
}

func caseNodeLiveness(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	clock := t0
	s.SetClock(func() time.Time { return clock })

	ids := map[string]int64{}
	for _, n := range []Node{
		{Tenant: "acme", Name: "fresh", EnrolledAt: t0, LastSeen: t0},
		{Tenant: "acme", Name: "quiet", EnrolledAt: t0, LastSeen: t0.Add(-10 * time.Minute)},
	} {
		ids[n.Name] = mustNode(t, s, n).ID
	}
	cases := []struct {
		name   string
		now    time.Time
		window time.Duration
		want   map[string]bool // node name -> online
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
				want, known := tc.want[st.Node.Name]
				if !known {
					t.Fatalf("unexpected node %s", st.Node.Name)
				}
				if st.Online != want {
					t.Fatalf("node %s online=%v want %v (age %v)", st.Node.Name, st.Online, want, st.Age)
				}
				if st.Age < 0 {
					t.Fatalf("node %s negative age %v", st.Node.Name, st.Age)
				}
			}
			// History is intact regardless of liveness.
			if _, ok, err := s.GetNode("acme", ids["quiet"]); err != nil || !ok {
				t.Fatalf("offline node must still exist: ok=%v err=%v", ok, err)
			}
		})
	}
}

func caseNodeTenantScoped(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return t0 })
	a := mustNode(t, s, Node{Tenant: "tenant-a", Name: "a1", EnrolledAt: t0, LastSeen: t0})
	b := mustNode(t, s, Node{Tenant: "tenant-b", Name: "b1", EnrolledAt: t0, LastSeen: t0})

	// A cross-tenant read must be indistinguishable from "does not exist" so the
	// hub can answer 404 and never 403.
	if _, ok, err := s.GetNode("tenant-a", b.ID); err != nil || ok {
		t.Fatalf("cross-tenant read: ok=%v err=%v", ok, err)
	}
	got, err := s.ListNodes("tenant-a", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Node.ID != a.ID {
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
	n := mustNode(t, s, Node{Tenant: "acme", Name: "laptop", EnrolledAt: t0, LastSeen: t0})
	if err := s.ReplaceNodeAgents(n.ID, []NodeAgent{{NodeID: n.ID, Name: "reviewer", ManifestHash: "h1", UpdatedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	fin := t0.Add(4 * time.Second)
	r := NodeRun{ReceiptID: "run-1", NodeID: n.ID, Tenant: "acme", Agent: "reviewer",
		Workflow: "review", Status: RunSucceeded, Prompt: "review pr 7", Answer: "lgtm",
		Verdict: "supported", Receipt: `{"turns":3}`, Tokens: 900,
		StartedAt: t0, FinishedAt: &fin, ReportedAt: fin}
	id, err := s.PutNodeRun(r)
	if err != nil || id == 0 {
		t.Fatalf("ingest: %v id=%d", err, id)
	}
	// Ingest is idempotent on the reporter's receipt id.
	again, err := s.PutNodeRun(r)
	if err != nil {
		t.Fatalf("re-ingest: %v", err)
	}
	if again != id {
		t.Fatalf("re-ingest minted a second row: %d then %d", id, again)
	}
	// Roster replaced (agent removed, then re-registered) — history stands.
	if err := s.ReplaceNodeAgents(n.ID, nil); err != nil {
		t.Fatal(err)
	}
	runs, err := s.NodeRunsByAgent("acme", "reviewer", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("history after roster wipe: %+v", runs)
	}
	if runs[0].Answer != "lgtm" || runs[0].Tokens != 900 || runs[0].FinishedAt == nil ||
		runs[0].Workflow != "review" || runs[0].Receipt != `{"turns":3}` {
		t.Fatalf("receipt: %+v", runs[0])
	}
	if err := s.ReplaceNodeAgents(n.ID, []NodeAgent{{NodeID: n.ID, Name: "reviewer", ManifestHash: "h2", UpdatedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	runs, _ = s.NodeRunsByAgent("acme", "reviewer", 0)
	if len(runs) != 1 {
		t.Fatalf("history after re-register: %+v", runs)
	}
}

// caseNodeRunsRecent covers the append-only path: a report with no receipt id is
// never deduplicated, and a node's runs read newest-REPORTED first.
func caseNodeRunsRecent(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	n := mustNode(t, s, Node{Tenant: "acme", Name: "laptop", EnrolledAt: t0, LastSeen: t0})
	other := mustNode(t, s, Node{Tenant: "acme", Name: "desktop", EnrolledAt: t0, LastSeen: t0})

	// Two identical reports without a receipt id are two runs, not one.
	var ids []int64
	for i := 0; i < 2; i++ {
		id, err := s.PutNodeRun(NodeRun{NodeID: n.ID, Tenant: "acme", Agent: "reviewer",
			Status: RunSucceeded, StartedAt: t0, ReportedAt: t0})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if ids[0] == ids[1] {
		t.Fatalf("append-only reports must not be deduplicated: %v", ids)
	}
	later, err := s.PutNodeRun(NodeRun{NodeID: n.ID, Tenant: "acme", Agent: "digest",
		Status: RunFailed, StartedAt: t0, ReportedAt: t0.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutNodeRun(NodeRun{NodeID: other.ID, Tenant: "acme", Agent: "reviewer",
		Status: RunSucceeded, StartedAt: t0, ReportedAt: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.NodeRuns(n.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Newest reported first, ties by descending id — and only this node's runs.
	want := []int64{later, ids[1], ids[0]}
	if len(got) != len(want) {
		t.Fatalf("got %d runs, want %d: %+v", len(got), len(want), got)
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("pos %d: got id %d want %d", i, got[i].ID, id)
		}
	}
	limited, err := s.NodeRuns(n.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 2 || limited[0].ID != later {
		t.Fatalf("limited: %+v", limited)
	}
}

func caseNodeRunFilters(t *testing.T, f *fixture) {
	s := f.open(t)
	t0 := time.Date(2026, 7, 24, 14, 0, 0, 0, time.UTC)
	n1 := mustNode(t, s, Node{Tenant: "t1", Name: "n1", EnrolledAt: t0, LastSeen: t0})
	n2 := mustNode(t, s, Node{Tenant: "t2", Name: "n2", EnrolledAt: t0, LastSeen: t0})
	seed := []NodeRun{
		{ReceiptID: "r1", NodeID: n1.ID, Tenant: "t1", Agent: "a", Status: RunSucceeded, StartedAt: t0, ReportedAt: t0},
		{ReceiptID: "r2", NodeID: n1.ID, Tenant: "t1", Agent: "b", Status: RunFailed, StartedAt: t0.Add(time.Second), ReportedAt: t0},
		{ReceiptID: "r3", NodeID: n2.ID, Tenant: "t2", Agent: "a", Status: RunSucceeded, StartedAt: t0.Add(2 * time.Second), ReportedAt: t0},
	}
	for _, r := range seed {
		if err := s.IngestNodeRun(r); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		filter NodeRunFilter
		want   []string // expected receipt ids, newest-started first
	}{
		{"all newest first", NodeRunFilter{}, []string{"r3", "r2", "r1"}},
		{"by tenant", NodeRunFilter{Tenant: "t1"}, []string{"r2", "r1"}},
		{"by node", NodeRunFilter{NodeID: n2.ID}, []string{"r3"}},
		{"by agent", NodeRunFilter{Agent: "a"}, []string{"r3", "r1"}},
		{"by status", NodeRunFilter{Status: RunFailed}, []string{"r2"}},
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
				if got[i].ReceiptID != id {
					t.Fatalf("pos %d: got %s want %s", i, got[i].ReceiptID, id)
				}
			}
		})
	}
}
