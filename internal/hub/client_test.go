package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// ---- 4.5 node side: join ----

func TestJoinPersistsHubURLAndPerNodeToken(t *testing.T) {
	th := newTestHub(t)
	path := filepath.Join(t.TempDir(), "hub.json")

	cfg, err := Join(context.Background(), JoinRequest{
		HubURL:     th.srv.URL,
		Node:       "laptop-a",
		Secret:     fakeSecretA,
		Agents:     []Agent{{Name: "researcher", Kind: KindNode}},
		ConfigPath: path,
	})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if cfg.HubURL != th.srv.URL || cfg.Node != "laptop-a" || cfg.Tenant != "tenant-a" {
		t.Fatalf("unexpected config %+v", NodeConfig{HubURL: cfg.HubURL, Node: cfg.Node, Tenant: cfg.Tenant})
	}
	if cfg.Token == "" {
		t.Fatal("join must capture the minted per-node token")
	}

	// Persisted, owner-only, and it is the node token — not the enrollment secret.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config mode = %v, want 0600", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var onDisk NodeConfig
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if onDisk.Token != cfg.Token || onDisk.HubURL != th.srv.URL {
		t.Fatalf("config not persisted faithfully: %+v", onDisk)
	}
	if onDisk.Token == fakeSecretA {
		t.Fatal("the enrollment secret must never be persisted as the runtime credential")
	}

	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded != cfg {
		t.Fatalf("LoadConfig round-trip mismatch")
	}

	// The persisted token authenticates node calls.
	if code, body := th.post(t, "/heartbeat", loaded.Token, HeartbeatRequest{Node: "laptop-a"}); code != http.StatusOK {
		t.Fatalf("heartbeat with joined token: %d (%s)", code, body)
	}
}

func TestJoinReusesStoredTokenAndReplacesRoster(t *testing.T) {
	th := newTestHub(t)
	path := filepath.Join(t.TempDir(), "hub.json")
	req := JoinRequest{
		HubURL:     th.srv.URL,
		Node:       "laptop-a",
		Secret:     fakeSecretA,
		Agents:     []Agent{{Name: "researcher", Kind: KindNode}, {Name: "release-notes", Kind: KindSkill}},
		ConfigPath: path,
	}
	first, err := Join(context.Background(), req)
	if err != nil {
		t.Fatalf("first join: %v", err)
	}

	// Re-join after a folder was removed: no secret needed, token unchanged.
	req.Secret = ""
	req.Agents = []Agent{{Name: "researcher", Kind: KindNode}}
	second, err := Join(context.Background(), req)
	if err != nil {
		t.Fatalf("re-join: %v", err)
	}
	if second.Token != first.Token {
		t.Fatal("re-join with a stored token must not rotate it")
	}
	f := th.fleet(t, fakeReadA)
	if len(f.Nodes[0].Agents) != 1 {
		t.Fatalf("roster not replaced by re-join: %+v", f.Nodes[0].Agents)
	}
}

func TestJoinValidation(t *testing.T) {
	cases := []struct {
		name string
		req  JoinRequest
	}{
		{"no hub url", JoinRequest{Node: "laptop-a", Secret: fakeSecretA}},
		{"no node", JoinRequest{HubURL: "http://127.0.0.1:1", Secret: fakeSecretA}},
		{"no credential", JoinRequest{HubURL: "http://127.0.0.1:1", Node: "laptop-a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Join(context.Background(), tc.req); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestJoinRejectedSecretIsTerminal(t *testing.T) {
	th := newTestHub(t)
	_, err := Join(context.Background(), JoinRequest{HubURL: th.srv.URL, Node: "laptop-a", Secret: "wrong-secret-FAKE"})
	if err == nil {
		t.Fatal("want an error")
	}
	if errors.Is(err, ErrHubUnavailable) {
		t.Fatal("a rejected credential is terminal, not a transient hub outage")
	}
}

// ---- 4.5 node side: the report loop degrades gracefully ----

// flappingHub proxies to a real hub but can be switched off to simulate an
// outage without moving the URL.
type flappingHub struct {
	target http.Handler
	down   atomic.Bool
	hits   atomic.Int64
}

func (f *flappingHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	if f.down.Load() {
		http.Error(w, "hub down", http.StatusBadGateway)
		return
	}
	f.target.ServeHTTP(w, r)
}

func TestReporterToleratesDeadHub(t *testing.T) {
	th := newTestHub(t)
	flap := &flappingHub{target: th.hub.Handler()}
	proxy := httptest.NewServer(flap)
	t.Cleanup(proxy.Close)

	cfg, err := Join(context.Background(), JoinRequest{HubURL: proxy.URL, Node: "laptop-a", Secret: fakeSecretA,
		Agents: []Agent{{Name: "researcher", Kind: KindNode}}})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	rep := NewReporter(cfg)

	// Hub goes away mid-run. The local run still completes; reporting fails
	// loudly but non-fatally and the receipt is queued.
	flap.down.Store(true)
	err = rep.Report(context.Background(), RunReport{Agent: "researcher", Status: "succeeded", Started: epoch})
	if err == nil {
		t.Fatal("a dead hub must surface an error")
	}
	if !errors.Is(err, ErrHubUnavailable) {
		t.Fatalf("want ErrHubUnavailable, got %v", err)
	}
	if got := rep.Backlog(); got != 1 {
		t.Fatalf("backlog = %d, want 1", got)
	}
	if err := rep.Heartbeat(context.Background()); !errors.Is(err, ErrHubUnavailable) {
		t.Fatalf("heartbeat against a dead hub: want ErrHubUnavailable, got %v", err)
	}
	// Second run while still down: also queued, nothing lost, nothing panics.
	_ = rep.Report(context.Background(), RunReport{Agent: "researcher", Status: "failed", Started: epoch.Add(time.Minute)})
	if got := rep.Backlog(); got != 2 {
		t.Fatalf("backlog = %d, want 2", got)
	}
	if len(th.fleet(t, fakeReadA).Nodes[0].RecentRuns) != 0 {
		t.Fatal("nothing should have reached the hub while it was down")
	}

	// Hub returns: the backlog drains, oldest first.
	flap.down.Store(false)
	if err := rep.Flush(context.Background()); err != nil {
		t.Fatalf("Flush after recovery: %v", err)
	}
	if got := rep.Backlog(); got != 0 {
		t.Fatalf("backlog = %d after flush, want 0", got)
	}
	runs := th.fleet(t, fakeReadA).Nodes[0].RecentRuns
	if len(runs) != 2 {
		t.Fatalf("hub has %d runs, want 2", len(runs))
	}
	if err := rep.Heartbeat(context.Background()); err != nil {
		t.Fatalf("heartbeat after recovery: %v", err)
	}
}

func TestReporterUnreachableHostIsUnavailableNotFatal(t *testing.T) {
	// Port 1 on loopback: connection refused, i.e. a transport-level outage.
	rep := NewReporter(NodeConfig{HubURL: "http://127.0.0.1:1", Node: "laptop-a", Token: "nxn_fake-token-FAKE"})
	err := rep.Report(context.Background(), RunReport{Agent: "researcher", Status: "succeeded", Started: epoch})
	if !errors.Is(err, ErrHubUnavailable) {
		t.Fatalf("want ErrHubUnavailable, got %v", err)
	}
	if rep.Backlog() != 1 {
		t.Fatalf("backlog = %d, want 1", rep.Backlog())
	}
}

func TestReporterDropsTerminallyRejectedReceipts(t *testing.T) {
	th := newTestHub(t)
	// A token the hub does not know: 401 is terminal, retrying forever is
	// pointless, so the receipt is dropped rather than queued for ever.
	rep := NewReporter(NodeConfig{HubURL: th.srv.URL, Node: "laptop-a", Token: "nxn_not-enrolled-FAKE"})
	err := rep.Report(context.Background(), RunReport{Agent: "researcher", Status: "succeeded", Started: epoch})
	if err == nil {
		t.Fatal("want an error")
	}
	if errors.Is(err, ErrHubUnavailable) {
		t.Fatalf("401 must not be classified as a transient outage: %v", err)
	}
	if rep.Backlog() != 0 {
		t.Fatalf("backlog = %d, want 0 (terminal rejection is dropped)", rep.Backlog())
	}
}

func TestReporterBacklogIsBounded(t *testing.T) {
	rep := NewReporter(NodeConfig{HubURL: "http://127.0.0.1:1", Node: "laptop-a", Token: "nxn_fake-token-FAKE"},
		WithBacklogLimit(3))
	for i := 0; i < 10; i++ {
		_ = rep.Report(context.Background(), RunReport{Agent: "researcher", Status: "succeeded", Started: epoch.Add(time.Duration(i) * time.Minute)})
	}
	if got := rep.Backlog(); got != 3 {
		t.Fatalf("backlog = %d, want 3 (bounded, oldest dropped)", got)
	}
	// The newest receipts are the ones kept.
	pending := rep.Pending()
	if !pending[len(pending)-1].Started.Equal(epoch.Add(9 * time.Minute)) {
		t.Fatalf("newest receipt was dropped: %+v", pending)
	}
}

func TestReporterLoopStopsWithContext(t *testing.T) {
	th := newTestHub(t)
	cfg, err := Join(context.Background(), JoinRequest{HubURL: th.srv.URL, Node: "laptop-a", Secret: fakeSecretA})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	var beats atomic.Int64
	rep := NewReporter(cfg, WithReportHook(func(error) { beats.Add(1) }))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		rep.Loop(ctx, time.Millisecond)
		close(done)
	}()
	deadline := time.After(2 * time.Second)
	for beats.Load() < 2 {
		select {
		case <-deadline:
			t.Fatal("report loop never ticked")
		default:
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("report loop did not stop on context cancellation")
	}
}
