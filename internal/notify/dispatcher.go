package notify

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Defaults for the dispatcher's own bounds.
const (
	// DefaultQueueSize is the bounded buffer between a run and the adapters.
	DefaultQueueSize = 128
	// DefaultTimeout bounds ONE delivery attempt.
	DefaultTimeout = 10 * time.Second
	// closeGrace bounds Close: a wedged adapter must not own shutdown.
	closeGrace = 2 * time.Second
)

// Config is the `notify:` block of nexus.yaml — subscriptions plus the adapters
// they can name. It holds no secret VALUES (see MessengerConfig.TokenEnv).
//
//	notify:
//	  queue_size: 128
//	  timeout: 10s
//	  messenger:
//	    base_url: http://127.0.0.1:14310
//	    channel: ops
//	    token_env: MESSENGER_SERVE_TOKEN
//	    timeout: 5s
//	  subscriptions:
//	    - adapter: messenger
//	      kinds: [run_failed, budget_breached, workflow_awaiting_approval]
//	      tenants: ["*"]
//	      agents: ["*"]
type Config struct {
	// QueueSize bounds the pending-event buffer (default DefaultQueueSize).
	QueueSize int `yaml:"queue_size" json:"queue_size,omitempty"`
	// Timeout bounds one delivery attempt (default DefaultTimeout).
	Timeout string `yaml:"timeout" json:"timeout,omitempty"`
	// Messenger configures the host-side messenger hub adapter; nil ⇒ absent.
	Messenger *MessengerConfig `yaml:"messenger" json:"messenger,omitempty"`
	// Subscriptions say which kinds reach which adapter.
	Subscriptions []Subscription `yaml:"subscriptions" json:"subscriptions,omitempty"`
}

// Dispatcher fans events out to the subscribed adapters on its own goroutine.
//
// A nil *Dispatcher is the "nothing configured" case and every method is a
// no-op — call New once at startup and hand the result around without
// nil-checking it.
type Dispatcher struct {
	subs     []Subscription
	adapters map[string]Notifier
	timeout  time.Duration
	logf     func(format string, args ...any)

	queue   chan Event
	done    chan struct{}
	wg      sync.WaitGroup
	closing sync.Once
	dropped atomic.Int64
}

// New builds a Dispatcher from config. It returns (nil, nil) when nothing is
// wired — no adapter, or no subscription naming a configured adapter — which is
// the spec's "no adapter configured ⇒ nothing sent, no run behaves
// differently". logf may be nil (log.Printf).
//
// The returned dispatcher is already running; Close it at shutdown.
func New(cfg Config, logf func(format string, args ...any)) (*Dispatcher, error) {
	adapters := map[string]Notifier{}
	if cfg.Messenger != nil {
		m, err := NewMessenger(*cfg.Messenger)
		if err != nil {
			return nil, err
		}
		adapters[m.Name()] = m
	}
	return newWithAdapters(cfg, logf, adapters)
}

// newWithAdapters is New with the adapter set supplied (tests, and the seam a
// future adapter plugs into).
func newWithAdapters(cfg Config, logf func(format string, args ...any), adapters map[string]Notifier) (*Dispatcher, error) {
	timeout := DefaultTimeout
	if strings.TrimSpace(cfg.Timeout) != "" {
		d, err := time.ParseDuration(cfg.Timeout)
		if err != nil {
			return nil, fmt.Errorf("notify: timeout %q: %w", cfg.Timeout, err)
		}
		if d > 0 {
			timeout = d
		}
	}
	// Validate every subscription against the configured adapters and kinds: a
	// typo must fail at startup, not go quietly undelivered forever.
	subs := make([]Subscription, 0, len(cfg.Subscriptions))
	for _, s := range cfg.Subscriptions {
		for _, k := range s.Kinds {
			if !k.Valid() {
				return nil, fmt.Errorf("notify: unknown event kind %q (want one of %v)", k, Kinds())
			}
		}
		if _, ok := adapters[s.Adapter]; !ok {
			if len(adapters) == 0 {
				// Nothing is configured at all: subscriptions are inert, which
				// is not an error — it is the zero-config case.
				continue
			}
			return nil, fmt.Errorf("notify: subscription names unknown adapter %q", s.Adapter)
		}
		subs = append(subs, s)
	}
	if len(adapters) == 0 || len(subs) == 0 {
		return nil, nil
	}
	size := cfg.QueueSize
	if size <= 0 {
		size = DefaultQueueSize
	}
	d := &Dispatcher{
		subs:     subs,
		adapters: adapters,
		timeout:  timeout,
		logf:     logf,
		queue:    make(chan Event, size),
		done:     make(chan struct{}),
	}
	d.wg.Add(1)
	go d.loop()
	return d, nil
}

// Dispatch hands an event to the queue and returns immediately. It NEVER
// blocks, never fails and never panics: a full queue (slow or dead adapter)
// drops the event with a log line, because a lost notification is always
// cheaper than a stalled run.
func (d *Dispatcher) Dispatch(e Event) {
	if d == nil {
		return
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	select {
	case <-d.done:
		return // shut down: silently inert, like a nil dispatcher
	default:
	}
	select {
	case d.queue <- e:
	default:
		n := d.dropped.Add(1)
		d.log("notify: queue full — dropped %s for run %s (%d dropped total)", e.Kind, e.RunID, n)
	}
}

// Dropped is how many events the bounded queue has discarded (an ops signal:
// non-zero means the adapter cannot keep up).
func (d *Dispatcher) Dropped() int64 {
	if d == nil {
		return 0
	}
	return d.dropped.Load()
}

// Subscriptions is the configured routing, for the dashboard's subscription
// list. The slice is a copy.
func (d *Dispatcher) Subscriptions() []Subscription {
	if d == nil {
		return nil
	}
	out := make([]Subscription, len(d.subs))
	copy(out, d.subs)
	return out
}

// Adapters names the wired adapters (dashboard / capabilities).
func (d *Dispatcher) Adapters() []string {
	if d == nil {
		return nil
	}
	out := make([]string, 0, len(d.adapters))
	for name := range d.adapters {
		out = append(out, name)
	}
	// Stable order for a UI list.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// Close stops accepting events and waits briefly for the in-flight delivery.
// It is idempotent, and it gives up after closeGrace rather than letting a
// wedged adapter own shutdown.
func (d *Dispatcher) Close() {
	if d == nil {
		return
	}
	d.closing.Do(func() { close(d.done) })
	drained := make(chan struct{})
	go func() { d.wg.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(closeGrace):
		d.log("notify: shutdown did not drain within %s — abandoning pending notifications", closeGrace)
	}
}

func (d *Dispatcher) loop() {
	defer d.wg.Done()
	for {
		select {
		case <-d.done:
			return
		case e := <-d.queue:
			d.deliver(e)
		}
	}
}

// deliver sends e to every matching subscription. Each attempt is bounded by
// the delivery timeout and its error is logged and swallowed.
func (d *Dispatcher) deliver(e Event) {
	for _, s := range d.subs {
		if !s.Matches(e) {
			continue
		}
		n := d.adapters[s.Adapter]
		if n == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), d.timeout)
		err := safeNotify(ctx, n, e)
		cancel()
		if err != nil {
			d.log("notify: %s delivery failed for %s (run %s): %v", s.Adapter, e.Kind, e.RunID, err)
		}
	}
}

// safeNotify turns an adapter panic into an error — a third-party adapter must
// not be able to take the process down through the notification path.
func safeNotify(ctx context.Context, n Notifier, e Event) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("adapter panicked: %v", r)
		}
	}()
	return n.Notify(ctx, e)
}

func (d *Dispatcher) log(format string, args ...any) {
	if d.logf != nil {
		d.logf(format, args...)
		return
	}
	log.Printf(format, args...)
}
