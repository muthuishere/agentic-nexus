package storebind

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/gateway"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

var gwT0 = time.Date(2026, 7, 25, 11, 0, 0, 0, time.UTC)

// callerToken is a stand-in for a caller's platform token VALUE — the thing the
// gateway authenticates with and this package must never persist. It is an
// obvious placeholder, not a credential.
const callerToken = "PLATFORM-TOKEN-PLACEHOLDER-1"

// ---- audit ----

// TestGatewayAuditWritesOneCredentialFreeRowPerCall covers the mapping and the
// security contract in one pass: every call becomes exactly one row, and the
// caller's token appears only as its digest.
func TestGatewayAuditWritesOneCredentialFreeRowPerCall(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	audit := &GatewayAudit{Store: s}

	rows := []gateway.AuditRow{
		{At: gwT0, Tenant: "acme", Token: callerToken, Agent: "reviewer", Node: "n1",
			Dialect: "openai", Path: "/chat/completions", RequestedModel: "gpt-x", Model: "gpt-x",
			Status: 200, Outcome: gateway.OutcomeOK, PromptTokens: 1000, CompletionTokens: 200,
			TotalTokens: 1200, CostUSD: 0.5, DurationMS: 512,
			Attempts: []gateway.Attempt{{Model: "gpt-x", Status: 200, DurationMS: 512}}},
		{At: gwT0.Add(time.Second), Tenant: "acme", Token: callerToken, Agent: "reviewer",
			Dialect: "openai", Path: "/chat/completions", RequestedModel: "forbidden",
			Status: 403, Outcome: gateway.OutcomeDenied, Reason: gateway.ReasonModelNotAllowed},
		{At: gwT0.Add(2 * time.Second), Tenant: "acme", Token: callerToken, Agent: "digest",
			Dialect: "anthropic", Path: "/messages", RequestedModel: "claude-x", Model: "claude-x",
			Status: 200, Outcome: gateway.OutcomeCacheHit, CacheHit: true, CacheKey: "sha256:deadbeef",
			PromptTokens: 40, CompletionTokens: 8, TotalTokens: 48},
		{At: gwT0.Add(3 * time.Second), Tenant: "acme", Token: callerToken, Agent: "digest",
			Dialect: "openai", Path: "/chat/completions", RequestedModel: "gpt-x", Status: 429,
			Outcome: gateway.OutcomeDenied, Reason: gateway.ReasonBudgetExceeded,
			BudgetSubject: string(gateway.SubjectToken), Streamed: true},
	}
	for i, row := range rows {
		if err := audit.WriteAudit(ctx, row); err != nil {
			t.Fatalf("WriteAudit %d: %v", i, err)
		}
	}

	got, err := s.ListGatewayAudit(store.GatewayAuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(rows) {
		t.Fatalf("want %d audit rows, got %d", len(rows), len(got))
	}
	// Newest first.
	checks := []struct {
		name string
		want func(a store.GatewayAudit) error
		row  store.GatewayAudit
	}{
		{name: "budget denial", row: got[0], want: func(a store.GatewayAudit) error {
			if a.Outcome != string(gateway.OutcomeDenied) || a.Reason != gateway.ReasonBudgetExceeded ||
				a.BudgetSubject != string(gateway.SubjectToken) || !a.Streamed || a.StatusCode != 429 {
				return fmt.Errorf("%+v", a)
			}
			return nil
		}},
		{name: "cache hit", row: got[1], want: func(a store.GatewayAudit) error {
			if !a.CacheHit || a.Outcome != string(gateway.OutcomeCacheHit) || a.Path != "/messages" ||
				a.Dialect != "anthropic" || a.TotalTokens != 48 {
				return fmt.Errorf("%+v", a)
			}
			return nil
		}},
		{name: "model denial", row: got[2], want: func(a store.GatewayAudit) error {
			if a.Model != "" || a.Reason != gateway.ReasonModelNotAllowed || a.StatusCode != 403 {
				return fmt.Errorf("%+v", a)
			}
			return nil
		}},
		{name: "served call", row: got[3], want: func(a store.GatewayAudit) error {
			if a.Model != "gpt-x" || a.PromptTokens != 1000 || a.CompletionTokens != 200 ||
				a.TotalTokens != 1200 || a.CostUSD != 0.5 || a.LatencyMS != 512 ||
				a.Attempts != `[{"model":"gpt-x","status":200,"duration_ms":512}]` ||
				!a.At.Equal(gwT0) {
				return fmt.Errorf("%+v", a)
			}
			return nil
		}},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			if err := c.want(c.row); err != nil {
				t.Fatalf("unexpected row: %v", err)
			}
		})
	}

	// The token reaches the row as its digest and nothing else — checked against
	// every field of every row, serialised.
	for _, a := range got {
		if a.TokenID != tokenID(callerToken) {
			t.Fatalf("token_id = %q, want the digest", a.TokenID)
		}
		raw, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		sink := string(raw) + fmt.Sprintf("%+v", a)
		if strings.Contains(sink, callerToken) {
			t.Fatalf("the caller's token VALUE reached the audit row: %s", sink)
		}
	}
}

// ---- budgets ----

// budgetStep is one operation of the script both budget stores must answer
// identically.
type budgetStep struct {
	name string
	run  func(t *testing.T, b gateway.BudgetStore) any
}

func budgetScript() []budgetStep {
	w0 := gwT0.Truncate(time.Hour)
	w1 := w0.Add(time.Hour)
	tok := gateway.BudgetSubject{Kind: gateway.SubjectToken, Tenant: "acme", ID: callerToken}
	tokOther := gateway.BudgetSubject{Kind: gateway.SubjectToken, Tenant: "globex", ID: callerToken}
	agent := gateway.BudgetSubject{Kind: gateway.SubjectAgent, Tenant: "acme", ID: "reviewer"}

	read := func(name string, subj gateway.BudgetSubject, w time.Time) budgetStep {
		return budgetStep{
			name: name,
			run: func(t *testing.T, b gateway.BudgetStore) any {
				u, err := b.Usage(context.Background(), subj, w)
				if err != nil {
					t.Fatalf("Usage: %v", err)
				}
				return u
			},
		}
	}
	charge := func(name string, subj gateway.BudgetSubject, w time.Time, d gateway.BudgetUsage) budgetStep {
		return budgetStep{
			name: name,
			run: func(t *testing.T, b gateway.BudgetStore) any {
				if err := b.Charge(context.Background(), subj, w, d); err != nil {
					t.Fatalf("Charge: %v", err)
				}
				u, err := b.Usage(context.Background(), subj, w)
				if err != nil {
					t.Fatalf("Usage: %v", err)
				}
				return u
			},
		}
	}
	return []budgetStep{
		read("cold read is zero usage", tok, w0),
		charge("first charge", tok, w0, gateway.BudgetUsage{Requests: 1, Tokens: 100, CostUSD: 0.5}),
		charge("second charge accumulates", tok, w0, gateway.BudgetUsage{Requests: 1, Tokens: 50, CostUSD: 0.25}),
		read("next window is clean", tok, w1),
		charge("next window charges separately", tok, w1, gateway.BudgetUsage{Requests: 1, Tokens: 7, CostUSD: 0.125}),
		read("the earlier window is unchanged", tok, w0),
		read("another tenant is a different counter", tokOther, w0),
		charge("another tenant charges separately", tokOther, w0, gateway.BudgetUsage{Requests: 1, Tokens: 3, CostUSD: 0.5}),
		read("the first tenant is unchanged", tok, w0),
		charge("an agent subject is its own counter", agent, w0, gateway.BudgetUsage{Requests: 2, Tokens: 9, CostUSD: 0.125}),
		read("the token counter is unchanged by the agent charge", tok, w0),
	}
}

// TestGatewayBudgetsAgreeWithMemoryBudgets replays the same charges and reads
// against gateway.MemoryBudgets (the reference) and the durable binding.
func TestGatewayBudgetsAgreeWithMemoryBudgets(t *testing.T) {
	mem := gateway.NewMemoryBudgets()
	durable := &GatewayBudgets{Store: openStore(t)}
	for _, step := range budgetScript() {
		t.Run(step.name, func(t *testing.T) {
			want := fmt.Sprintf("%+v", step.run(t, mem))
			got := fmt.Sprintf("%+v", step.run(t, durable))
			if got != want {
				t.Fatalf("budget store disagrees with gateway.MemoryBudgets\n memory: %s\n  store: %s", want, got)
			}
		})
	}
}

// TestGatewayBudgetsStoreOnlyTheDigest: a token subject is persisted as a digest,
// an agent subject as its readable name, and the digest is the SAME identifier the
// audit trail uses — so cost and denials join without a token value existing
// anywhere in the database.
func TestGatewayBudgetsStoreOnlyTheDigest(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	budgets := &GatewayBudgets{Store: s}
	w0 := gwT0.Truncate(time.Hour)

	if err := budgets.Charge(ctx, gateway.BudgetSubject{Kind: gateway.SubjectToken,
		Tenant: "acme", ID: callerToken}, w0, gateway.BudgetUsage{Requests: 1, Tokens: 10, CostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	if err := budgets.Charge(ctx, gateway.BudgetSubject{Kind: gateway.SubjectAgent,
		Tenant: "acme", ID: "reviewer"}, w0, gateway.BudgetUsage{Requests: 1, Tokens: 10, CostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	// The token VALUE is not a key in the store; its digest is.
	if _, ok, err := s.GatewayBudgetUsage(store.BudgetScopeToken, "acme", callerToken, w0); err != nil || ok {
		t.Fatalf("a token VALUE must never be a stored subject: ok=%v err=%v", ok, err)
	}
	if _, ok, err := s.GatewayBudgetUsage(store.BudgetScopeToken, "acme", tokenID(callerToken), w0); err != nil || !ok {
		t.Fatalf("the digest must be the stored subject: ok=%v err=%v", ok, err)
	}
	// An agent subject stays readable — it is a name, not a credential.
	if _, ok, err := s.GatewayBudgetUsage(store.BudgetScopeAgent, "acme", "reviewer", w0); err != nil || !ok {
		t.Fatalf("agent subject: ok=%v err=%v", ok, err)
	}
	// An unknown subject kind is rejected rather than silently persisted.
	bad := gateway.BudgetSubject{Kind: gateway.SubjectKind("wallet"), Tenant: "acme", ID: "x"}
	if err := budgets.Charge(ctx, bad, w0, gateway.BudgetUsage{Requests: 1}); err == nil {
		t.Fatal("unknown subject kind must be rejected on charge")
	}
	if _, err := budgets.Usage(ctx, bad, w0); err == nil {
		t.Fatal("unknown subject kind must be rejected on read")
	}
}

// ---- cache ----

// TestGatewayCacheAgreesWithMemoryCache: hit, miss, overwrite and read-side
// expiry behave the same as the in-process cache the gateway's own tests use.
func TestGatewayCacheAgreesWithMemoryCache(t *testing.T) {
	ctx := context.Background()
	mem := gateway.NewMemoryCache()
	durable := &GatewayCache{Store: openStore(t)}

	entry := gateway.CachedResponse{
		Model: "gpt-x", Status: 200, ContentType: "application/json",
		Body: []byte(`{"choices":[]}`), PromptTokens: 40, CompletionTokens: 8,
		TotalTokens: 48, StoredAt: gwT0, ExpiresAt: gwT0.Add(time.Minute),
	}
	steps := []struct {
		name string
		run  func(t *testing.T, c gateway.ResponseCache) any
	}{
		{"cold miss", func(t *testing.T, c gateway.ResponseCache) any {
			got, ok, err := c.Get(ctx, "k1", gwT0)
			if err != nil {
				t.Fatal(err)
			}
			return []any{fmt.Sprintf("%+v", got), ok}
		}},
		{"put then hit", func(t *testing.T, c gateway.ResponseCache) any {
			if err := c.Put(ctx, "k1", entry); err != nil {
				t.Fatalf("Put: %v", err)
			}
			got, ok, err := c.Get(ctx, "k1", gwT0.Add(30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			return []any{fmt.Sprintf("%+v", got), ok}
		}},
		{"overwrite replaces", func(t *testing.T, c gateway.ResponseCache) any {
			second := entry
			second.Body = []byte(`{"choices":[1]}`)
			if err := c.Put(ctx, "k1", second); err != nil {
				t.Fatal(err)
			}
			got, ok, err := c.Get(ctx, "k1", gwT0.Add(30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			return []any{fmt.Sprintf("%+v", got), ok}
		}},
		{"expiry is enforced on the read", func(t *testing.T, c gateway.ResponseCache) any {
			got, ok, err := c.Get(ctx, "k1", gwT0.Add(2*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			return []any{fmt.Sprintf("%+v", got), ok}
		}},
		{"exactly at expiry is a miss", func(t *testing.T, c gateway.ResponseCache) any {
			if err := c.Put(ctx, "k2", entry); err != nil {
				t.Fatal(err)
			}
			got, ok, err := c.Get(ctx, "k2", entry.ExpiresAt)
			if err != nil {
				t.Fatal(err)
			}
			return []any{fmt.Sprintf("%+v", got), ok}
		}},
		{"another key is another entry", func(t *testing.T, c gateway.ResponseCache) any {
			got, ok, err := c.Get(ctx, "k3", gwT0)
			if err != nil {
				t.Fatal(err)
			}
			return []any{fmt.Sprintf("%+v", got), ok}
		}},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			want := fmt.Sprintf("%+v", step.run(t, mem))
			got := fmt.Sprintf("%+v", step.run(t, durable))
			if got != want {
				t.Fatalf("response cache disagrees with gateway.MemoryCache\n memory: %s\n  store: %s", want, got)
			}
		})
	}
}

// TestGatewayCacheSurvivesRestartAndRefusesBinary: the durable cache outlives the
// process (which the in-memory one cannot), and refuses a body it could not store
// faithfully as text rather than corrupting it.
func TestGatewayCacheSurvivesRestartAndRefusesBinary(t *testing.T) {
	ctx := context.Background()
	dsn := t.TempDir() + "/nexus.db"
	first, err := store.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	c := &GatewayCache{Store: first}
	entry := gateway.CachedResponse{Model: "gpt-x", Status: 200, ContentType: "application/json",
		Body: []byte(`{"choices":[]}`), TotalTokens: 48, StoredAt: gwT0, ExpiresAt: gwT0.Add(time.Hour)}
	if err := c.Put(ctx, "k1", entry); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(ctx, "binary", gateway.CachedResponse{Body: []byte{0xff, 0xfe},
		StoredAt: gwT0, ExpiresAt: gwT0.Add(time.Hour)}); err == nil {
		t.Fatal("a non-UTF-8 body must be refused, not silently mangled")
	}
	first.Close()

	second, err := store.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	got, ok, err := (&GatewayCache{Store: second}).Get(ctx, "k1", gwT0.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("hit after restart: ok=%v err=%v", ok, err)
	}
	if string(got.Body) != `{"choices":[]}` || got.Status != 200 ||
		got.ContentType != "application/json" || got.TotalTokens != 48 {
		t.Fatalf("entry after restart: %+v", got)
	}
	if _, ok, _ := (&GatewayCache{Store: second}).Get(ctx, "binary", gwT0.Add(time.Minute)); ok {
		t.Fatal("the refused entry must not have been stored")
	}
}

// TestGatewayLedgerWritesOneCredentialFreeRowPerCall: every call — including a
// cache hit that cost nothing — becomes one ledger row attributed by the token's
// DIGEST, so gateway spend and obs spend join on the same identifier.
func TestGatewayLedgerWritesOneCredentialFreeRowPerCall(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	ledger := &GatewayLedger{Store: s}

	rows := []gateway.LedgerRow{
		{At: gwT0, Tenant: "acme", Token: callerToken, Agent: "reviewer", Node: "n1",
			Model: "gpt-x", PromptTokens: 1000, CompletionTokens: 200, CostUSD: 0.5,
			Outcome: gateway.OutcomeOK},
		{At: gwT0.Add(time.Second), Tenant: "acme", Token: callerToken, Agent: "digest",
			Model: "claude-x", PromptTokens: 40, CompletionTokens: 8, CacheHit: true,
			Outcome: gateway.OutcomeCacheHit},
		{At: gwT0.Add(2 * time.Second), Tenant: "acme", Token: callerToken, Agent: "digest",
			Outcome: gateway.OutcomeDenied},
	}
	for i, row := range rows {
		if err := ledger.WriteCost(ctx, row); err != nil {
			t.Fatalf("WriteCost %d: %v", i, err)
		}
	}
	got, err := s.ListCost(store.CostFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(rows) {
		t.Fatalf("want %d ledger rows, got %d", len(rows), len(got))
	}
	// Newest first: the denial row costs nothing but still exists.
	if got[0].Status != string(gateway.OutcomeDenied) || got[0].CostUSD != 0 {
		t.Fatalf("denial row: %+v", got[0])
	}
	if !got[1].CacheHit || got[1].TotalTokens != 48 {
		t.Fatalf("cache hit row: %+v", got[1])
	}
	if got[2].TotalTokens != 1200 || got[2].CostUSD != 0.5 || !got[2].At.Equal(gwT0) {
		t.Fatalf("served row: %+v", got[2])
	}
	for _, r := range got {
		if r.TokenID != tokenID(callerToken) {
			t.Fatalf("token_id = %q, want the digest", r.TokenID)
		}
		if strings.Contains(fmt.Sprintf("%+v", r), callerToken) {
			t.Fatalf("the caller's token VALUE reached the ledger row: %+v", r)
		}
	}
	// The audit trail and the ledger attribute the same call to the same key.
	if err := (&GatewayAudit{Store: s}).WriteAudit(ctx, gateway.AuditRow{At: gwT0,
		Tenant: "acme", Token: callerToken, Outcome: gateway.OutcomeOK}); err != nil {
		t.Fatal(err)
	}
	auditRows, err := s.ListGatewayAudit(store.GatewayAuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if auditRows[0].TokenID != got[0].TokenID {
		t.Fatalf("audit and ledger must join on the same token identifier: %q vs %q",
			auditRows[0].TokenID, got[0].TokenID)
	}
}
