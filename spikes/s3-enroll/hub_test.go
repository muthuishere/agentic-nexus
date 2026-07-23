package enroll

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

const testToken = "spike-shared-token"

// fakeClock is the injectable time source: liveness math never touches time.Now.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestHub(t *testing.T, clk *fakeClock) (*Hub, *httptest.Server) {
	t.Helper()
	h, err := NewHub(filepath.Join(t.TempDir(), "hub.db"), testToken, WithClock(clk.now))
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(func() { srv.Close(); h.Close() })
	return h, srv
}

func post(t *testing.T, url, token string, body any) *http.Response {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	return resp
}

func decode[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	defer resp.Body.Close()
	var v T
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return v
}

func TestAuth(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)}
	_, srv := newTestHub(t, clk)

	tests := []struct {
		name   string
		path   string
		token  string
		body   any
		status int
	}{
		{"enroll no token anywhere", "/enroll", "", EnrollRequest{Node: "n1"}, http.StatusUnauthorized},
		{"enroll wrong header token", "/enroll", "nope", EnrollRequest{Node: "n1"}, http.StatusUnauthorized},
		{"enroll body token accepted", "/enroll", "", EnrollRequest{Node: "n1", Token: testToken}, http.StatusOK},
		{"enroll header token accepted", "/enroll", testToken, EnrollRequest{Node: "n2"}, http.StatusOK},
		{"heartbeat no token", "/heartbeat", "", HeartbeatRequest{Node: "n1"}, http.StatusUnauthorized},
		{"heartbeat wrong token", "/heartbeat", "nope", HeartbeatRequest{Node: "n1"}, http.StatusUnauthorized},
		{"runs no token", "/runs", "", RunReport{Node: "n1", Agent: "a", Status: "succeeded", Started: clk.t}, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := post(t, srv.URL+tt.path, tt.token, tt.body)
			resp.Body.Close()
			if resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.status)
			}
		})
	}
}

func TestEnrollValidation(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)}
	_, srv := newTestHub(t, clk)

	tests := []struct {
		name   string
		req    EnrollRequest
		status int
	}{
		{"missing node", EnrollRequest{Token: testToken}, http.StatusBadRequest},
		{"bad kind", EnrollRequest{Node: "n", Token: testToken, Agents: []Agent{{Name: "a", Kind: "robot"}}}, http.StatusBadRequest},
		{"missing agent name", EnrollRequest{Node: "n", Token: testToken, Agents: []Agent{{Kind: KindA2A}}}, http.StatusBadRequest},
		{"ok all kinds", EnrollRequest{Node: "n", Token: testToken, Agents: []Agent{
			{Name: "a", Kind: KindNode}, {Name: "b", Kind: KindA2A}, {Name: "c", Kind: KindSkill},
		}}, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := post(t, srv.URL+"/enroll", "", tt.req)
			resp.Body.Close()
			if resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.status)
			}
		})
	}
}

// TestFleetScenario is the spike's headline test: two nodes enroll, heartbeat,
// report runs; /fleet shows the aggregate with liveness derived from the
// injected clock (one node has gone stale).
func TestFleetScenario(t *testing.T) {
	start := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	_, srv := newTestHub(t, clk)

	// Node 1: a platform node with two agents.
	enroll1 := EnrollRequest{
		Node: "laptop-muthu",
		Agents: []Agent{
			{Name: "researcher", Kind: KindNode, URL: "http://10.0.0.5:8801/a2a", Labels: map[string]string{"team": "platform"}},
			{Name: "writer", Kind: KindA2A, URL: "http://10.0.0.5:8802/a2a"},
		},
	}
	r1 := decode[EnrollResponse](t, post(t, srv.URL+"/enroll", testToken, enroll1))
	if r1.NodeID == 0 || r1.Agents != 2 || r1.Renewed {
		t.Fatalf("enroll1 = %+v, want new node with 2 agents", r1)
	}

	// Node 2: a wrapped skill.
	enroll2 := EnrollRequest{
		Node:  "repo-ci-box",
		Token: testToken, // body-token path
		Agents: []Agent{
			{Name: "release-notes", Kind: KindSkill, Labels: map[string]string{"source": "SKILL.md"}},
		},
	}
	r2 := decode[EnrollResponse](t, post(t, srv.URL+"/enroll", "", enroll2))
	if r2.NodeID == r1.NodeID {
		t.Fatalf("node ids must differ: %d vs %d", r1.NodeID, r2.NodeID)
	}

	// Both report runs.
	clk.advance(30 * time.Second)
	ended := clk.t.Add(-5 * time.Second)
	run1 := RunReport{
		Node: "laptop-muthu", Agent: "researcher", Workflow: "daily-brief",
		Status: "succeeded", Started: start, Ended: &ended,
		Receipt: json.RawMessage(`{"tokens": 1234, "model": "hub/gpt"}`),
	}
	if rr := decode[RunResponse](t, post(t, srv.URL+"/runs", testToken, run1)); rr.RunID == 0 {
		t.Fatalf("run1 not stored: %+v", rr)
	}
	run2 := RunReport{Node: "repo-ci-box", Agent: "release-notes", Status: "failed", Started: clk.t}
	if rr := decode[RunResponse](t, post(t, srv.URL+"/runs", testToken, run2)); rr.RunID == 0 {
		t.Fatalf("run2 not stored: %+v", rr)
	}

	// Node 1 heartbeats now; node 2 stays silent and goes stale.
	clk.advance(2 * time.Minute)
	hb := decode[HeartbeatResponse](t, post(t, srv.URL+"/heartbeat", testToken, HeartbeatRequest{Node: "laptop-muthu"}))
	if !hb.OK || hb.LastSeen != clk.t.Format(time.RFC3339) {
		t.Fatalf("heartbeat = %+v, want last_seen %s", hb, clk.t.Format(time.RFC3339))
	}

	clk.advance(60 * time.Second) // node1 seen 60s ago (live @90s window); node2 seen 3m30s ago (stale)
	resp, err := http.Get(srv.URL + "/fleet")
	if err != nil {
		t.Fatalf("GET /fleet: %v", err)
	}
	fleet := decode[FleetResponse](t, resp)

	if fleet.GeneratedAt != clk.t.Format(time.RFC3339) {
		t.Errorf("generated_at = %s, want %s", fleet.GeneratedAt, clk.t.Format(time.RFC3339))
	}
	if fleet.LivenessWindowS != 90 {
		t.Errorf("liveness_window_seconds = %d, want 90", fleet.LivenessWindowS)
	}
	if len(fleet.Nodes) != 2 {
		t.Fatalf("nodes = %d, want 2", len(fleet.Nodes))
	}

	byName := map[string]FleetNode{}
	for _, n := range fleet.Nodes {
		byName[n.Name] = n
	}

	n1, ok := byName["laptop-muthu"]
	if !ok {
		t.Fatal("laptop-muthu missing from fleet")
	}
	if !n1.Live {
		t.Errorf("laptop-muthu live = false, want true (seen 60s ago)")
	}
	if len(n1.Agents) != 2 || n1.Agents[0].Name != "researcher" || n1.Agents[0].Kind != KindNode ||
		n1.Agents[0].Labels["team"] != "platform" || n1.Agents[1].Name != "writer" {
		t.Errorf("laptop-muthu agents = %+v", n1.Agents)
	}
	if len(n1.RecentRuns) != 1 {
		t.Fatalf("laptop-muthu runs = %d, want 1", len(n1.RecentRuns))
	}
	got := n1.RecentRuns[0]
	if got.Agent != "researcher" || got.Workflow != "daily-brief" || got.Status != "succeeded" ||
		got.Started != start.Format(time.RFC3339) || got.Ended == "" {
		t.Errorf("laptop-muthu run = %+v", got)
	}
	var receipt map[string]any
	if err := json.Unmarshal(got.Receipt, &receipt); err != nil || receipt["tokens"] != float64(1234) {
		t.Errorf("receipt round-trip failed: %s (err %v)", got.Receipt, err)
	}

	n2, ok := byName["repo-ci-box"]
	if !ok {
		t.Fatal("repo-ci-box missing from fleet")
	}
	if n2.Live {
		t.Errorf("repo-ci-box live = true, want false (stale: enrolled 3m30s ago, no heartbeat)")
	}
	if len(n2.Agents) != 1 || n2.Agents[0].Kind != KindSkill || n2.Agents[0].URL != "" {
		t.Errorf("repo-ci-box agents = %+v", n2.Agents)
	}
	if len(n2.RecentRuns) != 1 || n2.RecentRuns[0].Status != "failed" || n2.RecentRuns[0].Receipt != nil {
		t.Errorf("repo-ci-box runs = %+v", n2.RecentRuns)
	}
}

func TestReEnrollReplacesAgentSet(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)}
	_, srv := newTestHub(t, clk)

	first := EnrollRequest{Node: "n", Agents: []Agent{
		{Name: "keep", Kind: KindA2A, URL: "http://old"},
		{Name: "drop", Kind: KindA2A},
	}}
	r1 := decode[EnrollResponse](t, post(t, srv.URL+"/enroll", testToken, first))

	second := EnrollRequest{Node: "n", Agents: []Agent{
		{Name: "keep", Kind: KindA2A, URL: "http://new"},
		{Name: "added", Kind: KindSkill},
	}}
	r2 := decode[EnrollResponse](t, post(t, srv.URL+"/enroll", testToken, second))
	if r2.NodeID != r1.NodeID {
		t.Fatalf("re-enroll changed node id: %d -> %d", r1.NodeID, r2.NodeID)
	}
	if !r2.Renewed {
		t.Errorf("renewed = false, want true")
	}

	resp, err := http.Get(srv.URL + "/fleet")
	if err != nil {
		t.Fatalf("GET /fleet: %v", err)
	}
	fleet := decode[FleetResponse](t, resp)
	if len(fleet.Nodes) != 1 {
		t.Fatalf("nodes = %d, want 1", len(fleet.Nodes))
	}
	agents := fleet.Nodes[0].Agents
	if len(agents) != 2 {
		t.Fatalf("agents = %+v, want [added keep]", agents)
	}
	if agents[0].Name != "added" || agents[1].Name != "keep" || agents[1].URL != "http://new" {
		t.Errorf("replace-set failed: %+v", agents)
	}
}

func TestHeartbeatAndRunsRequireEnrolledNode(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)}
	_, srv := newTestHub(t, clk)

	tests := []struct {
		name string
		path string
		body any
	}{
		{"heartbeat unknown node", "/heartbeat", HeartbeatRequest{Node: "ghost"}},
		{"run for unknown node", "/runs", RunReport{Node: "ghost", Agent: "a", Status: "succeeded", Started: clk.t}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := post(t, srv.URL+tt.path, testToken, tt.body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", resp.StatusCode)
			}
		})
	}
}

func TestRecentRunsCapped(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)}
	_, srv := newTestHub(t, clk)

	post(t, srv.URL+"/enroll", testToken, EnrollRequest{Node: "busy"}).Body.Close()
	for i := 0; i < recentRunsPerNode+5; i++ {
		clk.advance(time.Second)
		rr := RunReport{Node: "busy", Agent: "a", Status: fmt.Sprintf("run-%d", i), Started: clk.t}
		post(t, srv.URL+"/runs", testToken, rr).Body.Close()
	}
	resp, err := http.Get(srv.URL + "/fleet")
	if err != nil {
		t.Fatalf("GET /fleet: %v", err)
	}
	fleet := decode[FleetResponse](t, resp)
	runs := fleet.Nodes[0].RecentRuns
	if len(runs) != recentRunsPerNode {
		t.Fatalf("recent runs = %d, want %d", len(runs), recentRunsPerNode)
	}
	if runs[0].Status != fmt.Sprintf("run-%d", recentRunsPerNode+4) {
		t.Errorf("newest first: got %s", runs[0].Status)
	}
}
