package storebind

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/hub"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "nexus.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var enrolT0 = time.Date(2026, 7, 25, 9, 0, 0, 0, time.UTC)

// ---- agreement with the reference implementation ----
//
// hub.MemoryRegistry is the reference semantics of hub.Registry. The same script
// of operations is replayed against it and against HubRegistry, and every
// observable result must match — that is what keeps the durable implementation
// from drifting from the one the hub's own tests are written against.

// regState carries the ids each implementation minted, so a step can refer to a
// node by NAME (the real identity) rather than by an id that is only meaningful
// inside one registry.
type regState struct {
	ids map[string]int64
}

func (st *regState) id(name string) int64 { return st.ids[name] }

type regStep struct {
	name string
	// run returns whatever the step observed; ids are normalised away by
	// normalise() before comparison.
	run func(t *testing.T, r hub.Registry, st *regState) any
}

// normalise strips values that are legitimately implementation-specific (the
// surrogate ids) so the comparison is about semantics, not about key allocation.
func normalise(v any) string {
	switch x := v.(type) {
	case hub.Node:
		x.ID = 0
		return fmt.Sprintf("%+v", x)
	case []hub.Node:
		out := make([]hub.Node, len(x))
		copy(out, x)
		for i := range out {
			out[i].ID = 0
		}
		return fmt.Sprintf("%+v", out)
	case []hub.RunRecord:
		out := make([]hub.RunRecord, len(x))
		copy(out, x)
		for i := range out {
			out[i].ID, out[i].NodeID = 0, 0
		}
		return fmt.Sprintf("%+v", out)
	default:
		return fmt.Sprintf("%+v", v)
	}
}

func enrollStep(tenant, name, tokenHash string, seen time.Time) regStep {
	return regStep{
		name: "enroll " + tenant + "/" + name,
		run: func(t *testing.T, r hub.Registry, st *regState) any {
			stored, created, err := r.UpsertNode(hub.Node{
				Tenant: tenant, Name: name, TokenHash: tokenHash,
				EnrolledAt: seen, LastSeen: seen,
			})
			if err != nil {
				t.Fatalf("UpsertNode: %v", err)
			}
			if stored.ID == 0 {
				t.Fatal("UpsertNode must return a usable id")
			}
			st.ids[tenant+"/"+name] = stored.ID
			return []any{normalise(stored), created}
		},
	}
}

func registryScript() []regStep {
	// digest() values stand in for "the sha256 of a per-node token": the hub
	// hashes, this seam only ever handles the digest.
	d1, d2 := digestOf("node-token-1"), digestOf("node-token-2")
	return []regStep{
		enrollStep("acme", "laptop", d1, enrolT0),
		enrollStep("acme", "desktop", "", enrolT0.Add(time.Minute)),
		// Same name, different tenant: a separate node (identity is (tenant, name)).
		enrollStep("globex", "laptop", d2, enrolT0.Add(2*time.Minute)),
		// Re-enrol: idempotent, refreshes LastSeen, keeps EnrolledAt.
		enrollStep("acme", "laptop", "", enrolT0.Add(5*time.Minute)),
		{
			name: "lookup by name",
			run: func(t *testing.T, r hub.Registry, st *regState) any {
				got, ok, err := r.NodeByName("acme", "laptop")
				if err != nil {
					t.Fatal(err)
				}
				miss, missOK, err := r.NodeByName("nobody", "laptop")
				if err != nil {
					t.Fatal(err)
				}
				return []any{normalise(got), ok, normalise(miss), missOK}
			},
		},
		{
			name: "lookup by token digest",
			run: func(t *testing.T, r hub.Registry, st *regState) any {
				var out []any
				for _, h := range []string{digestOf("node-token-1"), digestOf("node-token-2"), digestOf("nope"), ""} {
					got, ok, err := r.NodeByTokenHash(h)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, normalise(got), ok)
				}
				return out
			},
		},
		{
			name: "heartbeat",
			run: func(t *testing.T, r hub.Registry, st *regState) any {
				if err := r.Touch(st.id("acme/laptop"), enrolT0.Add(10*time.Minute)); err != nil {
					t.Fatalf("Touch: %v", err)
				}
				// A heartbeat for a node that is gone is a no-op, not an error.
				if err := r.Touch(st.id("acme/laptop")+9999, enrolT0); err != nil {
					t.Fatalf("Touch(unknown): %v", err)
				}
				got, _, err := r.NodeByName("acme", "laptop")
				if err != nil {
					t.Fatal(err)
				}
				return normalise(got)
			},
		},
		{
			name: "replace roster",
			run: func(t *testing.T, r hub.Registry, st *regState) any {
				id := st.id("acme/laptop")
				if err := r.ReplaceRoster(id, []hub.RosterAgent{
					{Name: "reviewer", Kind: "node", URL: "http://10.0.0.9:8080", Labels: map[string]string{"team": "core"}},
					{Name: "digest", Kind: "skill"},
				}); err != nil {
					t.Fatalf("ReplaceRoster: %v", err)
				}
				first, err := r.Roster(id)
				if err != nil {
					t.Fatal(err)
				}
				// Replace-set: the removed agent disappears.
				if err := r.ReplaceRoster(id, []hub.RosterAgent{{Name: "reviewer", Kind: "node"}}); err != nil {
					t.Fatal(err)
				}
				second, err := r.Roster(id)
				if err != nil {
					t.Fatal(err)
				}
				// An empty roster is legal.
				if err := r.ReplaceRoster(id, nil); err != nil {
					t.Fatal(err)
				}
				third, err := r.Roster(id)
				if err != nil {
					t.Fatal(err)
				}
				empty, err := r.Roster(st.id("acme/desktop"))
				if err != nil {
					t.Fatal(err)
				}
				return []any{first, second, third, empty}
			},
		},
		{
			name: "record runs and read them back",
			run: func(t *testing.T, r hub.Registry, st *regState) any {
				id := st.id("acme/laptop")
				reports := []hub.RunRecord{
					{Tenant: "acme", NodeID: id, Agent: "reviewer", Workflow: "review",
						Status: "succeeded", Started: enrolT0, Ended: enrolT0.Add(4 * time.Second),
						Receipt: json.RawMessage(`{"turns":3}`), ReportedAt: enrolT0.Add(time.Minute)},
					{Tenant: "acme", NodeID: id, Agent: "digest", Status: "failed",
						Started: enrolT0.Add(time.Minute), ReportedAt: enrolT0.Add(2 * time.Minute)},
					// Same reported-at as the previous one: the tie breaks by id.
					{Tenant: "acme", NodeID: id, Agent: "digest", Status: "succeeded",
						Started: enrolT0.Add(90 * time.Second), ReportedAt: enrolT0.Add(2 * time.Minute)},
				}
				var ids []bool // only "was an id minted", which is comparable
				for _, rec := range reports {
					runID, err := r.RecordRun(rec)
					if err != nil {
						t.Fatalf("RecordRun: %v", err)
					}
					ids = append(ids, runID != 0)
				}
				all, err := r.RecentRuns(id, 0)
				if err != nil {
					t.Fatal(err)
				}
				limited, err := r.RecentRuns(id, 2)
				if err != nil {
					t.Fatal(err)
				}
				// A node with no runs reads empty, never an error.
				none, err := r.RecentRuns(st.id("acme/desktop"), 0)
				if err != nil {
					t.Fatal(err)
				}
				return []any{ids, normalise(all), normalise(limited), normalise(none)}
			},
		},
		{
			name: "nodes are tenant scoped and name ordered",
			run: func(t *testing.T, r hub.Registry, st *regState) any {
				acme, err := r.Nodes("acme")
				if err != nil {
					t.Fatal(err)
				}
				globex, err := r.Nodes("globex")
				if err != nil {
					t.Fatal(err)
				}
				none, err := r.Nodes("nobody")
				if err != nil {
					t.Fatal(err)
				}
				return []any{normalise(acme), normalise(globex), normalise(none)}
			},
		},
	}
}

func digestOf(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// TestHubRegistryAgreesWithMemoryRegistry replays one script against the
// reference in-memory registry and against the store binding, and requires the
// same answers at every step.
func TestHubRegistryAgreesWithMemoryRegistry(t *testing.T) {
	mem := hub.NewMemoryRegistry()
	durable := &HubRegistry{Store: openStore(t)}
	memState := &regState{ids: map[string]int64{}}
	durState := &regState{ids: map[string]int64{}}

	for _, step := range registryScript() {
		t.Run(step.name, func(t *testing.T) {
			want := normalise(step.run(t, mem, memState))
			got := normalise(step.run(t, durable, durState))
			if got != want {
				t.Fatalf("store binding disagrees with hub.MemoryRegistry\n memory: %s\n  store: %s", want, got)
			}
		})
	}
}

// TestHubRegistrySurvivesRestart is the point of the binding: the fleet outlives
// the process, which the in-memory reference cannot do.
func TestHubRegistrySurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	dsn := filepath.Join(dir, "nexus.db")
	first, err := store.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	reg := &HubRegistry{Store: first}
	node, created, err := reg.UpsertNode(hub.Node{Tenant: "acme", Name: "laptop",
		TokenHash: digestOf("node-token-1"), EnrolledAt: enrolT0, LastSeen: enrolT0})
	if err != nil || !created {
		t.Fatalf("enroll: %v created=%v", err, created)
	}
	if err := reg.ReplaceRoster(node.ID, []hub.RosterAgent{{Name: "reviewer", Kind: "node"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.RecordRun(hub.RunRecord{Tenant: "acme", NodeID: node.ID, Agent: "reviewer",
		Status: "succeeded", Started: enrolT0, ReportedAt: enrolT0}); err != nil {
		t.Fatal(err)
	}
	first.Close()

	second, err := store.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	reopened := &HubRegistry{Store: second}
	got, ok, err := reopened.NodeByTokenHash(digestOf("node-token-1"))
	if err != nil || !ok {
		t.Fatalf("token lookup after restart: ok=%v err=%v", ok, err)
	}
	if got.ID != node.ID || got.Name != "laptop" || !got.EnrolledAt.Equal(enrolT0) {
		t.Fatalf("node after restart: %+v", got)
	}
	roster, err := reopened.Roster(got.ID)
	if err != nil || len(roster) != 1 || roster[0].Name != "reviewer" {
		t.Fatalf("roster after restart: %+v err=%v", roster, err)
	}
	runs, err := reopened.RecentRuns(got.ID, 0)
	if err != nil || len(runs) != 1 || runs[0].Agent != "reviewer" {
		t.Fatalf("runs after restart: %+v err=%v", runs, err)
	}
}

// TestHubRegistryStoresOnlyTheDigest is the security assertion of this binding: a
// node token's VALUE never reaches the database, on any path.
func TestHubRegistryStoresOnlyTheDigest(t *testing.T) {
	s := openStore(t)
	reg := &HubRegistry{Store: s}
	// A recognisable non-secret stand-in for a minted token.
	const token = "node-token-placeholder-not-a-real-credential"
	node, _, err := reg.UpsertNode(hub.Node{Tenant: "acme", Name: "laptop",
		TokenHash: digestOf(token), EnrolledAt: enrolT0, LastSeen: enrolT0})
	if err != nil {
		t.Fatal(err)
	}
	if node.TokenHash == token {
		t.Fatal("the registry must round-trip a digest, never a token value")
	}
	if node.TokenHash != digestOf(token) {
		t.Fatalf("digest = %q", node.TokenHash)
	}
	// The stored row, as the store itself reads it, carries the digest only.
	stored, ok, err := s.GetNode("acme", node.ID)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if stored.TokenHash != digestOf(token) {
		t.Fatalf("stored digest = %q", stored.TokenHash)
	}
	// And presenting the token value itself authenticates nothing.
	if _, ok, err := reg.NodeByTokenHash(token); err != nil || ok {
		t.Fatalf("a token VALUE must never match a stored digest: ok=%v err=%v", ok, err)
	}
}
