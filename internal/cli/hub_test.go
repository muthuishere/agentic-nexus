package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/hub"
)

// Obvious fakes: no real credential ever appears in code or tests.
const (
	fakeEnrollSecret = "YOUR_SECRET_HERE-enroll"
	fakeNodeToken    = "YOUR_SECRET_HERE-node-token"
	enrollSecretEnv  = "NEXUS_TEST_ENROLL_SECRET"
)

// fakeHub speaks the real enrollment protocol (POST /enroll, GET /fleet,
// GET /fleet/nodes/{node}) so the CLI is exercised against the wire shapes in
// internal/hub without depending on that package's unexported test rig.
type fakeHub struct {
	srv *httptest.Server

	mu        sync.Mutex
	node      string
	agents    []hub.Agent
	enrolls   int
	failWith  int    // when non-zero, /enroll answers this status
	failWhy   string // error body for failWith
	emptyList bool   // /fleet answers with zero nodes
}

func newFakeHub(t *testing.T) *fakeHub {
	t.Helper()
	f := &fakeHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /enroll", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failWith != 0 {
			writeFakeErr(w, f.failWith, f.failWhy)
			return
		}
		cred := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if cred != fakeEnrollSecret && cred != fakeNodeToken {
			writeFakeErr(w, http.StatusUnauthorized, "invalid enrollment credential")
			return
		}
		var req hub.EnrollRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeFakeErr(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.Node == "" {
			writeFakeErr(w, http.StatusBadRequest, "node is required")
			return
		}
		f.enrolls++
		f.node, f.agents = req.Node, req.Agents
		resp := hub.EnrollResponse{
			NodeID: 1, Node: req.Node, Tenant: "tenant-a", Agents: len(req.Agents),
		}
		if cred == fakeEnrollSecret {
			resp.NodeToken = fakeNodeToken
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("GET /fleet", func(w http.ResponseWriter, r *http.Request) {
		if !f.authed(w, r) {
			return
		}
		out := hub.FleetResponse{
			GeneratedAt: "2026-07-25T10:00:00Z", LivenessWindowS: 90, Nodes: []hub.FleetNode{},
		}
		if !f.emptyList {
			out.Nodes = append(out.Nodes, f.fleetNode())
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /fleet/nodes/{node}", func(w http.ResponseWriter, r *http.Request) {
		if !f.authed(w, r) {
			return
		}
		f.mu.Lock()
		known := f.node
		f.mu.Unlock()
		if r.PathValue("node") != known || f.emptyList {
			writeFakeErr(w, http.StatusNotFound, "not found")
			return
		}
		_ = json.NewEncoder(w).Encode(f.fleetNode())
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeHub) authed(w http.ResponseWriter, r *http.Request) bool {
	if strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") != fakeNodeToken {
		writeFakeErr(w, http.StatusUnauthorized, "missing or invalid token")
		return false
	}
	return true
}

func (f *fakeHub) fleetNode() hub.FleetNode {
	f.mu.Lock()
	defer f.mu.Unlock()
	return hub.FleetNode{
		ID: 1, Name: f.node,
		EnrolledAt: "2026-07-25T09:00:00Z", LastSeen: "2026-07-25T09:59:30Z", Live: true,
		Agents: f.agents,
		RecentRuns: []hub.FleetRun{{
			Agent: "example", Status: "succeeded",
			Started: "2026-07-25T09:59:00Z", Ended: "2026-07-25T09:59:10Z",
			ReportedAt: "2026-07-25T09:59:11Z",
		}},
	}
}

func (f *fakeHub) roster() []hub.Agent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]hub.Agent, len(f.agents))
	copy(out, f.agents)
	return out
}

func writeFakeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// ---- config: hub keys follow the existing precedence ----

func TestHubConfigPrecedence(t *testing.T) {
	t.Run("defaults leave the hub unconfigured", func(t *testing.T) {
		cfg, err := Resolve(t.TempDir(), Overrides{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Hub.URL != "" {
			t.Fatalf("a fresh project must have no hub: %q", cfg.Hub.URL)
		}
		if cfg.Hub.SecretEnv != Defaults().Hub.SecretEnv || cfg.Hub.SecretEnv == "" {
			t.Fatalf("secret env name default lost: %q", cfg.Hub.SecretEnv)
		}
		if cfg.HubTokenPath() != filepath.Join(cfg.Dir, ".nexus", "hub.json") {
			t.Fatalf("token path: %s", cfg.HubTokenPath())
		}
		if cfg.NodeName() == "" {
			t.Fatal("node name must fall back to something")
		}
	})

	dir := t.TempDir()
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("file beats defaults", func(t *testing.T) {
		write("hub:\n  url: https://file.example\n  node: file-node\n  enroll_secret_env: FILE_SECRET_ENV\n  token_file: creds/hub.json\n")
		cfg, err := Resolve(dir, Overrides{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Hub.URL != "https://file.example" || cfg.NodeName() != "file-node" ||
			cfg.Hub.SecretEnv != "FILE_SECRET_ENV" ||
			cfg.HubTokenPath() != filepath.Join(dir, "creds", "hub.json") {
			t.Fatalf("file ignored: %+v", cfg.Hub)
		}
	})

	t.Run("env beats file", func(t *testing.T) {
		write("hub:\n  url: https://file.example\n  node: file-node\n")
		t.Setenv("NEXUS_HUB_URL", "https://env.example")
		t.Setenv("NEXUS_HUB_NODE", "env-node")
		t.Setenv("NEXUS_HUB_SECRET_ENV", "ENV_SECRET_ENV")
		t.Setenv("NEXUS_HUB_TOKEN_FILE", "env/hub.json")
		cfg, err := Resolve(dir, Overrides{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Hub.URL != "https://env.example" || cfg.NodeName() != "env-node" ||
			cfg.Hub.SecretEnv != "ENV_SECRET_ENV" || cfg.Hub.TokenFile != "env/hub.json" {
			t.Fatalf("env ignored: %+v", cfg.Hub)
		}
	})

	t.Run("flag beats env and file", func(t *testing.T) {
		write("hub:\n  url: https://file.example\n")
		t.Setenv("NEXUS_HUB_URL", "https://env.example")
		cfg, err := Resolve(dir, Overrides{
			HubURL: "https://flag.example", HubNode: "flag-node",
			HubSecretEnv: "FLAG_SECRET_ENV", HubTokenFile: "flag/hub.json",
		})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Hub.URL != "https://flag.example" || cfg.NodeName() != "flag-node" ||
			cfg.Hub.SecretEnv != "FLAG_SECRET_ENV" || cfg.Hub.TokenFile != "flag/hub.json" {
			t.Fatalf("flag ignored: %+v", cfg.Hub)
		}
	})
}

// ---- 8.2 join ----

// joinArgs is the standard join invocation for the tests.
func joinArgs(url string, extra ...string) []string {
	return append([]string{"join", url, "--node", "laptop-a", "--secret-env", enrollSecretEnv}, extra...)
}

func TestJoinEnrollsPersistsTokenAndReportsIt(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	f := newFakeHub(t)
	a, out, errBuf := newApp(t)
	scaffold(t, a, llm)
	t.Setenv(enrollSecretEnv, fakeEnrollSecret)

	if code := a.Main(context.Background(), joinArgs(f.srv.URL)); code != 0 {
		t.Fatalf("join exit %d: %s", code, errBuf.String())
	}

	// The roster came from the discovered agents.
	roster := f.roster()
	if len(roster) != 1 || roster[0].Name != "example" || roster[0].Kind != hub.KindNode {
		t.Fatalf("roster not built from discovery: %+v", roster)
	}

	// The credential file is owner-only and holds the per-node token, not the
	// enrollment secret.
	path := filepath.Join(a.Dir, ".nexus", "hub.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("node config not persisted: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("node config mode = %v, want 0600", perm)
	}
	nc, err := hub.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if nc.Token != fakeNodeToken || nc.HubURL != f.srv.URL || nc.Node != "laptop-a" || nc.Tenant != "tenant-a" {
		t.Fatalf("persisted config: hub=%s node=%s tenant=%s token_stored=%v",
			nc.HubURL, nc.Node, nc.Tenant, nc.Token != "")
	}

	// Human-readable report, with no secret VALUE anywhere in it.
	report := out.String() + errBuf.String()
	if !strings.Contains(report, "laptop-a") || !strings.Contains(report, f.srv.URL) ||
		!strings.Contains(report, "example") {
		t.Fatalf("join did not report what happened: %q", report)
	}
	for _, secret := range []string{fakeNodeToken, fakeEnrollSecret} {
		if strings.Contains(report, secret) {
			t.Fatal("join echoed a credential value")
		}
	}
	if !strings.Contains(report, enrollSecretEnv) && !strings.Contains(report, "hub.json") {
		t.Fatalf("join should say where the credential went: %q", report)
	}
}

func TestJoinIsIdempotentAndReusesTheStoredToken(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	f := newFakeHub(t)
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	t.Setenv(enrollSecretEnv, fakeEnrollSecret)

	if code := a.Main(context.Background(), joinArgs(f.srv.URL)); code != 0 {
		t.Fatalf("first join exit: %s", errBuf.String())
	}
	// Second join with the secret UNSET: the stored per-node token is enough.
	os.Unsetenv(enrollSecretEnv)
	if code := a.Main(context.Background(), joinArgs(f.srv.URL)); code != 0 {
		t.Fatalf("re-join must work from the stored token: %s", errBuf.String())
	}
	if f.enrolls != 2 {
		t.Fatalf("hub saw %d enrollments, want 2", f.enrolls)
	}
	nc, err := hub.LoadConfig(filepath.Join(a.Dir, ".nexus", "hub.json"))
	if err != nil || nc.Token != fakeNodeToken {
		t.Fatalf("re-join rotated or lost the token: %v", err)
	}
}

func TestJoinUsesTheConfiguredHubURL(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	f := newFakeHub(t)
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	appendConfig(t, a.Dir, "hub:\n  url: "+f.srv.URL+"\n  node: laptop-a\n  enroll_secret_env: "+enrollSecretEnv+"\n")
	t.Setenv(enrollSecretEnv, fakeEnrollSecret)

	if code := a.Main(context.Background(), []string{"join"}); code != 0 {
		t.Fatalf("join with a configured hub exit: %s", errBuf.String())
	}
	if f.node != "laptop-a" {
		t.Fatalf("node name from config ignored: %q", f.node)
	}
}

func TestJoinFailurePersistsNothing(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	cases := []struct {
		name    string
		prepare func(t *testing.T, f *fakeHub)
		args    func(f *fakeHub) []string
		want    string
	}{
		{
			name:    "hub rejects the credential",
			prepare: func(t *testing.T, f *fakeHub) { t.Setenv(enrollSecretEnv, "YOUR_SECRET_HERE-wrong") },
			args:    func(f *fakeHub) []string { return joinArgs(f.srv.URL) },
			want:    "401",
		},
		{
			name: "hub refuses enrollment",
			prepare: func(t *testing.T, f *fakeHub) {
				t.Setenv(enrollSecretEnv, fakeEnrollSecret)
				f.failWith, f.failWhy = http.StatusForbidden, "node not allowed on this hub"
			},
			args: func(f *fakeHub) []string { return joinArgs(f.srv.URL) },
			want: "node not allowed",
		},
		{
			name:    "enrollment secret variable is unset",
			prepare: func(t *testing.T, f *fakeHub) { os.Unsetenv(enrollSecretEnv) },
			args:    func(f *fakeHub) []string { return joinArgs(f.srv.URL) },
			want:    enrollSecretEnv,
		},
		{
			name:    "no hub url anywhere",
			prepare: func(t *testing.T, f *fakeHub) { t.Setenv(enrollSecretEnv, fakeEnrollSecret) },
			args:    func(f *fakeHub) []string { return []string{"join"} },
			want:    "hub",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub(t)
			a, out, errBuf := newApp(t)
			scaffold(t, a, llm)
			tc.prepare(t, f)

			if code := a.Main(context.Background(), tc.args(f)); code == 0 {
				t.Fatalf("a rejected enrollment must exit non-zero; stdout=%q", out.String())
			}
			if !strings.Contains(errBuf.String(), tc.want) {
				t.Fatalf("stderr should explain %q: %q", tc.want, errBuf.String())
			}
			if _, err := os.Stat(filepath.Join(a.Dir, ".nexus", "hub.json")); !os.IsNotExist(err) {
				t.Fatalf("a failed join must persist nothing (stat err = %v)", err)
			}
		})
	}
}

// ---- 8.3 fleet ----

func joinThen(t *testing.T, args ...string) (*App, *fakeHub, *strings.Builder, *strings.Builder) {
	t.Helper()
	llm := fakeLLMServer(t, "hi")
	f := newFakeHub(t)
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	t.Setenv(enrollSecretEnv, fakeEnrollSecret)
	if code := a.Main(context.Background(), joinArgs(f.srv.URL)); code != 0 {
		t.Fatalf("join failed: %s", errBuf.String())
	}
	out, errs := &strings.Builder{}, &strings.Builder{}
	// A second App: `fleet` must work from the persisted credential alone.
	return &App{Dir: a.Dir, Stdout: out, Stderr: errs, Version: "test"}, f, out, errs
}

func TestFleetListsNodesAgentsAndRuns(t *testing.T) {
	b, f, out, errs := joinThen(t)
	if code := b.Main(context.Background(), []string{"fleet"}); code != 0 {
		t.Fatalf("fleet exit: %s", errs.String())
	}
	for _, want := range []string{"laptop-a", "live", "example", "succeeded", f.srv.URL} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("fleet listing missing %q: %q", want, out.String())
		}
	}
	if strings.Contains(out.String()+errs.String(), fakeNodeToken) {
		t.Fatal("fleet echoed the node token")
	}
}

func TestFleetJSONIsMachineReadable(t *testing.T) {
	b, _, out, errs := joinThen(t)
	if code := b.Main(context.Background(), []string{"fleet", "--json"}); code != 0 {
		t.Fatalf("fleet --json exit: %s", errs.String())
	}
	var got hub.FleetResponse
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatalf("stdout is not the fleet JSON: %q", out.String())
	}
	if len(got.Nodes) != 1 || got.Nodes[0].Name != "laptop-a" || !got.Nodes[0].Live ||
		len(got.Nodes[0].Agents) != 1 || len(got.Nodes[0].RecentRuns) != 1 {
		t.Fatalf("fleet JSON incomplete: %+v", got.Nodes)
	}
}

func TestFleetNamedNode(t *testing.T) {
	b, _, out, errs := joinThen(t)
	if code := b.Main(context.Background(), []string{"fleet", "laptop-a"}); code != 0 {
		t.Fatalf("fleet <node> exit: %s", errs.String())
	}
	if !strings.Contains(out.String(), "laptop-a") {
		t.Fatalf("stdout: %q", out.String())
	}
	out.Reset()
	if code := b.Main(context.Background(), []string{"fleet", "ghost"}); code == 0 {
		t.Fatal("an unknown node must exit non-zero")
	}
	if !strings.Contains(errs.String(), "ghost") {
		t.Fatalf("stderr should name the node: %q", errs.String())
	}
}

func TestFleetNotJoinedIsClearAndNonZero(t *testing.T) {
	llm := fakeLLMServer(t, "hi")
	a, out, errBuf := newApp(t)
	scaffold(t, a, llm)
	if code := a.Main(context.Background(), []string{"fleet"}); code == 0 {
		t.Fatalf("fleet before join must exit non-zero; stdout=%q", out.String())
	}
	if !strings.Contains(errBuf.String(), "join") {
		t.Fatalf("stderr should point at the join verb: %q", errBuf.String())
	}
}

func TestFleetUnreachableHubIsNeverAnEmptyListing(t *testing.T) {
	b, f, out, errs := joinThen(t)
	f.srv.Close() // the hub goes away after enrollment

	if code := b.Main(context.Background(), []string{"fleet"}); code == 0 {
		t.Fatalf("an unreachable hub must exit non-zero; stdout=%q", out.String())
	}
	if !strings.Contains(strings.ToLower(errs.String()), "reach") {
		t.Fatalf("stderr should say the hub is unreachable: %q", errs.String())
	}
	if strings.Contains(out.String(), "no nodes") {
		t.Fatal("an unreachable hub must not render as an empty fleet")
	}

	// Same for --json: no empty document that a script would read as "no nodes".
	out.Reset()
	if code := b.Main(context.Background(), []string{"fleet", "--json"}); code == 0 {
		t.Fatal("fleet --json against a dead hub must exit non-zero")
	}
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("no JSON must be printed when the hub is unreachable: %q", out.String())
	}
}

func TestFleetEmptyFleetSaysSoAndSucceeds(t *testing.T) {
	b, f, out, errs := joinThen(t)
	f.emptyList = true
	if code := b.Main(context.Background(), []string{"fleet"}); code != 0 {
		t.Fatalf("an empty-but-reachable hub is not a failure: %s", errs.String())
	}
	if !strings.Contains(out.String(), "no nodes") {
		t.Fatalf("an empty fleet must say so explicitly: %q", out.String())
	}
}

func TestFleetRejectedCredentialPointsAtJoin(t *testing.T) {
	b, _, _, errs := joinThen(t)
	// Corrupt the stored token: the hub will reject it.
	path := filepath.Join(b.Dir, ".nexus", "hub.json")
	nc, err := hub.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	nc.Token = "YOUR_SECRET_HERE-stale"
	if err := hub.SaveConfig(path, nc); err != nil {
		t.Fatal(err)
	}
	if code := b.Main(context.Background(), []string{"fleet"}); code == 0 {
		t.Fatal("a rejected credential must exit non-zero")
	}
	if !strings.Contains(errs.String(), "join") {
		t.Fatalf("stderr should suggest re-joining: %q", errs.String())
	}
}
