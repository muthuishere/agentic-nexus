package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestKindValid(t *testing.T) {
	cases := []struct {
		kind Kind
		want bool
	}{
		{KindRunFailed, true},
		{KindBudgetBreached, true},
		{KindWorkflowAwaitingApproval, true},
		{Kind("run-failed"), false},
		{Kind(""), false},
	}
	for _, tc := range cases {
		if got := tc.kind.Valid(); got != tc.want {
			t.Errorf("Kind(%q).Valid() = %v, want %v", tc.kind, got, tc.want)
		}
	}
}

func TestEventConstructorsCarryWhatIsNeededToAct(t *testing.T) {
	cases := []struct {
		name  string
		event Event
		// wants are substrings that MUST appear in the rendered text — the
		// point of the event is that a human can act on it.
		wants []string
	}{
		{
			name:  "run failed",
			event: RunFailed("run-1", "researcher", "acme", "verifier gate refused the answer"),
			wants: []string{"run-1", "researcher", "acme", "verifier gate refused"},
		},
		{
			name:  "budget breached",
			event: BudgetBreached("acme", "planner", "tenant", "tenant budget exhausted for this window"),
			wants: []string{"acme", "planner", "tenant budget exhausted"},
		},
		{
			name:  "workflow awaiting approval",
			event: WorkflowAwaitingApproval("release", "run-7", "gate", "approval", "acme"),
			wants: []string{"release", "run-7", "gate", "approval"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.event.Kind.Valid() {
				t.Fatalf("constructor produced invalid kind %q", tc.event.Kind)
			}
			if tc.event.At.IsZero() {
				t.Fatal("constructor left At zero")
			}
			text := tc.event.Text()
			for _, want := range tc.wants {
				if !strings.Contains(text, want) {
					t.Errorf("Text() = %q, missing %q", text, want)
				}
			}
			if tc.event.Subject() == "" {
				t.Error("Subject() is empty")
			}
		})
	}
}

func TestWorkflowAwaitingApprovalCarriesResumeEvent(t *testing.T) {
	e := WorkflowAwaitingApproval("release", "run-7", "gate", "approval", "acme")
	if e.ResumeEvent != "approval" {
		t.Fatalf("ResumeEvent = %q, want approval", e.ResumeEvent)
	}
	if e.RunID != "run-7" || e.Workflow != "release" || e.Step != "gate" {
		t.Fatalf("event does not identify the suspended run: %+v", e)
	}
}

func TestEventTextIsBoundedAndDropsControlCharacters(t *testing.T) {
	e := RunFailed("run-1", "a", "t", strings.Repeat("x", MaxDetailRunes*4)+"\x00\x07")
	text := e.Text()
	if n := len([]rune(text)); n > MaxDetailRunes+512 {
		t.Fatalf("Text() length %d is unbounded", n)
	}
	if strings.ContainsAny(text, "\x00\x07") {
		t.Fatal("Text() leaked control characters")
	}
	if !strings.Contains(text, ellipsis) {
		t.Fatal("truncated detail is not marked as truncated")
	}
}

func TestSubscriptionMatches(t *testing.T) {
	failed := RunFailed("run-1", "researcher", "acme", "boom")
	budget := BudgetBreached("other", "planner", "token", "exhausted")

	cases := []struct {
		name  string
		sub   Subscription
		event Event
		want  bool
	}{
		{"empty kinds matches everything", Subscription{Adapter: "messenger"}, failed, true},
		{"kind listed", Subscription{Adapter: "messenger", Kinds: []Kind{KindRunFailed}}, failed, true},
		{"kind not listed", Subscription{Adapter: "messenger", Kinds: []Kind{KindBudgetBreached}}, failed, false},
		{"tenant filter hit", Subscription{Adapter: "messenger", Tenants: []string{"acme"}}, failed, true},
		{"tenant filter miss", Subscription{Adapter: "messenger", Tenants: []string{"acme"}}, budget, false},
		{"tenant wildcard", Subscription{Adapter: "messenger", Tenants: []string{"*"}}, budget, true},
		{"agent filter hit", Subscription{Adapter: "messenger", Agents: []string{"planner"}}, budget, true},
		{"agent filter miss", Subscription{Adapter: "messenger", Agents: []string{"planner"}}, failed, false},
		{"agent wildcard", Subscription{Adapter: "messenger", Agents: []string{"*"}}, failed, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.sub.Matches(tc.event); got != tc.want {
				t.Fatalf("Matches() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConfigValidation(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "unknown adapter",
			cfg: Config{
				Messenger:     &MessengerConfig{BaseURL: "http://127.0.0.1:1", Channel: "ops"},
				Subscriptions: []Subscription{{Adapter: "pigeon"}},
			},
			wantErr: "unknown adapter",
		},
		{
			name: "unknown kind",
			cfg: Config{
				Messenger:     &MessengerConfig{BaseURL: "http://127.0.0.1:1", Channel: "ops"},
				Subscriptions: []Subscription{{Adapter: "messenger", Kinds: []Kind{"run-failed"}}},
			},
			wantErr: "unknown event kind",
		},
		{
			name:    "messenger without base url",
			cfg:     Config{Messenger: &MessengerConfig{Channel: "ops"}, Subscriptions: []Subscription{{Adapter: "messenger"}}},
			wantErr: "base_url",
		},
		{
			name:    "messenger without channel",
			cfg:     Config{Messenger: &MessengerConfig{BaseURL: "http://127.0.0.1:1"}, Subscriptions: []Subscription{{Adapter: "messenger"}}},
			wantErr: "channel",
		},
		{
			name: "bad timeout",
			cfg: Config{
				Timeout:       "eventually",
				Messenger:     &MessengerConfig{BaseURL: "http://127.0.0.1:1", Channel: "ops"},
				Subscriptions: []Subscription{{Adapter: "messenger"}},
			},
			wantErr: "timeout",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := New(tc.cfg, nil)
			if err == nil {
				if d != nil {
					d.Close()
				}
				t.Fatalf("want error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %v does not mention %q", err, tc.wantErr)
			}
		})
	}
}

// No adapter configured ⇒ nothing sent and no run behaves differently: New
// returns a nil dispatcher, and every method on it is a safe no-op.
func TestNoAdapterConfiguredIsANilDispatcherNoOp(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"zero config", Config{}},
		{"subscriptions but no adapter", Config{Subscriptions: []Subscription{{Adapter: "messenger"}}}},
		{"adapter but no subscription", Config{Messenger: &MessengerConfig{BaseURL: "http://127.0.0.1:1", Channel: "ops"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := New(tc.cfg, func(string, ...any) {})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if d != nil {
				t.Fatalf("want nil dispatcher when nothing is wired, got %+v", d)
			}
			// The whole point: callers never nil-check.
			d.Dispatch(RunFailed("run-1", "a", "t", "boom"))
			if got := d.Dropped(); got != 0 {
				t.Fatalf("Dropped() = %d on nil dispatcher", got)
			}
			if got := d.Subscriptions(); got != nil {
				t.Fatalf("Subscriptions() = %v on nil dispatcher", got)
			}
			if got := d.Adapters(); got != nil {
				t.Fatalf("Adapters() = %v on nil dispatcher", got)
			}
			d.Close()
		})
	}
}

// recorder is a test Notifier.
type recorder struct {
	name   string
	events chan Event
	err    error
	block  chan struct{} // when non-nil, Notify waits for it (or ctx)
}

func (r *recorder) Name() string { return r.name }

func (r *recorder) Notify(ctx context.Context, e Event) error {
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case r.events <- e:
	default:
	}
	return r.err
}

func newTestDispatcher(t *testing.T, n *recorder, cfg Config) (*Dispatcher, *logSink) {
	t.Helper()
	sink := &logSink{}
	cfg.Subscriptions = append(cfg.Subscriptions, Subscription{Adapter: n.name})
	d, err := newWithAdapters(cfg, sink.logf, map[string]Notifier{n.name: n})
	if err != nil {
		t.Fatalf("newWithAdapters: %v", err)
	}
	t.Cleanup(d.Close)
	return d, sink
}

func TestDispatchDeliversMatchingEvents(t *testing.T) {
	n := &recorder{name: "test", events: make(chan Event, 4)}
	d, _ := newTestDispatcher(t, n, Config{})
	want := WorkflowAwaitingApproval("release", "run-7", "gate", "approval", "acme")
	d.Dispatch(want)
	select {
	case got := <-n.events:
		if got.RunID != want.RunID || got.ResumeEvent != want.ResumeEvent {
			t.Fatalf("delivered %+v, want %+v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event was never delivered")
	}
}

func TestDispatchSkipsNonMatchingSubscriptions(t *testing.T) {
	n := &recorder{name: "test", events: make(chan Event, 4)}
	sink := &logSink{}
	d, err := newWithAdapters(Config{
		Subscriptions: []Subscription{{Adapter: "test", Kinds: []Kind{KindBudgetBreached}}},
	}, sink.logf, map[string]Notifier{"test": n})
	if err != nil {
		t.Fatalf("newWithAdapters: %v", err)
	}
	defer d.Close()
	d.Dispatch(RunFailed("run-1", "a", "t", "boom"))
	d.Dispatch(BudgetBreached("t", "a", "tenant", "exhausted"))
	select {
	case got := <-n.events:
		if got.Kind != KindBudgetBreached {
			t.Fatalf("delivered a non-subscribed kind: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("subscribed event was never delivered")
	}
}

// A failing adapter is logged and swallowed — Dispatch has no error to return,
// so a run cannot even observe the failure.
func TestFailingAdapterIsLoggedAndSwallowed(t *testing.T) {
	n := &recorder{name: "test", events: make(chan Event, 4), err: context.DeadlineExceeded}
	d, sink := newTestDispatcher(t, n, Config{})
	d.Dispatch(RunFailed("run-1", "a", "t", "boom"))
	select {
	case <-n.events:
	case <-time.After(2 * time.Second):
		t.Fatal("adapter was never called")
	}
	waitFor(t, func() bool { return strings.Contains(sink.String(), "delivery failed") })
}

// THE load-bearing test: a hanging adapter can neither fail nor delay a run.
// Dispatch is a bounded, non-blocking handoff — it drops (with a log) rather
// than waiting on the adapter.
func TestHangingAdapterCannotDelayOrFailARun(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	n := &recorder{name: "test", events: make(chan Event, 1), block: block}
	d, sink := newTestDispatcher(t, n, Config{QueueSize: 4, Timeout: "1h"})

	const events = 2000
	start := time.Now()
	for i := 0; i < events; i++ {
		d.Dispatch(RunFailed("run-1", "a", "t", "boom"))
	}
	elapsed := time.Since(start)
	// 2000 dispatches against a permanently stuck adapter with a 1h delivery
	// timeout: if Dispatch blocked at all, this would take an hour.
	if elapsed > 2*time.Second {
		t.Fatalf("Dispatch blocked on the adapter: %d events took %s", events, elapsed)
	}
	waitFor(t, func() bool { return d.Dropped() > 0 })
	waitFor(t, func() bool { return strings.Contains(sink.String(), "queue full") })
}

// Close must not hang on a stuck adapter either — shutting a server down is on
// the critical path of an operator, and a wedged notifier must not own it.
func TestCloseDoesNotHangOnAStuckAdapter(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	n := &recorder{name: "test", events: make(chan Event, 1), block: block}
	sink := &logSink{}
	d, err := newWithAdapters(Config{
		QueueSize:     4,
		Timeout:       "1h",
		Subscriptions: []Subscription{{Adapter: "test"}},
	}, sink.logf, map[string]Notifier{"test": n})
	if err != nil {
		t.Fatalf("newWithAdapters: %v", err)
	}
	d.Dispatch(RunFailed("run-1", "a", "t", "boom"))
	done := make(chan struct{})
	go func() { d.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung on a stuck adapter")
	}
	// Close is idempotent, and dispatching after Close is still a no-op rather
	// than a panic on a closed channel.
	d.Close()
	d.Dispatch(RunFailed("run-2", "a", "t", "boom"))
}
