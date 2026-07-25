package hub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
)

// Obvious fakes — never a real credential in a test.
const (
	fakeSecretA = "enroll-secret-tenant-a-FAKE"
	fakeSecretB = "enroll-secret-tenant-b-FAKE"
	fakeReadA   = "api-token-tenant-a-FAKE"
	fakeReadB   = "api-token-tenant-b-FAKE"
)

var epoch = time.Date(2026, 7, 25, 10, 0, 0, 0, time.UTC)

type testHub struct {
	hub    *Hub
	srv    *httptest.Server
	clock  *fakeClock
	tokens *authz.Store
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestHub(t *testing.T, opts ...Option) *testHub {
	t.Helper()
	clock := &fakeClock{t: epoch}
	secrets := NewSecrets()
	secrets.Add("tenant-a", fakeSecretA)
	secrets.Add("tenant-b", fakeSecretB)
	tokens := authz.NewStore()
	tokens.Put(authz.Token{Token: fakeReadA, Tenant: "tenant-a", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})
	tokens.Put(authz.Token{Token: fakeReadB, Tenant: "tenant-b", Scopes: []authz.Scope{authz.ScopeRead}, Agents: []string{"*"}})

	opts = append([]Option{WithClock(clock.now)}, opts...)
	h, err := New(NewMemoryRegistry(), secrets, tokens, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	return &testHub{hub: h, srv: srv, clock: clock, tokens: tokens}
}

func (th *testHub) post(t *testing.T, path, bearer string, body any) (int, []byte) {
	t.Helper()
	buf, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, th.srv.URL+path, bytes.NewReader(buf))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return th.do(t, req)
}

func (th *testHub) get(t *testing.T, path, bearer string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, th.srv.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return th.do(t, req)
}

func (th *testHub) do(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()
	resp, err := th.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	if _, err := out.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, out.Bytes()
}

// enroll is the happy-path helper: returns the decoded response.
func (th *testHub) enroll(t *testing.T, bearer string, req EnrollRequest) EnrollResponse {
	t.Helper()
	code, body := th.post(t, "/enroll", bearer, req)
	if code != http.StatusOK {
		t.Fatalf("enroll: status %d body %s", code, body)
	}
	var out EnrollResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode enroll response: %v (%s)", err, body)
	}
	return out
}

func (th *testHub) fleet(t *testing.T, bearer string) FleetResponse {
	t.Helper()
	code, body := th.get(t, "/fleet", bearer)
	if code != http.StatusOK {
		t.Fatalf("fleet: status %d body %s", code, body)
	}
	var out FleetResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode fleet: %v (%s)", err, body)
	}
	return out
}

// ---- 4.1 enroll ----

func TestEnrollValidation(t *testing.T) {
	th := newTestHub(t)
	cases := []struct {
		name   string
		bearer string
		body   EnrollRequest
		want   int
	}{
		{"first enroll", fakeSecretA, EnrollRequest{Node: "laptop-a", Agents: []Agent{{Name: "researcher", Kind: KindNode, URL: "http://10.0.0.5:8801/a2a"}}}, http.StatusOK},
		{"secret in body", "", EnrollRequest{Node: "laptop-body", Token: fakeSecretA, Agents: nil}, http.StatusOK},
		{"unknown secret", "not-a-secret-FAKE", EnrollRequest{Node: "laptop-x"}, http.StatusUnauthorized},
		{"no credential", "", EnrollRequest{Node: "laptop-x"}, http.StatusUnauthorized},
		{"missing node", fakeSecretA, EnrollRequest{}, http.StatusBadRequest},
		{"missing agent name", fakeSecretA, EnrollRequest{Node: "laptop-y", Agents: []Agent{{Kind: KindSkill}}}, http.StatusBadRequest},
		{"bad kind", fakeSecretA, EnrollRequest{Node: "laptop-y", Agents: []Agent{{Name: "a", Kind: "sidecar"}}}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := th.post(t, "/enroll", tc.bearer, tc.body)
			if code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", code, tc.want, body)
			}
			if strings.Contains(string(body), fakeSecretA) {
				t.Fatal("response echoed the enrollment secret")
			}
		})
	}
}

func TestEnrollMintsPerNodeTokenAndIsIdempotent(t *testing.T) {
	th := newTestHub(t)
	first := th.enroll(t, fakeSecretA, EnrollRequest{
		Node: "laptop-a",
		Agents: []Agent{
			{Name: "researcher", Kind: KindNode, URL: "http://10.0.0.5:8801/a2a", Labels: map[string]string{"team": "platform"}},
			{Name: "release-notes", Kind: KindSkill},
		},
	})
	if first.NodeToken == "" {
		t.Fatal("first enroll must mint a per-node token")
	}
	if first.Renewed {
		t.Fatal("first enroll must not be marked renewed")
	}
	if first.Agents != 2 || first.Tenant != "tenant-a" {
		t.Fatalf("unexpected response %+v", first)
	}
	if first.NodeToken == fakeSecretA {
		t.Fatal("node token must not be the enrollment secret")
	}

	// Re-enroll with the per-node token: idempotent, same node id, no new token,
	// and the roster is REPLACED (release-notes disappears).
	second := th.enroll(t, first.NodeToken, EnrollRequest{
		Node:   "laptop-a",
		Agents: []Agent{{Name: "researcher", Kind: KindNode, URL: "http://10.0.0.5:8801/a2a"}},
	})
	if second.NodeID != first.NodeID {
		t.Fatalf("node id changed: %d -> %d", first.NodeID, second.NodeID)
	}
	if !second.Renewed {
		t.Fatal("re-enroll must be marked renewed")
	}
	if second.NodeToken != "" {
		t.Fatal("re-enroll with a node token must not mint a new token")
	}

	f := th.fleet(t, fakeReadA)
	if len(f.Nodes) != 1 {
		t.Fatalf("fleet nodes = %d, want 1", len(f.Nodes))
	}
	got := f.Nodes[0].Agents
	if len(got) != 1 || got[0].Name != "researcher" {
		t.Fatalf("roster not replaced: %+v", got)
	}
}

func TestEnrollWithSecretRotatesTokenForKnownNode(t *testing.T) {
	th := newTestHub(t)
	first := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a"})
	again := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a"})
	if again.NodeToken == "" || !again.TokenRotated {
		t.Fatalf("re-enroll with the enrollment secret must rotate the node token, got %+v", again)
	}
	if again.NodeToken == first.NodeToken {
		t.Fatal("rotated token must differ from the old one")
	}
	// The old token no longer authenticates.
	if code, body := th.post(t, "/heartbeat", first.NodeToken, HeartbeatRequest{}); code != http.StatusUnauthorized {
		t.Fatalf("old token status = %d, want 401 (body %s)", code, body)
	}
	if code, _ := th.post(t, "/heartbeat", again.NodeToken, HeartbeatRequest{}); code != http.StatusOK {
		t.Fatalf("rotated token status = %d, want 200", code)
	}
}

func TestEnrollmentSecretIsNotARuntimeCredential(t *testing.T) {
	th := newTestHub(t)
	e := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a", Agents: []Agent{{Name: "researcher", Kind: KindNode}}})

	cases := []struct {
		name   string
		path   string
		body   any
		bearer string
		want   int
	}{
		{"heartbeat with enrollment secret", "/heartbeat", HeartbeatRequest{}, fakeSecretA, http.StatusUnauthorized},
		{"runs with enrollment secret", "/runs", RunReport{Agent: "researcher", Status: "succeeded", Started: epoch}, fakeSecretA, http.StatusUnauthorized},
		{"heartbeat with node token", "/heartbeat", HeartbeatRequest{}, e.NodeToken, http.StatusOK},
		{"runs with node token", "/runs", RunReport{Agent: "researcher", Status: "succeeded", Started: epoch}, e.NodeToken, http.StatusOK},
		{"read token is not a node credential", "/heartbeat", HeartbeatRequest{}, fakeReadA, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := th.post(t, tc.path, tc.bearer, tc.body)
			if code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", code, tc.want, body)
			}
		})
	}
}

// ---- 4.2 heartbeat + read-side liveness ----

func TestHeartbeatAndReadSideLiveness(t *testing.T) {
	th := newTestHub(t, WithLivenessWindow(90*time.Second))
	e := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a", Agents: []Agent{{Name: "researcher", Kind: KindNode}}})
	th.post(t, "/runs", e.NodeToken, RunReport{Agent: "researcher", Status: "succeeded", Started: epoch})

	if f := th.fleet(t, fakeReadA); !f.Nodes[0].Live {
		t.Fatal("freshly enrolled node must be live")
	}

	// Go quiet past the window: offline, history intact, no sweeper involved.
	th.clock.advance(5 * time.Minute)
	f := th.fleet(t, fakeReadA)
	if f.Nodes[0].Live {
		t.Fatal("node past the liveness window must be offline")
	}
	if len(f.Nodes[0].RecentRuns) != 1 {
		t.Fatalf("history lost: %+v", f.Nodes[0].RecentRuns)
	}
	if f.LivenessWindowS != 90 {
		t.Fatalf("liveness_window_seconds = %d, want 90", f.LivenessWindowS)
	}

	// A heartbeat brings it back, at read time.
	code, body := th.post(t, "/heartbeat", e.NodeToken, HeartbeatRequest{Node: "laptop-a"})
	if code != http.StatusOK {
		t.Fatalf("heartbeat status %d (%s)", code, body)
	}
	var hb HeartbeatResponse
	if err := json.Unmarshal(body, &hb); err != nil {
		t.Fatalf("decode heartbeat: %v", err)
	}
	if !hb.OK || hb.LastSeen != th.clock.t.Format(time.RFC3339) {
		t.Fatalf("unexpected heartbeat response %+v", hb)
	}
	if f := th.fleet(t, fakeReadA); !f.Nodes[0].Live {
		t.Fatal("node must be live again after a heartbeat")
	}

	// A heartbeat naming a different node than the token owns must not be an
	// existence oracle.
	if code, _ := th.post(t, "/heartbeat", e.NodeToken, HeartbeatRequest{Node: "someone-elses-laptop"}); code != http.StatusNotFound {
		t.Fatalf("cross-node heartbeat status = %d, want 404", code)
	}
}

// ---- 4.3 run ingest keyed by agent name ----

func TestRunHistorySurvivesRosterReplacement(t *testing.T) {
	th := newTestHub(t)
	e := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a", Agents: []Agent{{Name: "researcher", Kind: KindNode}}})
	ended := epoch.Add(25 * time.Second)
	code, body := th.post(t, "/runs", e.NodeToken, RunReport{
		Agent:    "researcher",
		Workflow: "daily-brief",
		Status:   "succeeded",
		Started:  epoch,
		Ended:    &ended,
		Receipt:  json.RawMessage(`{"tokens":1234,"model":"hub/gpt"}`),
	})
	if code != http.StatusOK {
		t.Fatalf("runs status %d (%s)", code, body)
	}
	var rr RunResponse
	if err := json.Unmarshal(body, &rr); err != nil {
		t.Fatalf("decode run response: %v", err)
	}
	if rr.RunID == 0 {
		t.Fatal("run id must be assigned")
	}

	// Drop the agent from the roster entirely, then re-register it.
	th.enroll(t, e.NodeToken, EnrollRequest{Node: "laptop-a"})
	th.enroll(t, e.NodeToken, EnrollRequest{Node: "laptop-a", Agents: []Agent{{Name: "researcher", Kind: KindNode}}})

	f := th.fleet(t, fakeReadA)
	runs := f.Nodes[0].RecentRuns
	if len(runs) != 1 {
		t.Fatalf("recent_runs = %d, want 1 (history must outlive roster replacement)", len(runs))
	}
	got := runs[0]
	if got.Agent != "researcher" || got.Workflow != "daily-brief" || got.Status != "succeeded" {
		t.Fatalf("unexpected run %+v", got)
	}
	if string(got.Receipt) != `{"tokens":1234,"model":"hub/gpt"}` {
		t.Fatalf("receipt not stored verbatim: %s", got.Receipt)
	}
	if got.Ended != ended.Format(time.RFC3339) {
		t.Fatalf("ended = %q", got.Ended)
	}
}

func TestRunIngestValidation(t *testing.T) {
	th := newTestHub(t)
	e := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a"})
	cases := []struct {
		name string
		body RunReport
		want int
	}{
		{"ok", RunReport{Agent: "researcher", Status: "running", Started: epoch}, http.StatusOK},
		{"missing agent", RunReport{Status: "running", Started: epoch}, http.StatusBadRequest},
		{"missing status", RunReport{Agent: "researcher", Started: epoch}, http.StatusBadRequest},
		{"missing started", RunReport{Agent: "researcher", Status: "running"}, http.StatusBadRequest},
		{"other node", RunReport{Node: "not-mine", Agent: "researcher", Status: "running", Started: epoch}, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code, body := th.post(t, "/runs", e.NodeToken, tc.body); code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", code, tc.want, body)
			}
		})
	}
}

func TestRecentRunsAreCappedNewestFirst(t *testing.T) {
	th := newTestHub(t)
	e := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a"})
	for i := 0; i < recentRunsPerNode+5; i++ {
		th.clock.advance(time.Second)
		code, body := th.post(t, "/runs", e.NodeToken, RunReport{Agent: "researcher", Status: "succeeded", Started: th.clock.t})
		if code != http.StatusOK {
			t.Fatalf("runs status %d (%s)", code, body)
		}
	}
	runs := th.fleet(t, fakeReadA).Nodes[0].RecentRuns
	if len(runs) != recentRunsPerNode {
		t.Fatalf("recent_runs = %d, want %d", len(runs), recentRunsPerNode)
	}
	if runs[0].Started <= runs[1].Started {
		t.Fatalf("recent runs must be newest first: %q then %q", runs[0].Started, runs[1].Started)
	}
}

// ---- 4.4 fleet is tenant-scoped; cross-tenant is 404, never 403 ----

func TestFleetTenantScoping(t *testing.T) {
	th := newTestHub(t)
	th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a", Agents: []Agent{{Name: "researcher", Kind: KindNode}}})
	th.enroll(t, fakeSecretB, EnrollRequest{Node: "laptop-b", Agents: []Agent{{Name: "auditor", Kind: KindA2A, URL: "http://10.0.0.9/a2a"}}})

	fa := th.fleet(t, fakeReadA)
	if len(fa.Nodes) != 1 || fa.Nodes[0].Name != "laptop-a" {
		t.Fatalf("tenant-a fleet leaked: %+v", fa.Nodes)
	}
	fb := th.fleet(t, fakeReadB)
	if len(fb.Nodes) != 1 || fb.Nodes[0].Name != "laptop-b" {
		t.Fatalf("tenant-b fleet leaked: %+v", fb.Nodes)
	}

	cases := []struct {
		name   string
		path   string
		bearer string
		want   int
	}{
		{"own node", "/fleet/nodes/laptop-a", fakeReadA, http.StatusOK},
		{"cross-tenant node is 404 not 403", "/fleet/nodes/laptop-b", fakeReadA, http.StatusNotFound},
		{"nonexistent node is the same 404", "/fleet/nodes/nowhere", fakeReadA, http.StatusNotFound},
		{"unauthenticated", "/fleet", "", http.StatusUnauthorized},
		{"unknown token", "/fleet", "nope-FAKE", http.StatusUnauthorized},
	}
	var missing, cross []byte
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := th.get(t, tc.path, tc.bearer)
			if code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", code, tc.want, body)
			}
			if strings.Contains(string(body), "laptop-b") {
				t.Fatalf("cross-tenant response revealed the node name: %s", body)
			}
			switch tc.name {
			case "cross-tenant node is 404 not 403":
				cross = body
			case "nonexistent node is the same 404":
				missing = body
			}
		})
	}
	if !bytes.Equal(cross, missing) {
		t.Fatalf("404 bodies differ, that is an existence oracle: %q vs %q", cross, missing)
	}
}

func TestNodeNamesAreUniquePerTenantNotGlobally(t *testing.T) {
	th := newTestHub(t)
	a := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-muthu", Agents: []Agent{{Name: "researcher", Kind: KindNode}}})
	b := th.enroll(t, fakeSecretB, EnrollRequest{Node: "laptop-muthu", Agents: []Agent{{Name: "auditor", Kind: KindA2A}}})
	if a.NodeID == b.NodeID {
		t.Fatal("the same node name in two tenants must be two nodes")
	}
	if a.NodeToken == b.NodeToken {
		t.Fatal("per-node tokens must not collide across tenants")
	}
	fa := th.fleet(t, fakeReadA)
	if len(fa.Nodes) != 1 || fa.Nodes[0].Agents[0].Name != "researcher" {
		t.Fatalf("tenant-a saw the wrong node: %+v", fa.Nodes)
	}
	fb := th.fleet(t, fakeReadB)
	if len(fb.Nodes) != 1 || fb.Nodes[0].Agents[0].Name != "auditor" {
		t.Fatalf("tenant-b saw the wrong node: %+v", fb.Nodes)
	}
}

func TestFleetRequiresReadScope(t *testing.T) {
	th := newTestHub(t)
	const writeOnly = "api-token-write-only-FAKE"
	th.tokens.Put(authz.Token{Token: writeOnly, Tenant: "tenant-a", Scopes: []authz.Scope{authz.ScopeWrite}, Agents: []string{"*"}})
	if code, body := th.get(t, "/fleet", writeOnly); code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (%s)", code, body)
	}
}

func TestTokenIssuerHookReceivesMintedNodeToken(t *testing.T) {
	var issued []authz.Token
	th := newTestHub(t, WithTokenIssuer(func(tok authz.Token) { issued = append(issued, tok) }))
	e := th.enroll(t, fakeSecretA, EnrollRequest{Node: "laptop-a"})
	if len(issued) != 1 {
		t.Fatalf("issuer called %d times, want 1", len(issued))
	}
	if issued[0].Token != e.NodeToken || issued[0].Tenant != "tenant-a" {
		t.Fatalf("unexpected issued token record: tenant=%q matches=%v", issued[0].Tenant, issued[0].Token == e.NodeToken)
	}
	if !issued[0].HasScope(authz.ScopeRun) {
		t.Fatal("a node token must carry the run scope")
	}
}
